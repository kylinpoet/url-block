package server

import (
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"url-block/internal/rules"
)

// 本文件实现"进程名单（黑名单 / 白名单）"与"学生机进程快照"的服务端部分：
//   - 客户端每 5 秒上报一次本机进程快照（POST /api/client/processes）；
//   - 管理页按进程名筛选学生机（GET /api/processes?name=chrome.exe）；
//   - 进程名单与系统进程列表持久化到 processes.json，随规则载荷下发给所有客户端；
//   - 黑名单模式：命中名单的进程自动结束；白名单模式：名单外的进程自动结束
//     （系统关键进程、系统进程列表内的进程始终放行）；
//   - 批量结束进程：按（学生机, 进程名）下发一次性动作任务（复用 ExecRegistry 记录结果）。

// ProcItem 是一台学生机上的一个进程（按进程名聚合）。
type ProcItem struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
	PIDs  []int  `json:"pids,omitempty"`
}

// procReport 是一台学生机最近一次上报的进程快照。
type procReport struct {
	ID      string
	Updated time.Time
	Procs   []ProcItem
}

// HostProcesses 是返回给管理页的一台学生机进程信息。
type HostProcesses struct {
	ID      string     `json:"id"`
	Name    string     `json:"name"`
	IP      string     `json:"ip"`
	Online  bool       `json:"online"`
	Updated string     `json:"updated,omitempty"`
	Procs   []ProcItem `json:"procs"`
}

// ProcessRegistry 保存进程名单、名单模式、系统进程列表与各学生机的进程快照。
type ProcessRegistry struct {
	mu        sync.Mutex
	file      string
	mode      string // blacklist（默认）/ whitelist / open
	blacklist []string
	// disabled 记录被取消勾选（停用）的名单条目：仍保留在名单里但不生效、不下发给客户端，
	// 重新勾选即恢复拦截。名单内其余条目默认启用（旧版 processes.json 无 disabled 字段时全部生效）。
	disabled    map[string]bool
	systemProcs []string
	hosts       map[string]*procReport
}

// NewProcessRegistry 创建进程注册表。
func NewProcessRegistry() *ProcessRegistry {
	return &ProcessRegistry{
		hosts:       make(map[string]*procReport),
		mode:        rules.ModeBlacklist,
		disabled:    make(map[string]bool),
		systemProcs: defaultSystemProcs(),
	}
}

// SetFile 设置持久化文件并加载黑名单。
func (r *ProcessRegistry) SetFile(file string) {
	r.mu.Lock()
	r.file = file
	r.mu.Unlock()
	r.load()
}

// protectedProcs 是不允许加入黑名单的系统关键进程（杀掉会导致系统不可用或客户端自毁）。
var protectedProcs = map[string]bool{
	"system": true, "system idle process": true, "registry": true, "memory compression": true,
	"smss.exe": true, "csrss.exe": true, "wininit.exe": true, "services.exe": true,
	"lsass.exe": true, "winlogon.exe": true, "svchost.exe": true, "dwm.exe": true,
	"explorer.exe": true, "fontdrvhost.exe": true, "sihost.exe": true, "taskhostw.exe": true,
	"ctfmon.exe": true, "conhost.exe": true, "lsaiso.exe": true, "logonui.exe": true,
	"spoolsv.exe": true, "audiodg.exe": true, "urlblock-client.exe": true, "urlblock-server.exe": true,
}

// noExtProcNames 是快照里不带 .exe 后缀的系统进程名（内核/系统进程）。
var noExtProcNames = map[string]bool{
	"system": true, "system idle process": true, "registry": true, "memory compression": true,
	"[system process]": true,
}

// systemProcsDefaultsVersion 是内置系统进程清单的版本号：旧版 processes.json 升到新服务端时
// 会把新增的内置系统进程（如机房管理软件进程）合并进已保存清单，之后用户的增删不再被覆盖。
const systemProcsDefaultsVersion = 2

