package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

// 本文件实现客户端的"进程黑名单"与"进程快照上报"：
//   - 每 5 秒用 Toolhelp32 枚举本机进程，按进程名聚合后上报服务端（管理页按进程名筛选学生机）；
//   - 每 2 秒检查进程黑名单（随规则载荷下发），命中则结束进程（系统关键进程与自身除外）；
//   - 提供 killProcessesByName 供服务端"批量结束进程"动作调用。

const (
	th32csSnapProcess = 0x00000002
	processTerminate  = 0x0001
	stillActive       = 259
)

var (
	kernel32DLL          = syscall.NewLazyDLL("kernel32.dll")
	procCreateToolhelp32 = kernel32DLL.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW  = kernel32DLL.NewProc("Process32FirstW")
	procProcess32NextW   = kernel32DLL.NewProc("Process32NextW")
	procOpenProcess      = kernel32DLL.NewProc("OpenProcess")
	procTerminateProcess = kernel32DLL.NewProc("TerminateProcess")
	procCloseHandle      = kernel32DLL.NewProc("CloseHandle")
)

type processEntry32W struct {
	Size            uint32
	CntUsage        uint32
	ProcessID       uint32
	DefaultHeapID   uintptr
	ModuleID        uint32
	CntThreads      uint32
	ParentProcessID uint32
	PriClassBase    int32
	Flags           uint32
	ExeFile         [260]uint16
}

// procItem 是一个进程名对应的实例信息（与服务端 ProcItem 对应）。
type procItem struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
	PIDs  []int  `json:"pids,omitempty"`
}

// snapshotProcesses 枚举本机进程，按进程名（小写）聚合，返回进程列表。
func snapshotProcesses() []procItem {
	h, _, _ := procCreateToolhelp32.Call(th32csSnapProcess, 0)
	if h == 0 || h == ^uintptr(0) {
		return nil
	}
	defer procCloseHandle.Call(h)
	var e processEntry32W
	e.Size = uint32(unsafe.Sizeof(e))
	idx := make(map[string]int)
	out := make([]procItem, 0, 64)
	r, _, _ := procProcess32FirstW.Call(h, uintptr(unsafe.Pointer(&e)))
	for r != 0 {
		name := utf16ToString(e.ExeFile[:])
		if name != "" {
			key := strings.ToLower(name)
			if i, ok := idx[key]; ok {
				out[i].Count++
				if len(out[i].PIDs) < 8 {
					out[i].PIDs = append(out[i].PIDs, int(e.ProcessID))
				}
			} else {
				idx[key] = len(out)
				out = append(out, procItem{Name: key, Count: 1, PIDs: []int{int(e.ProcessID)}})
			}
		}
		r, _, _ = procProcess32NextW.Call(h, uintptr(unsafe.Pointer(&e)))
	}
	return out
}

// utf16ToString 把以 0 结尾的 UTF-16 缓冲区转为字符串。
func utf16ToString(buf []uint16) string {
	n := 0
	for n < len(buf) && buf[n] != 0 {
		n++
	}
	return string(utf16.Decode(buf[:n]))
}

// protectedProcessName 判断进程名是否属于不可结束的系统关键进程（含客户端自身）。
func protectedProcessName(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "system", "system idle process", "registry", "memory compression",
		"smss.exe", "csrss.exe", "wininit.exe", "services.exe", "lsass.exe",
		"winlogon.exe", "svchost.exe", "dwm.exe", "explorer.exe", "fontdrvhost.exe",
		"sihost.exe", "taskhostw.exe", "ctfmon.exe", "conhost.exe", "lsaiso.exe",
		"logonui.exe", "spoolsv.exe", "audiodg.exe", "urlblock-client.exe", "urlblock-server.exe":
		return true
	}
	if exe, err := os.Executable(); err == nil {
		if strings.ToLower(filepath.Base(exe)) == name {
			return true
		}
	}
	return false
}

// protectedProcess 判断是否为不可结束的系统关键进程（含客户端自身）。
func protectedProcess(name string, pid int) bool {
	if protectedProcessName(name) {
		return true
	}
	if pid <= 4 {
		return true
	}
	self := os.Getpid()
	if pid == self || pid == os.Getppid() {
		return true
	}
	return false
}

// terminatePID 结束指定 PID 的进程。
func terminatePID(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("无效 PID")
	}
	h, _, err := procOpenProcess.Call(processTerminate, 0, uintptr(pid))
	if h == 0 {
		return fmt.Errorf("打开进程失败: %v", err)
	}
	defer procCloseHandle.Call(h)
	r, _, err := procTerminateProcess.Call(h, 1)
	if r == 0 {
		return fmt.Errorf("结束进程失败: %v", err)
	}
	return nil
}