// defaultSystemProcNames 是默认的系统进程列表：名单内的进程默认不在「按进程统计学生机」中统计，
// 进程白名单模式下默认放行；可在管理页清单中增删或恢复默认。
var defaultSystemProcNames = []string{
	"[system process]", "applicationframehost.exe", "audiodg.exe", "backgroundtaskhost.exe",
	"chsime.exe", "compattelrunner.exe", "conhost.exe", "csrss.exe",
	"ctfmon.exe", "dashost.exe", "dllhost.exe", "dwm.exe",
	"explorer.exe", "ezmonitor.exe", "fontdrvhost.exe", "gatesrv.exe",
	"igfxcuiservice.exe", "igfxem.exe", "intelcphdcpsvc.exe", "intelcphecisvc.exe",
	"jhi_service.exe", "lockapp.exe", "logonui.exe", "lsaiso.exe",
	"lsass.exe", "masterhelper.exe", "memory compression", "microsoft.photos.exe",
	"msmpeng.exe", "nissrv.exe", "oneapp.igcc.winservice.exe", "onedrive.exe",
	"onedrive.sync.service.exe", "prochelper64.exe", "registry", "rstmwservice.exe",
	"rtkauduservice64.exe", "runtimebroker.exe", "searchapp.exe", "searchfilterhost.exe",
	"searchhost.exe", "searchindexer.exe", "searchprotocolhost.exe", "searchui.exe",
	"secmon.exe", "securityhealthservice.exe", "securityhealthsystray.exe", "services.exe",
	"sgrmbroker.exe", "sgtool.exe", "shellexperiencehost.exe", "sihost.exe",
	"smartscreen.exe", "smss.exe", "spoolsv.exe", "startmenuexperiencehost.exe",
	"studentmain.exe", "svchost.exe", "system", "system idle process",
	"taskhostw.exe", "textinputhost.exe", "tiworker.exe", "trustedinstaller.exe",
	"urlblock-client.exe", "userinit.exe", "wavessvc64.exe", "wavessyssvc64.exe",
	"widgetboard.exe", "widgetservice.exe", "wininit.exe", "winlogon.exe",
	"wmiprvse.exe", "wmiregistrationservice.exe", "wudfhost.exe",
}

// defaultSystemProcs 返回排序后的默认系统进程列表副本。
func defaultSystemProcs() []string {
	out := make([]string, len(defaultSystemProcNames))
	copy(out, defaultSystemProcNames)
	sort.Strings(out)
	return out
}

// cleanSysProcName 清洗系统进程名：转小写、去引号；除内核进程（system 等）外不存在的后缀补 .exe，
// 校验字符与长度；非法返回空串。
func cleanSysProcName(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Trim(s, `"`)
	if s == "" || len(s) > 64 {
		return "", false
	}
	if !strings.Contains(s, ".") && !noExtProcNames[s] {
		s += ".exe"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' || c == ' ' || c == '[' || c == ']'
		if !ok {
			return "", false
		}
	}
	return s, true
}

// cleanProcName 清洗进程名：转小写、补 .exe、校验字符与长度；非法返回空串。
func cleanProcName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.Trim(s, `"`)
	if s == "" || len(s) > 64 {
		return ""
	}
	if !strings.HasSuffix(s, ".exe") && !strings.Contains(s, ".") {
		s += ".exe"
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-' || c == ' '
		if !ok {
			return ""
		}
	}
	return s
}

// procKeywordPrefix 是进程黑名单的关键字条目前缀：kw:game 表示进程名包含 game 即命中。
const procKeywordPrefix = "kw:"

// cleanProcEntry 清洗一条进程黑名单条目，支持两种形式：
//   - 进程名：chrome.exe（规则同 cleanProcName）
//   - 关键字：kw:game（进程名包含该关键字即命中，至少 2 个字符）
//
// 返回归一化后的条目与是否有效。
func cleanProcEntry(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if len(s) >= len(procKeywordPrefix) && strings.EqualFold(s[:len(procKeywordPrefix)], procKeywordPrefix) {
		kw := strings.ToLower(strings.TrimSpace(s[len(procKeywordPrefix):]))
		// 去掉控制字符，压缩连续空白
		kw = strings.Join(strings.Fields(kw), " ")
		if len([]rune(kw)) < 2 || len(kw) > 64 {
			return "", false
		}
		return procKeywordPrefix + kw, true
	}
	n := cleanProcName(s)
	if n == "" {
		return "", false
	}
	return n, true
}

// isProcKeyword 判断黑名单条目是否为关键字条目。
func isProcKeyword(entry string) bool {
	return strings.HasPrefix(entry, procKeywordPrefix)
}

// Mode 返回进程名单模式（blacklist / whitelist）。
func (r *ProcessRegistry) Mode() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.modeOrBlacklistLocked()
}

func (r *ProcessRegistry) modeOrBlacklistLocked() string {
	if r.mode == "" {
		return rules.ModeBlacklist
	}
	return r.mode
}

// SetMode 设置进程名单模式并持久化（blacklist / whitelist / open）。
func (r *ProcessRegistry) SetMode(mode string) (string, error) {
	m, err := rules.NormalizeMode(mode)
	if err != nil {
		return "", err
	}
	r.mu.Lock()
	r.mode = m
	r.saveLocked()
	r.mu.Unlock()
	return m, nil
}

// Blacklist 返回进程名单副本（白名单模式下即白名单条目），包含已停用（未勾选）的条目。
// 管理页用它渲染完整清单与勾选状态；下发给客户端的是 ActiveBlacklist。
func (r *ProcessRegistry) Blacklist() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.blacklist))
	copy(out, r.blacklist)
	return out
}

// ActiveBlacklist 返回名单中**已启用（勾选）**的条目，供下发给客户端执行拦截/放行。
// 未勾选的条目保留在名单里但不生效，因此不会出现在这里。
func (r *ProcessRegistry) ActiveBlacklist() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.blacklist))
	for _, n := range r.blacklist {
		if r.disabled[n] {
			continue
		}
		out = append(out, n)
	}
	return out
}