// procRuleSet 是客户端当前生效的进程名单规则：名单条目、模式与系统进程列表。
//   - 黑名单模式：命中条目（进程名精确 / kw: 关键字包含）的进程结束；
//   - 白名单模式：未命中条目且不在系统进程列表内的进程结束（系统关键进程与自身始终放行）；
//   - 开放模式：不结束任何进程（名单与系统进程列表仅用于展示）。
type procRuleSet struct {
	entries   []string        // 归一化条目（小写；关键字条目形如 kw:xxx）
	system    map[string]bool // 系统进程列表（进程名小写）
	whitelist bool            // 是否白名单模式
	open      bool            // 是否开放模式（全部放行，不结束任何进程）
}

// procBlacklist 是客户端共享的进程名单规则（由轮询器热更新，监控协程读取）。
type procBlacklist struct {
	v atomic.Value // procRuleSet
}

func newProcBlacklist() *procBlacklist {
	b := &procBlacklist{}
	b.v.Store(procRuleSet{})
	return b
}

// Set 热更新进程名单规则：names 为名单条目，mode 为 blacklist / whitelist / open，system 为系统进程列表。
func (b *procBlacklist) Set(names []string, mode string, system []string) {
	entries := make([]string, 0, len(names))
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n != "" {
			entries = append(entries, n)
		}
	}
	sys := make(map[string]bool, len(system))
	for _, n := range system {
		n = strings.ToLower(strings.TrimSpace(n))
		if n != "" {
			sys[n] = true
		}
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	b.v.Store(procRuleSet{
		entries:   entries,
		system:    sys,
		whitelist: mode == "whitelist",
		open:      mode == "open",
	})
}

// Rules 返回当前进程名单规则（条目切片与系统映射为只读共享，调用方不要修改）。
func (b *procBlacklist) Rules() procRuleSet {
	if v, ok := b.v.Load().(procRuleSet); ok {
		return v
	}
	return procRuleSet{}
}

// ProcessMonitor 负责进程快照上报与进程黑名单查杀。
type ProcessMonitor struct {
	serverURL atomic.Value // string
	clientID  string
	client    *http.Client
	blacklist *procBlacklist
	lastSig   string
	lastSend  time.Time
	logMu     sync.Mutex
	lastLog   map[string]time.Time
}

// NewProcessMonitor 创建进程监控器。
func NewProcessMonitor(serverURL, clientID string, bl *procBlacklist) *ProcessMonitor {
	m := &ProcessMonitor{
		clientID:  clientID,
		client:    &http.Client{Timeout: 8 * time.Second},
		blacklist: bl,
		lastLog:   make(map[string]time.Time),
	}
	m.serverURL.Store(serverURL)
	return m
}

// SetServerURL 更新服务端地址（服务端迁移时跟随）。
func (m *ProcessMonitor) SetServerURL(u string) {
	if u != "" {
		m.serverURL.Store(u)
	}
}

// Run 启动上报与查杀两个循环（阻塞，建议放 goroutine）。
func (m *ProcessMonitor) Run() {
	go m.reportLoop()
	m.enforceLoop()
}

func (m *ProcessMonitor) reportLoop() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		m.reportOnce()
		<-ticker.C
	}
}

// reportOnce 上报一次进程快照（快照未变化时最多每 15 秒发一次，减少无谓流量）。
func (m *ProcessMonitor) reportOnce() {
	procs := snapshotProcesses()
	var sb strings.Builder
	for _, p := range procs {
		fmt.Fprintf(&sb, "%s:%d,", p.Name, p.Count)
	}
	sig := sb.String()
	now := time.Now()
	if sig == m.lastSig && now.Sub(m.lastSend) < 15*time.Second {
		return
	}
	body, err := json.Marshal(map[string]any{"id": m.clientID, "processes": procs})
	if err != nil {
		return
	}
	u, _ := m.serverURL.Load().(string)
	if u == "" {
		return
	}
	resp, err := m.client.Post(u+"/api/client/processes", "application/json; charset=utf-8", bytes.NewReader(body))
	if err != nil {
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	m.lastSig = sig
	m.lastSend = now
	// 服务端回传最新名单规则，作为兜底同步（主通道是规则载荷）
	var res struct {
		Blacklist []string `json:"blacklist"`
		Mode      string   `json:"mode"`
		System    []string `json:"system_processes"`
	}
	if json.NewDecoder(resp.Body).Decode(&res) == nil {
		m.blacklist.Set(res.Blacklist, res.Mode, res.System)
	}
}

// enforceLoop 每 2 秒检查一次黑名单，命中则结束进程。
func (m *ProcessMonitor) enforceLoop() {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		m.enforceOnce()
		<-ticker.C
	}
}

// procMatcher 是预先解析好的名单匹配器（遍历进程快照时复用，避免重复解析）。
type procMatcher struct {
	want      map[string]bool
	keywords  []string
	whitelist bool
	open      bool
	system    map[string]bool
}

// matcher 解析名单条目为匹配器：进程名精确条目与 kw: 关键字分开。
func (r procRuleSet) matcher() procMatcher {
	mp := procMatcher{
		want:      make(map[string]bool, len(r.entries)),
		whitelist: r.whitelist,
		open:      r.open,
		system:    r.system,
	}
	for _, n := range r.entries {
		if strings.HasPrefix(n, "kw:") {
			if kw := strings.TrimSpace(n[3:]); kw != "" {
				mp.keywords = append(mp.keywords, kw)
			}
			continue
		}
		mp.want[n] = true
	}
	return mp
}

// decide 判断某个进程名（小写）是否应被结束，返回是否结束与原因。
// 黑名单模式：命中名单条目才结束；白名单模式：未命中且不在系统进程列表内才结束（系统进程默认放行）；
// 开放模式：不结束任何进程。
func (mp procMatcher) decide(name string) (bool, string) {
	if mp.open {
		return false, ""
	}
	hit := mp.want[name]
	if !hit {
		for _, kw := range mp.keywords {
			if strings.Contains(name, kw) {
				hit = true
				break
			}
		}
	}
	if mp.whitelist {
		if hit || mp.system[name] {
			return false, ""
		}
		return true, "不在进程白名单内，已结束"
	}
	if hit {
		return true, "命中进程黑名单，已结束"
	}
	return false, ""
}

func (m *ProcessMonitor) enforceOnce() {
	rule := m.blacklist.Rules()
	if rule.open {
		return // 开放模式：全部放行，不结束任何进程
	}
	if len(rule.entries) == 0 && !rule.whitelist {
		return // 黑名单为空：不封禁任何进程
	}
	mp := rule.matcher()
	killed := 0
	for _, p := range snapshotProcesses() {
		name := strings.ToLower(p.Name)
		if protectedProcessName(name) {
			continue
		}
		kill, reason := mp.decide(name)
		if !kill {
			continue
		}
		for _, pid := range p.PIDs {
			if protectedProcess(name, pid) {
				continue
			}
			if err := terminatePID(pid); err == nil {
				killed++
			}
		}
		m.logKill(name, reason)
	}
	if killed > 0 {
		modeLabel := "黑名单"
		if rule.whitelist {
			modeLabel = "白名单"
		}
		log.Printf("[客户端] 进程%s查杀：本轮结束 %d 个进程", modeLabel, killed)
	}
}

// logKill 限制同一进程名的日志频率（30 秒一条），避免刷屏。
func (m *ProcessMonitor) logKill(name, msg string) {
	m.logMu.Lock()
	defer m.logMu.Unlock()
	if t, ok := m.lastLog[name]; ok && time.Since(t) < 30*time.Second {
		return
	}
	m.lastLog[name] = time.Now()
	log.Printf("[客户端] 进程 %s：%s", name, msg)
}

// killProcessesByName 结束指定进程名的全部实例（服务端"批量结束进程"动作用）。
// names 为进程名列表（如 chrome.exe）；返回执行摘要、退出码与错误信息。
func killProcessesByName(names []string) (string, int, string) {
	if len(names) == 0 {
		return "", -1, "未指定进程名"
	}
	want := make(map[string]bool, len(names))
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n != "" {
			want[n] = true
		}
	}
	procs := snapshotProcesses()
	var sb strings.Builder
	failed := 0
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" {
			continue
		}
		found := 0
		killed := 0
		for _, p := range procs {
			if p.Name != n {
				continue
			}
			for _, pid := range p.PIDs {
				found++
				if protectedProcess(n, pid) {
					failed++
					continue
				}
				if err := terminatePID(pid); err != nil {
					failed++
					fmt.Fprintf(&sb, "%s（PID %d）：结束失败：%v\n", n, pid, err)
				} else {
					killed++
				}
			}
		}
		if found == 0 {
			fmt.Fprintf(&sb, "%s：未找到运行中的进程\n", n)
		} else {
			fmt.Fprintf(&sb, "%s：已结束 %d 个进程（共 %d 个）\n", n, killed, found)
		}
	}
	code := 0
	if failed > 0 {
		code = 1
	}
	return strings.TrimRight(sb.String(), "\n"), code, ""
}