// DisabledList 返回当前被停用（未勾选）的名单条目（已排序，供管理页渲染勾选状态）。
func (r *ProcessRegistry) DisabledList() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.disabled) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.disabled))
	for n := range r.disabled {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// SetDisabled 勾选 / 取消勾选名单条目（action = enable / disable），返回 (新名单, 新停用列表, 被拒绝的项)。
// 只接受名单内已存在的条目；停用的条目仍留在名单里，重新 enable 即恢复拦截。
func (r *ProcessRegistry) SetDisabled(action string, names []string) ([]string, []string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.disabled == nil {
		r.disabled = make(map[string]bool)
	}
	var rejected []string
	for _, raw := range names {
		n, ok := cleanProcEntry(raw)
		if !ok {
			rejected = append(rejected, strings.TrimSpace(raw)+"（名称无效）")
			continue
		}
		if !containsStr(r.blacklist, n) {
			rejected = append(rejected, n+"（不在名单中）")
			continue
		}
		if action == "enable" {
			delete(r.disabled, n)
		} else {
			r.disabled[n] = true
		}
	}
	r.saveLocked()
	return r.copyBlacklistLocked(), r.disabledListLocked(), rejected
}

func (r *ProcessRegistry) copyBlacklistLocked() []string {
	out := make([]string, len(r.blacklist))
	copy(out, r.blacklist)
	return out
}

func (r *ProcessRegistry) disabledListLocked() []string {
	if len(r.disabled) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.disabled))
	for n := range r.disabled {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// pruneDisabledLocked 清理已不在名单中的停用项（条目被移出后勾选状态没有意义）。调用方需持有锁。
func (r *ProcessRegistry) pruneDisabledLocked() {
	if len(r.disabled) == 0 {
		return
	}
	for n := range r.disabled {
		if !containsStr(r.blacklist, n) {
			delete(r.disabled, n)
		}
	}
}

// UpdateBlacklist 按 add / remove / set 修改黑名单，返回 (新黑名单, 被拒绝的项及原因)。
func (r *ProcessRegistry) UpdateBlacklist(action string, names []string) ([]string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rejected []string
	switch action {
	case "set":
		r.blacklist = nil
		fallthrough
	case "add":
		for _, raw := range names {
			n, ok := cleanProcEntry(raw)
			if !ok {
				rejected = append(rejected, strings.TrimSpace(raw)+"（名称无效；关键字格式 kw:关键字，至少 2 个字符）")
				continue
			}
			if !isProcKeyword(n) && protectedProcs[n] {
				rejected = append(rejected, n+"（系统关键进程，禁止封禁）")
				continue
			}
			if !containsStr(r.blacklist, n) {
				r.blacklist = append(r.blacklist, n)
			}
		}
	case "remove":
		for _, raw := range names {
			n, ok := cleanProcEntry(raw)
			if !ok {
				continue
			}
			r.blacklist = removeStr(r.blacklist, n)
		}
	}
	if len(r.blacklist) > 100 {
		r.blacklist = r.blacklist[:100]
	}
	sort.Strings(r.blacklist)
	r.pruneDisabledLocked() // 被移出的条目顺带清理勾选状态；新增条目默认启用（勾选）
	r.saveLocked()
	out := make([]string, len(r.blacklist))
	copy(out, r.blacklist)
	return out, rejected
}

// SystemProcs 返回系统进程列表副本。
func (r *ProcessRegistry) SystemProcs() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.systemProcs))
	copy(out, r.systemProcs)
	return out
}

// UpdateSystemProcs 按 add / remove / set / reset 修改系统进程列表，返回 (新列表, 被拒绝的项及原因)。
// 该列表只影响服务端「进程统计」的默认展示，不影响黑名单下发与查杀。
func (r *ProcessRegistry) UpdateSystemProcs(action string, names []string) ([]string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rejected []string
	switch action {
	case "reset":
		r.systemProcs = defaultSystemProcs()
	case "set":
		r.systemProcs = nil
		fallthrough
	case "add":
		for _, raw := range names {
			n, ok := cleanSysProcName(raw)
			if !ok {
				rejected = append(rejected, strings.TrimSpace(raw)+"（进程名无效；支持进程名，如 svchost.exe）")
				continue
			}
			if !containsStr(r.systemProcs, n) {
				r.systemProcs = append(r.systemProcs, n)
			}
		}
	case "remove":
		for _, raw := range names {
			n, ok := cleanSysProcName(raw)
			if !ok {
				continue
			}
			r.systemProcs = removeStr(r.systemProcs, n)
		}
	}
	if len(r.systemProcs) > 200 {
		r.systemProcs = r.systemProcs[:200]
	}
	sort.Strings(r.systemProcs)
	r.saveLocked()
	out := make([]string, len(r.systemProcs))
	copy(out, r.systemProcs)
	return out, rejected
}

// Report 记录一台学生机的进程快照。
func (r *ProcessRegistry) Report(id string, procs []ProcItem) {
	if !safeClientID(id) {
		return
	}
	clean := make([]ProcItem, 0, len(procs))
	seen := make(map[string]int)
	for _, p := range procs {
		name := strings.ToLower(strings.TrimSpace(p.Name))
		if name == "" || len(name) > 80 {
			continue
		}
		if idx, ok := seen[name]; ok {
			clean[idx].Count += p.Count
			clean[idx].PIDs = append(clean[idx].PIDs, p.PIDs...)
			if len(clean[idx].PIDs) > 8 {
				clean[idx].PIDs = clean[idx].PIDs[:8]
			}
			continue
		}
		seen[name] = len(clean)
		p.Name = name
		if p.Count <= 0 {
			p.Count = 1
		}
		if len(p.PIDs) > 8 {
			p.PIDs = p.PIDs[:8]
		}
		clean = append(clean, p)
		if len(clean) >= 300 {
			break
		}
	}
	sort.Slice(clean, func(i, j int) bool { return clean[i].Name < clean[j].Name })
	r.mu.Lock()
	r.hosts[id] = &procReport{ID: id, Updated: time.Now(), Procs: clean}
	r.mu.Unlock()
}

// DropHost 移除某台学生机的进程快照（学生机被删除记录时调用）。
func (r *ProcessRegistry) DropHost(id string) {
	r.mu.Lock()
	delete(r.hosts, id)
	r.mu.Unlock()
}

// ProcSummaryItem 是按进程名汇总的一条统计：有多少台学生机在运行该进程。
type ProcSummaryItem struct {
	Name      string `json:"name"`             // 进程名（小写，如 chrome.exe）
	Students  int    `json:"students"`         // 运行该进程的学生机台数
	Instances int    `json:"instances"`        // 进程实例总数
	System    bool   `json:"system,omitempty"` // 是否属于系统进程列表（仅在 includeSystem 时可能出现）
}

// Summary 按进程名汇总所有学生机的进程快照（q 非空时只保留名称包含 q 的进程），
// 按「学生机台数降序 → 实例数降序 → 进程名」排序。
// includeSystem 为 false（默认）时，系统进程列表内的进程不计入统计，其种类数作为第二个返回值返回。
func (r *ProcessRegistry) Summary(q string, includeSystem bool) ([]ProcSummaryItem, int) {
	q = strings.ToLower(strings.TrimSpace(q))
	r.mu.Lock()
	defer r.mu.Unlock()
	sys := make(map[string]bool, len(r.systemProcs))
	for _, n := range r.systemProcs {
		sys[n] = true
	}
	idx := make(map[string]int)
	out := make([]ProcSummaryItem, 0, 32)
	hidden := make(map[string]bool)
	for _, h := range r.hosts {
		for _, p := range h.Procs {
			if q != "" && !strings.Contains(p.Name, q) {
				continue
			}
			isSys := sys[p.Name]
			if isSys && !includeSystem {
				hidden[p.Name] = true
				continue
			}
			if i, ok := idx[p.Name]; ok {
				out[i].Students++
				out[i].Instances += p.Count
				continue
			}
			idx[p.Name] = len(out)
			out = append(out, ProcSummaryItem{Name: p.Name, Students: 1, Instances: p.Count, System: isSys})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Students != out[j].Students {
			return out[i].Students > out[j].Students
		}
		if out[i].Instances != out[j].Instances {
			return out[i].Instances > out[j].Instances
		}
		return out[i].Name < out[j].Name
	})
	return out, len(hidden)
}

// Snapshot 返回各学生机进程快照。nameFilter 非空时只保留匹配的进程（不区分大小写），
// 且只返回包含匹配进程的机器。
func (r *ProcessRegistry) Snapshot(nameFilter string) []HostProcesses {
	nameFilter = strings.ToLower(strings.TrimSpace(nameFilter))
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]HostProcesses, 0, len(r.hosts))
	for _, h := range r.hosts {
		hp := HostProcesses{ID: h.ID, Procs: make([]ProcItem, 0, len(h.Procs))}
		if !h.Updated.IsZero() {
			hp.Updated = h.Updated.Format(time.RFC3339)
		}
		for _, p := range h.Procs {
			if nameFilter != "" && !strings.Contains(p.Name, nameFilter) {
				continue
			}
			hp.Procs = append(hp.Procs, p)
		}
		if nameFilter != "" && len(hp.Procs) == 0 {
			continue
		}
		out = append(out, hp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (r *ProcessRegistry) saveLocked() {
	if r.file == "" {
		return
	}
	sys := r.systemProcs
	if sys == nil {
		sys = []string{} // 保证落盘为 []，重新加载时才能区分"清空"与"未配置"
	}
	data, err := jsonMarshalIndent(struct {
		Mode                  string   `json:"mode"`
		Blacklist             []string `json:"blacklist"`
		Disabled              []string `json:"disabled,omitempty"`
		SystemProcesses       []string `json:"system_processes"`
		SystemDefaultsVersion int      `json:"system_defaults_version"`
	}{Mode: r.modeOrBlacklistLocked(), Blacklist: r.blacklist, Disabled: r.disabledListLocked(), SystemProcesses: sys, SystemDefaultsVersion: systemProcsDefaultsVersion})
	if err != nil {
		return
	}
	tmp := r.file + ".tmp"
	if os.WriteFile(tmp, data, 0644) != nil {
		return
	}
	_ = os.Rename(tmp, r.file)
}

func (r *ProcessRegistry) load() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == "" {
		return
	}
	data, err := os.ReadFile(r.file)
	if err != nil {
		return
	}
	st := struct {
		Mode                  string    `json:"mode"`
		Blacklist             []string  `json:"blacklist"`
		Disabled              []string  `json:"disabled"`
		SystemProcesses       *[]string `json:"system_processes"`
		SystemDefaultsVersion int       `json:"system_defaults_version"`
	}{}
	if jsonUnmarshal(data, &st) != nil {
		return
	}
	// 名单模式：旧版文件无 mode 字段或值非法时回落黑名单模式
	if m, err := rules.NormalizeMode(st.Mode); err == nil {
		r.mode = m
	} else {
		r.mode = rules.ModeBlacklist
	}
	r.blacklist = nil
	for _, n := range st.Blacklist {
		if c, ok := cleanProcEntry(n); ok && !containsStr(r.blacklist, c) && (isProcKeyword(c) || !protectedProcs[c]) {
			r.blacklist = append(r.blacklist, c)
		}
	}
	sort.Strings(r.blacklist)
	// 停用（未勾选）条目：旧版文件没有该字段时为空，名单内全部条目照常生效。
	r.disabled = make(map[string]bool)
	for _, n := range st.Disabled {
		if c, ok := cleanProcEntry(n); ok && containsStr(r.blacklist, c) {
			r.disabled[c] = true
		}
	}
	// 未配置过系统进程列表（旧版本 processes.json 无该字段）时使用默认列表。
	if st.SystemProcesses == nil {
		r.systemProcs = defaultSystemProcs()
	} else {
		r.systemProcs = nil
		for _, n := range *st.SystemProcesses {
			if c, ok := cleanSysProcName(n); ok && !containsStr(r.systemProcs, c) {
				r.systemProcs = append(r.systemProcs, c)
			}
		}
		if len(r.systemProcs) > 200 {
			r.systemProcs = r.systemProcs[:200]
		}
		// 旧版内置清单升级：把当前版本新增的默认系统进程并入已保存清单（不删除用户自定义项）
		mergeDefaults := st.SystemDefaultsVersion < systemProcsDefaultsVersion
		if mergeDefaults {
			for _, n := range defaultSystemProcs() {
				if !containsStr(r.systemProcs, n) {
					r.systemProcs = append(r.systemProcs, n)
				}
			}
			if len(r.systemProcs) > 200 {
				r.systemProcs = r.systemProcs[:200]
			}
		}
		sort.Strings(r.systemProcs)
		if mergeDefaults {
			r.saveLocked() // 记录新版本号，避免每次启动重复合并、覆盖用户后续移出
		}
	}
}

func containsStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func removeStr(list []string, s string) []string {
	out := list[:0]
	for _, v := range list {
		if v != s {
			out = append(out, v)
		}
	}
	return out
}

// ---- HTTP 接口 ----

// clientProcessesRequest 是客户端上报进程快照的请求体。
type clientProcessesRequest struct {
	ID        string     `json:"id"`
	Processes []ProcItem `json:"processes"`
}

// handleClientProcesses 接收学生端上报的进程快照（免鉴权，学生端无管理密码）。
func (s *Server) handleClientProcesses(w http.ResponseWriter, r *http.Request) {
	var req clientProcessesRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if !safeClientID(req.ID) {
		http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
		return
	}
	s.procs.Report(req.ID, req.Processes)
	writeJSON(w, map[string]any{
		// 只下发已启用（勾选）的条目：未勾选的保留在名单里但不拦截
		"ok": true, "blacklist": s.procs.ActiveBlacklist(),
		"mode": s.procs.Mode(), "system_processes": s.procs.SystemProcs(),
	})
}

// handleProcessesSummary 返回按进程名汇总的统计（进程名 → 运行它的学生机台数/实例数）。
// 默认不统计「系统进程列表」内的进程；?include_system=1 时一并返回。
func (s *Server) handleProcessesSummary(w http.ResponseWriter, r *http.Request) {
	inc := r.URL.Query().Get("include_system")
	includeSystem := inc == "1" || strings.EqualFold(inc, "true")
	items, hidden := s.procs.Summary(r.URL.Query().Get("q"), includeSystem)
	writeJSON(w, map[string]any{
		"items":              items,
		"blacklist":          s.procs.Blacklist(),
		"blacklist_disabled": s.procs.DisabledList(),
		"process_mode":       s.procs.Mode(),
		"system_processes":   s.procs.SystemProcs(),
		"hidden_system":      hidden,
		"updated":            time.Now().Format(time.RFC3339),
	})
}

// handleProcessSystemProcs 维护「系统进程列表」：
// 名单内进程默认不参与进程统计，且进程白名单模式下默认放行；
// action=add/remove/set/reset，names 为进程名列表。变更会广播下发客户端（白名单默认放行需要）。
func (s *Server) handleProcessSystemProcs(w http.ResponseWriter, r *http.Request) {
	var req processBlacklistRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	switch req.Action {
	case "add", "remove", "set", "reset":
	default:
		http.Error(w, `{"error":"未知操作"}`, http.StatusBadRequest)
		return
	}
	list, rejected := s.procs.UpdateSystemProcs(req.Action, req.Names)
	log.Printf("[服务端] 系统进程列表 %s：%d 项（拒绝 %d 项）", req.Action, len(list), len(rejected))
	// 系统进程列表影响白名单模式的默认放行，需同步客户端
	s.store.BumpVersion()
	s.notifyChanged()
	writeJSON(w, map[string]any{"ok": true, "system_processes": list, "rejected": rejected})
}

// handleProcesses 返回进程名单 + 名单模式 + 各学生机进程快照（可按进程名筛选学生机）。
func (s *Server) handleProcesses(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	snap := s.procs.Snapshot(name)
	for i := range snap {
		st, ok := s.students.Get(snap[i].ID)
		if ok {
			snap[i].Name = st.Name
			snap[i].IP = st.IP
			snap[i].Online = st.Online
		}
	}
	writeJSON(w, map[string]any{
		"blacklist":          s.procs.Blacklist(),
		"blacklist_disabled": s.procs.DisabledList(),
		"process_mode":       s.procs.Mode(),
		"hosts":              snap,
	})
}

// processBlacklistRequest 是修改进程名单（黑名单/白名单）与模式的请求体。
type processBlacklistRequest struct {
	Action string   `json:"action"` // add / remove / set / mode / enable / disable
	Names  []string `json:"names"`
	Mode   string   `json:"mode"` // blacklist / whitelist（可选）
}

// handleProcessBlacklist 修改进程名单/名单模式/勾选状态并广播下发（客户端秒级生效）。
// enable / disable 用于勾选与取消勾选：未勾选的条目保留在名单里但不生效（不下发给客户端）。
func (s *Server) handleProcessBlacklist(w http.ResponseWriter, r *http.Request) {
	var req processBlacklistRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	switch req.Action {
	case "add", "remove", "set", "mode", "enable", "disable":
	default:
		http.Error(w, `{"error":"未知操作"}`, http.StatusBadRequest)
		return
	}
	if req.Action == "mode" && strings.TrimSpace(req.Mode) == "" {
		http.Error(w, `{"error":"缺少名单模式"}`, http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Mode) != "" {
		if _, err := rules.NormalizeMode(req.Mode); err != nil {
			http.Error(w, `{"error":"无效的名单模式"}`, http.StatusBadRequest)
			return
		}
		if _, err := s.procs.SetMode(req.Mode); err != nil {
			http.Error(w, `{"error":"切换名单模式失败"}`, http.StatusBadRequest)
			return
		}
	}
	list := s.procs.Blacklist()
	disabled := s.procs.DisabledList()
	var rejected []string
	switch req.Action {
	case "mode":
	case "enable", "disable":
		list, disabled, rejected = s.procs.SetDisabled(req.Action, req.Names)
	default:
		list, rejected = s.procs.UpdateBlacklist(req.Action, req.Names)
		disabled = s.procs.DisabledList()
	}
	modeLabel := "黑名单模式"
	switch s.procs.Mode() {
	case rules.ModeWhitelist:
		modeLabel = "白名单模式"
	case rules.ModeOpen:
		modeLabel = "开放模式"
	}
	log.Printf("[服务端] 进程名单 %s（%s）：%v（已启用 %d / 共 %d，拒绝 %d 项）",
		req.Action, modeLabel, list, len(s.procs.ActiveBlacklist()), len(list), len(rejected))
	// 任意变更（含移出、切换模式、勾选状态）都需要唤醒客户端重新拉取名单
	s.store.BumpVersion()
	s.notifyChanged()
	writeJSON(w, map[string]any{
		"ok": true, "blacklist": list, "blacklist_disabled": disabled,
		"mode": s.procs.Mode(), "rejected": rejected,
	})
}

// processKillRequest 是批量结束进程的请求体。
// targets 按学生机分组：每台机器要结束的进程名列表。
type processKillRequest struct {
	Targets []struct {
		ID    string   `json:"id"`
		Names []string `json:"names"`
	} `json:"targets"`
}

// handleProcessKill 批量结束进程：向选中的在线学生机下发一次性动作任务。
func (s *Server) handleProcessKill(w http.ResponseWriter, r *http.Request) {
	var req processKillRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	var targets []execActionTarget
	var skipped int
	for _, t := range req.Targets {
		if !safeClientID(t.ID) {
			continue
		}
		var names []string
		for _, n := range t.Names {
			if c := cleanProcName(n); c != "" && !containsStr(names, c) {
				names = append(names, c)
			}
		}
		if len(names) == 0 {
			continue
		}
		if !s.students.Online(t.ID) {
			skipped++
			continue
		}
		targets = append(targets, execActionTarget{ClientID: t.ID, Text: strings.Join(names, ",")})
	}
	if len(targets) == 0 {
		http.Error(w, `{"error":"所选学生机均离线或未选择进程"}`, http.StatusBadRequest)
		return
	}
	task := s.exec.DispatchAction(ExecShellProcess, "kill_process", "结束进程", targets, remoteIP(r), s.students.NameOf)
	log.Printf("[服务端] 批量结束进程：%d 台（跳过离线 %d 台），来源 %s", len(targets), skipped, remoteIP(r))
	s.store.BumpVersion()
	s.notifyChanged()
	writeJSON(w, map[string]any{
		"ok":      true,
		"task_id": task.ID,
		"targets": len(targets),
		"skipped": skipped,
	})
}
