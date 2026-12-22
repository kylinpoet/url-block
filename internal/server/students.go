package server

import (
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// Student 是一台已注册学生机的状态。
type Student struct {
	ID       string   `json:"id"`         // 客户端机器 ID
	Name     string   `json:"name"`       // 客户端上报的计算机名
	IP       string   `json:"ip"`         // 最近一次连接来源 IP
	Mode     string   `json:"mode"`       // default / block_all / allow_all
	Group    string   `json:"group"`      // 所属分组（机房），空串为未分组
	Seq      int64    `json:"seq"`        // 注册序号：首次登记时分配，列表排序的稳定依据
	LastSeen string   `json:"last_seen"`  // 最近心跳时间（RFC3339）
	Online   bool     `json:"online"`     // onlineWindow 内有心跳视为在线
	MAC      string   `json:"mac"`        // 生效的 MAC：手动指定优先，否则取客户端上报的第一个
	MACs     []string `json:"macs,omitempty"` // 客户端上报的网卡 MAC 列表（远程开机用）
	Row      int      `json:"row"`        // 机房布局：行号（1 起；0 表示未排位）
	Col      int      `json:"col"`        // 机房布局：列号（1 起；0 表示未排位）
	ClientVersion string `json:"client_version,omitempty"` // 客户端上报的自身版本号
}

// StudentRegistry 维护所有学生机的注册信息（含持久化、机房分组与服务端对外地址下发）。
type StudentRegistry struct {
	mu         sync.Mutex
	students   map[string]*studentEntry
	groups     []string // 分组顺序（与教师在管理页的排列一致），"未分组"恒排最后
	nextSeq    int64    // 下一个可用的注册序号
	file       string   // students.json 持久化路径；为空则纯内存
	serverURL  string   // 服务端对外地址（下发字段 server_url），管理页可设置
	layoutCols int      // 默认每行台数（如 12 表示一行 12 台）；未单独设置布局的机房都用它
	layoutRows int      // 默认排位行数；0 表示按人数自动推算
	// roomLayouts 保存各机房（分组）独立的布局参数，键为分组名。
	// 机房之间互不影响：不同机房可以有不同的每行台数与排位行数。
	roomLayouts map[string]layoutConfig
}

// studentEntry 是持久化/内存共用的学生条目。
// 字段必须导出，否则 encoding/json 无法反序列化（会导致重启后数据丢失）。
type studentEntry struct {
	ID       string    `json:"-"` // 机器 ID（与 students.json 的键相同，不重复持久化）
	Name     string    `json:"name,omitempty"`
	IP       string    `json:"ip"`
	Mode     string    `json:"mode"`
	Group    string    `json:"group,omitempty"`
	Seq      int64     `json:"seq"`
	LastSeen time.Time `json:"last_seen"`
	MAC      string    `json:"mac,omitempty"`       // 手动指定的 MAC（覆盖客户端上报值）
	MACs     []string  `json:"macs,omitempty"`      // 客户端上报的网卡 MAC 列表
	Row      int       `json:"row,omitempty"`       // 机房布局行号（1 起，0=未排位）
	Col      int       `json:"col,omitempty"`       // 机房布局列号（1 起，0=未排位）
	ClientVersion string `json:"client_version,omitempty"` // 客户端版本号（自动升级用）
}

// onlineWindow 是"在线"判定窗口。
// 必须显著大于服务端长轮询挂起上限（longPollWait），否则长轮询中的客户端
// 在下一次 Touch 之前就会被误判为离线。
const onlineWindow = 100 * time.Second

// NewStudentRegistry 创建注册表，并尝试从 file 加载；file 为空则纯内存。
func NewStudentRegistry() *StudentRegistry {
	return &StudentRegistry{
		students:    make(map[string]*studentEntry),
		layoutCols:  DefaultLayoutCols,
		roomLayouts: make(map[string]layoutConfig),
	}
}

// SetFile 设置持久化文件并立即加载（服务端启动时调用）。
func (r *StudentRegistry) SetFile(file string) {
	r.mu.Lock()
	r.file = file
	r.mu.Unlock()
	r.load()
}

// Touch 记录学生机心跳（存在则刷新，不存在则注册为 default 模式并分配注册序号）。
// name 为客户端上报的计算机名，为空时保留原值（避免旧版客户端清空）。
// macs 为客户端上报的网卡 MAC 列表（远程开机用），为空时保留原值。
func (r *StudentRegistry) Touch(id, ip, name string, macs []string) {
	r.TouchInfo(id, ip, name, macs, "")
}

// TouchInfo 同 Touch，并记录客户端上报的自身版本号（自动升级用）。
func (r *StudentRegistry) TouchInfo(id, ip, name string, macs []string, clientVer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	clientVer = cleanVersion(clientVer)
	if e, ok := r.students[id]; ok {
		e.IP = ip
		if name != "" {
			e.Name = name
		}
		e.LastSeen = now
		if e.Mode == "" {
			e.Mode = ModeDefault
		}
		if len(macs) > 0 && !sameMACList(e.MACs, macs) {
			e.MACs = append([]string(nil), macs...)
			r.saveLocked()
		}
		if clientVer != "" && e.ClientVersion != clientVer {
			e.ClientVersion = clientVer
			r.saveLocked()
		}
		return
	}
	r.students[id] = &studentEntry{
		ID: id, Name: name, IP: ip, Mode: ModeDefault, Seq: r.nextSeq, LastSeen: now,
		MACs: append([]string(nil), macs...), ClientVersion: clientVer,
	}
	r.nextSeq++
	r.saveLocked()
}

// cleanVersion 清洗客户端上报的版本号（仅允许数字、字母、点、横线、下划线，最长 32）。
func cleanVersion(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 32 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '.' || c == '-' || c == '_'
		if !ok {
			return ""
		}
	}
	return s
}

// Get 返回某台学生机的列表视图信息（不存在返回 false）。
func (r *StudentRegistry) Get(id string) (Student, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.students[id]
	if !ok {
		return Student{}, false
	}
	mode := e.Mode
	if mode == "" {
		mode = ModeDefault
	}
	mac := e.MAC
	if mac == "" && len(e.MACs) > 0 {
		mac = e.MACs[0]
	}
	lastSeen := ""
	if !e.LastSeen.IsZero() {
		lastSeen = e.LastSeen.Format(time.RFC3339)
	}
	return Student{
		ID: id, Name: e.Name, IP: e.IP, Mode: mode, Group: e.Group, Seq: e.Seq,
		LastSeen: lastSeen,
		Online:   !e.LastSeen.IsZero() && time.Since(e.LastSeen) < onlineWindow,
		MAC:      mac, MACs: append([]string(nil), e.MACs...),
		Row: e.Row, Col: e.Col, ClientVersion: e.ClientVersion,
	}, true
}

// Mode 返回学生机当前模式；未注册返回 default。
func (r *StudentRegistry) Mode(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.students[id]; ok && e.Mode != "" {
		return e.Mode
	}
	return ModeDefault
}

// NameOf 返回指定机器 ID 的计算机名；未注册返回空串。
func (r *StudentRegistry) NameOf(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.students[id]; ok {
		return e.Name
	}
	return ""
}

// IPOf 返回指定机器 ID 最近一次连接的来源 IP；未注册返回空串。
func (r *StudentRegistry) IPOf(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if e, ok := r.students[id]; ok {
		return e.IP
	}
	return ""
}

// Online 返回指定机器当前是否在线（onlineWindow 内有心跳）。
func (r *StudentRegistry) Online(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.students[id]
	if !ok || e.LastSeen.IsZero() {
		return false
	}
	return time.Since(e.LastSeen) < onlineWindow
}

// MACOf 返回该机生效的 MAC 地址（远程开机用）：
// 手动指定的值优先，否则取客户端上报的第一个 MAC；都没有则返回空串。
func (r *StudentRegistry) MACOf(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.students[id]
	if !ok {
		return ""
	}
	if e.MAC != "" {
		return e.MAC
	}
	if len(e.MACs) > 0 {
		return e.MACs[0]
	}
	return ""
}

// SetMAC 设置/清除该机手动指定的 MAC（覆盖客户端上报值）。
// mac 为空串表示清除手动值、回到"用客户端上报的 MAC"。
// 返回 false 表示机器不存在。
func (r *StudentRegistry) SetMAC(id, mac string) bool {
	mac = strings.ToLower(strings.TrimSpace(mac))
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.students[id]
	if !ok {
		return false
	}
	if e.MAC == mac {
		return true
	}
	e.MAC = mac
	r.saveLocked()
	return true
}

// SetModes 批量设置学生机模式并持久化，返回成功设置的台数（忽略不存在的 ID）。
func (r *StudentRegistry) SetModes(ids []string, mode string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, id := range ids {
		e, ok := r.students[id]
		if !ok {
			continue
		}
		e.Mode = mode
		n++
	}
	if n > 0 {
		r.saveLocked()
	}
	return n
}

// SetGroups 批量把学生机移入指定分组（group 为空串表示移出分组），
// 返回成功设置的台数。分组不存在时会自动创建，保证管理页不会因拼写丢失分组。
func (r *StudentRegistry) SetGroups(ids []string, group string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	group = cleanGroupName(group)
	if group != "" {
		if _, ok := r.findGroupLocked(group); !ok {
			r.groups = append(r.groups, group)
		}
	}
	n := 0
	for _, id := range ids {
		e, ok := r.students[id]
		if !ok {
			continue
		}
		e.Group = group
		n++
	}
	if n > 0 {
		r.saveLocked()
	}
	return n
}

// Groups 返回分组名称列表（按教师排列的固定顺序）。
func (r *StudentRegistry) Groups() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.groups))
	copy(out, r.groups)
	return out
}

// AddGroup 新建分组，返回 false 表示名称非法或已存在。
func (r *StudentRegistry) AddGroup(name string) bool {
	name = cleanGroupName(name)
	if name == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.findGroupLocked(name); ok {
		return false
	}
	r.groups = append(r.groups, name)
	r.saveLocked()
	return true
}

// RenameGroup 重命名分组并同步更新名下学生机。from 不存在或 to 非法时返回 false。
func (r *StudentRegistry) RenameGroup(from, to string) bool {
	from, to = cleanGroupName(from), cleanGroupName(to)
	if from == "" || to == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	idx, ok := r.findGroupLocked(from)
	if !ok {
		return false
	}
	if to != from {
		if _, exists := r.findGroupLocked(to); exists {
			return false
		}
		r.groups[idx] = to
	}
	// 分组改名：该机房的独立布局参数一并迁移
	if c, ok := r.roomLayouts[from]; ok {
		delete(r.roomLayouts, from)
		r.roomLayouts[to] = c
	}
	for _, e := range r.students {
		if e.Group == from {
			e.Group = to
		}
	}
	r.saveLocked()
	return true
}

// DeleteGroup 删除分组（名下学生机回到"未分组"）。分组不存在时返回 false。
func (r *StudentRegistry) DeleteGroup(name string) bool {
	name = cleanGroupName(name)
	if name == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	idx, ok := r.findGroupLocked(name)
	if !ok {
		return false
	}
	r.groups = append(r.groups[:idx:idx], r.groups[idx+1:]...)
	delete(r.roomLayouts, name) // 机房删除后其独立布局参数也不再需要
	for _, e := range r.students {
		if e.Group == name {
			e.Group = ""
		}
	}
	r.saveLocked()
	return true
}

// Delete 批量删除学生机记录，返回实际删除的台数。
//
// 注意：删除只是清理服务端名册里的记录，不会影响该机客户端的运行；
// 该机下次上线时仍会自动重新注册（因为客户端一直在上报心跳）。
// 典型用途是清理测试机、已报废机器留下的僵尸记录。
func (r *StudentRegistry) Delete(ids []string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, id := range ids {
		if _, ok := r.students[id]; !ok {
			continue
		}
		delete(r.students, id)
		n++
	}
	if n > 0 {
		r.saveLocked()
	}
	return n
}

// ---- 机房布局（座位）管理 ----
//
// 座位用 (行 Row, 列 Col) 表示，均从 1 开始；Row/Col 为 0 表示该机未排位。
// 座位在**分组内**唯一：同一机房（分组）里两台机器不能占同一个格子，
// 不同机房各自从第 1 行第 1 列开始排，互不影响。

// DefaultLayoutCols 是默认每行台数（常见机房是 4 排 × 12 列）。
const DefaultLayoutCols = 12

// layoutConfig 是持久化的机房布局配置。
type layoutConfig struct {
	Cols int `json:"cols"` // 每行台数
	Rows int `json:"rows"` // 排位行数，0 表示按人数自动
}

// layoutPersist 是 students.json 里 layout 字段的持久化结构：
// Cols/Rows 是默认值，Rooms 保存各机房（分组）独立的布局参数。
type layoutPersist struct {
	Cols  int                      `json:"cols"`
	Rows  int                      `json:"rows"`
	Rooms map[string]layoutConfig `json:"rooms,omitempty"`
}

// clampInt 把 v 夹到 [lo, hi] 区间；越界时返回 def。
func clampInt(v, lo, hi, def int) int {
	if v < lo || v > hi {
		return def
	}
	return v
}

// LayoutConfig 返回默认布局配置：每行台数、排位行数（行数为 0 表示按人数自动）。
func (r *StudentRegistry) LayoutConfig() (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.layoutCols, r.layoutRows
}

// LayoutConfigFor 返回指定机房（分组）的布局参数。
// 该机房没有单独设置过时，返回默认参数（LayoutConfig）。
func (r *StudentRegistry) LayoutConfigFor(group string) (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.roomLayouts[group]; ok {
		return c.Cols, c.Rows
	}
	return r.layoutCols, r.layoutRows
}

// SetLayoutConfig 设置默认布局配置（每行台数、排位行数）并持久化。
// 非法值会被夹到合理范围内；rows 为 0 表示按人数自动推算行数。
// 已单独设置过布局的机房不受影响。
func (r *StudentRegistry) SetLayoutConfig(cols, rows int) {
	cols = clampInt(cols, 1, 64, DefaultLayoutCols)
	rows = clampInt(rows, 0, 64, 0)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.layoutCols, r.layoutRows = cols, rows
	r.saveLocked()
}

// SetLayoutConfigFor 设置某个机房（分组）独立的布局配置并持久化。
// group 为空串表示设置默认布局（对所有未单独设置布局的机房生效）。
func (r *StudentRegistry) SetLayoutConfigFor(group string, cols, rows int) {
	group = cleanGroupName(group)
	cols = clampInt(cols, 1, 64, DefaultLayoutCols)
	rows = clampInt(rows, 0, 64, 0)
	r.mu.Lock()
	defer r.mu.Unlock()
	if group == "" {
		r.layoutCols, r.layoutRows = cols, rows
	} else {
		if r.roomLayouts == nil {
			r.roomLayouts = make(map[string]layoutConfig)
		}
		r.roomLayouts[group] = layoutConfig{Cols: cols, Rows: rows}
	}
	r.saveLocked()
}

// RoomLayouts 返回各机房独立布局参数的副本（键为分组名）。
func (r *StudentRegistry) RoomLayouts() map[string]layoutConfig {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]layoutConfig, len(r.roomLayouts))
	for g, c := range r.roomLayouts {
		out[g] = c
	}
	return out
}

// SetSeats 批量设置学生机座位，返回成功设置的台数。
// row/col 任一为 0 表示清除这些机器的座位。
// 若目标座位已被同组其他机器占用，则占用者被挤成"未排位"（座位始终唯一）。
func (r *StudentRegistry) SetSeats(ids []string, row, col int) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if row <= 0 || col <= 0 {
		return r.clearSeatsLocked(ids)
	}
	n := 0
	for _, id := range ids {
		e, ok := r.students[id]
		if !ok {
			continue
		}
		// 抢占同组同座位：把原占用者的座位清空
		for oid, oe := range r.students {
			if oid == id || oe.Group != e.Group {
				continue
			}
			if oe.Row == row && oe.Col == col {
				oe.Row, oe.Col = 0, 0
			}
		}
		e.Row, e.Col = row, col
		n++
	}
	if n > 0 {
		r.saveLocked()
	}
	return n
}

// ClearSeats 批量清除学生机座位，返回成功清除的台数。
func (r *StudentRegistry) ClearSeats(ids []string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clearSeatsLocked(ids)
}

// MoveSeat 把某台机器移动到指定座位（管理页拖放用），返回 false 表示机器不存在。
//
// 语义：
//   - 目标座位为空 → 直接移入，原座位腾空；
//   - 目标座位已被**同组**其他机器占用 → 与对方交换位置
//     （对方若原来没有座位则变为未排位）；
//   - row/col 任一为 0 → 把该机移出座位（变为未排位）。
// 座位坐标在每个分组（机房）内独立，因此只检查同组占用者。
func (r *StudentRegistry) MoveSeat(id string, row, col int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.students[id]
	if !ok {
		return false
	}
	if row <= 0 || col <= 0 {
		if e.Row == 0 && e.Col == 0 {
			return true
		}
		e.Row, e.Col = 0, 0
		r.saveLocked()
		return true
	}
	// 目标座位上的同组机器：与它交换位置
	var other *studentEntry
	for _, oe := range r.students {
		if oe == e || oe.Group != e.Group {
			continue
		}
		if oe.Row == row && oe.Col == col {
			other = oe
			break
		}
	}
	if other != nil {
		other.Row, other.Col = e.Row, e.Col
	}
	e.Row, e.Col = row, col
	r.saveLocked()
	return true
}

// clearSeatsLocked 清除座位（调用方需持有锁）。
func (r *StudentRegistry) clearSeatsLocked(ids []string) int {
	n := 0
	for _, id := range ids {
		e, ok := r.students[id]
		if !ok {
			continue
		}
		if e.Row == 0 && e.Col == 0 {
			continue
		}
		e.Row, e.Col = 0, 0
		n++
	}
	if n > 0 {
		r.saveLocked()
	}
	return n
}

// AutoSeats 按给定顺序自动排布座位，返回 (已排位台数, 未能排位台数)。
// 这是 AutoSeatsSorted 的便捷包装：按传入顺序（登记先后）排位。
//
// 规则：
//   - 同一分组内独立从第 1 行第 1 列开始排（不同机房互不影响）；
//   - 每行 cols 台，cols<=0 时用当前配置；
//   - rows>0 时按固定行数铺满，超出 rows*cols 容量的机器留作"未排位"；
//     rows=0 时行数按人数自动推算。
// 自动排位会先清除这些机器原有座位（整体重排）。
func (r *StudentRegistry) AutoSeats(ids []string, cols, rows int) (int, int) {
	return r.AutoSeatsSorted(ids, cols, rows, SeatSortSeq)
}

// 自动排位的排序依据。
const (
	SeatSortSeq  = "seq"  // 按登记先后（默认）
	SeatSortIP   = "ip"   // 按 IP 地址（数值比较，机房内常见 DHCP 连续分配）
	SeatSortName = "name" // 按机器名
)

// AutoSeatsSorted 按指定排序依据自动排布座位，返回 (已排位台数, 未能排位台数)。
//
// sortBy 取值：seq（登记先后）/ ip（IP 数值序）/ name（机器名）；
// 其它值一律按 seq 处理。排序在**每个分组内部**进行，
// 同一机房内部按 IP 升序入座，不同机房各自从第 1 排第 1 座开始。
func (r *StudentRegistry) AutoSeatsSorted(ids []string, cols, rows int, sortBy string) (int, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cols <= 0 {
		cols = r.layoutCols
	}
	if cols <= 0 {
		cols = DefaultLayoutCols
	}
	if rows < 0 {
		rows = 0
	}
	// 按分组收集，保持传入顺序
	order := make([]string, 0, len(ids))
	grouped := make(map[string][]*studentEntry)
	for _, id := range ids {
		e, ok := r.students[id]
		if !ok {
			continue
		}
		e.Row, e.Col = 0, 0
		order = append(order, id)
		grouped[e.Group] = append(grouped[e.Group], e)
	}
	// 分组次序：先按教师排定的分组顺序，"未分组"（空名）恒排最后
	keys := make([]string, 0, len(grouped))
	seen := make(map[string]bool, len(grouped))
	for _, g := range r.groups {
		if _, ok := grouped[g]; ok && !seen[g] {
			keys = append(keys, g)
			seen[g] = true
		}
	}
	for _, id := range order {
		e := r.students[id]
		if e == nil {
			continue
		}
		if e.Group == "" && !seen[""] {
			keys = append(keys, "")
			seen[""] = true
		}
	}
	for _, id := range order {
		e := r.students[id]
		if e == nil || seen[e.Group] {
			continue
		}
		keys = append(keys, e.Group) // 分组已被删除的机器，按其原分组名独立排布
		seen[e.Group] = true
	}
	// 组内按指定依据排序
	for _, g := range keys {
		list := grouped[g]
		sortSeats(list, sortBy)
	}
	placed, unplaced := 0, 0
	for _, g := range keys {
		r.autoSeatsGroupLocked(grouped[g], cols, rows, &placed, &unplaced)
	}
	if placed+unplaced > 0 {
		r.saveLocked()
	}
	return placed, unplaced
}

// sortSeats 按指定依据对同一组内的机器排序（原地）。
// 排序键相同时用登记序号 + 机器 ID 兜底，保证结果绝对稳定。
func sortSeats(list []*studentEntry, sortBy string) {
	cmp := func(a, b *studentEntry) int {
		switch sortBy {
		case SeatSortIP:
			if c := compareIP(a.IP, b.IP); c != 0 {
				return c
			}
		case SeatSortName:
			if c := strings.Compare(a.Name, b.Name); c != 0 {
				return c
			}
		}
		if a.Seq != b.Seq {
			if a.Seq < b.Seq {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ID, b.ID)
	}
	sort.SliceStable(list, func(i, j int) bool { return cmp(list[i], list[j]) < 0 })
}

// compareIP 按 IPv4 数值大小比较两个 IP 字符串。
// 解析失败时退回字符串比较；空 IP 恒排在最后。
func compareIP(a, b string) int {
	na, oka := parseIPv4(a)
	nb, okb := parseIPv4(b)
	switch {
	case oka && okb:
		for i := 0; i < 4; i++ {
			if na[i] != nb[i] {
				if na[i] < nb[i] {
					return -1
				}
				return 1
			}
		}
		return 0
	case oka:
		return -1
	case okb:
		return 1
	}
	return strings.Compare(a, b)
}

// parseIPv4 解析 IPv4 地址为四段数字；格式非法时返回 ok=false。
func parseIPv4(s string) ([4]int, bool) {
	var out [4]int
	s = strings.TrimSpace(s)
	if s == "" {
		return out, false
	}
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return out, false
	}
	for i, p := range parts {
		if p == "" || len(p) > 3 {
			return out, false
		}
		n := 0
		for j := 0; j < len(p); j++ {
			c := p[j]
			if c < '0' || c > '9' {
				return out, false
			}
			n = n*10 + int(c-'0')
		}
		if n > 255 {
			return out, false
		}
		out[i] = n
	}
	return out, true
}

// autoSeatsGroupLocked 给同一分组内的机器依次排位（调用方需持有锁）。
func (r *StudentRegistry) autoSeatsGroupLocked(list []*studentEntry, cols, rows int, placed, unplaced *int) {
	if len(list) == 0 {
		return
	}
	capacity := 0
	if rows > 0 {
		capacity = rows * cols
	}
	idx := 0
	for _, e := range list {
		if rows > 0 && idx >= capacity {
			*unplaced++
			idx++
			continue
		}
		row := idx/cols + 1
		col := idx%cols + 1
		e.Row, e.Col = row, col
		*placed++
		idx++
	}
}

// List 返回学生机列表。
// 排序完全确定：分组顺序 → 列内比较 → 注册序号 → 机器 ID。
// 不依赖 map 迭代顺序，也不依赖时间戳是否相同，管理列表不会随机跳动。
func (r *StudentRegistry) List() []Student {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Student, 0, len(r.students))
	now := time.Now()
	for id, e := range r.students {
		mode := e.Mode
		if mode == "" {
			mode = ModeDefault
		}
		mac := e.MAC
		if mac == "" && len(e.MACs) > 0 {
			mac = e.MACs[0]
		}
		// 零值时间（从未上线或重启后已过期）输出空串，避免前端算出"负几千天"
		lastSeen := ""
		if !e.LastSeen.IsZero() {
			lastSeen = e.LastSeen.Format(time.RFC3339)
		}
		out = append(out, Student{
			ID:       id,
			Name:     e.Name,
			IP:       e.IP,
			Mode:     mode,
			Group:    e.Group,
			Seq:      e.Seq,
			LastSeen: lastSeen,
			Online:   !e.LastSeen.IsZero() && now.Sub(e.LastSeen) < onlineWindow,
			MAC:      mac,
			MACs:     append([]string(nil), e.MACs...),
			Row:      e.Row,
			Col:      e.Col,
			ClientVersion: e.ClientVersion,
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ga, gb := r.groupIndexLocked(a.Group), r.groupIndexLocked(b.Group)
		if ga != gb {
			return ga < gb
		}
		if a.Seq != b.Seq {
			return a.Seq < b.Seq
		}
		return a.ID < b.ID
	})
	return out
}

// groupIndexLocked 返回分组下标；未分组（或分组已被删除）返回 len(groups)，即排在所有分组之后。
// 调用方需持有锁。注意：该返回值不能用来判断"分组是否存在"，
// 因为 len(groups) 既表示未分组也表示查无此分组，请用 findGroupLocked。
func (r *StudentRegistry) groupIndexLocked(name string) int {
	if name == "" {
		return len(r.groups)
	}
	for i, g := range r.groups {
		if g == name {
			return i
		}
	}
	return len(r.groups)
}

// findGroupLocked 返回分组下标，不存在时返回 ok=false（与"未分组"严格区分）。
func (r *StudentRegistry) findGroupLocked(name string) (int, bool) {
	if name == "" {
		return 0, false
	}
	for i, g := range r.groups {
		if g == name {
			return i, true
		}
	}
	return 0, false
}

// SetServerURL 设置服务端对外地址（管理页配置，随规则下发）。
func (r *StudentRegistry) SetServerURL(u string) error {
	u = strings.TrimSpace(u)
	if u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		u = "http://" + u
	}
	if u != "" {
		if _, err := url.Parse(u); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.serverURL = u
	r.saveLocked()
	r.mu.Unlock()
	return nil
}

// ServerURL 返回当前配置的对外地址。
func (r *StudentRegistry) ServerURL() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.serverURL
}

// saveLocked 持久化（调用方需持有写锁）。失败仅忽略（内存态仍可用）。
func (r *StudentRegistry) saveLocked() {
	if r.file == "" {
		return
	}
	data, err := r.marshalLocked()
	if err != nil {
		return
	}
	tmp := r.file + ".tmp"
	if os.WriteFile(tmp, data, 0644) != nil {
		return
	}
	_ = os.Rename(tmp, r.file)
}

func (r *StudentRegistry) marshalLocked() ([]byte, error) {
	type persist struct {
		ServerURL string                  `json:"server_url,omitempty"`
		Groups    []string                `json:"groups,omitempty"`
		NextSeq   int64                   `json:"next_seq,omitempty"`
		Layout    *layoutPersist          `json:"layout,omitempty"`
		Students  map[string]studentEntry `json:"students"`
	}
	rooms := make(map[string]layoutConfig, len(r.roomLayouts))
	for g, c := range r.roomLayouts {
		rooms[g] = c
	}
	p := persist{
		ServerURL: r.serverURL,
		Groups:    append([]string(nil), r.groups...),
		NextSeq:   r.nextSeq,
		Layout: &layoutPersist{
			Cols:  r.layoutCols,
			Rows:  r.layoutRows,
			Rooms: rooms,
		},
		Students: make(map[string]studentEntry, len(r.students)),
	}
	for id, e := range r.students {
		p.Students[id] = *e
	}
	return jsonMarshalIndent(p)
}

// load 从持久化文件恢复。
func (r *StudentRegistry) load() {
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
		ServerURL string                  `json:"server_url"`
		Groups    []string                `json:"groups"`
		NextSeq   int64                   `json:"next_seq"`
		Layout    *layoutPersist          `json:"layout"`
		Students  map[string]studentEntry `json:"students"`
	}{}
	if jsonUnmarshal(data, &st) != nil {
		return
	}
	r.serverURL = st.ServerURL
	r.layoutCols = DefaultLayoutCols
	r.layoutRows = 0
	if r.roomLayouts == nil {
		r.roomLayouts = make(map[string]layoutConfig)
	}
	if st.Layout != nil {
		r.layoutCols = clampInt(st.Layout.Cols, 1, 64, DefaultLayoutCols)
		r.layoutRows = clampInt(st.Layout.Rows, 0, 64, 0)
		for g, c := range st.Layout.Rooms {
			g = cleanGroupName(g)
			if g == "" {
				continue
			}
			r.roomLayouts[g] = layoutConfig{
				Cols: clampInt(c.Cols, 1, 64, DefaultLayoutCols),
				Rows: clampInt(c.Rows, 0, 64, 0),
			}
		}
	}
	for _, g := range st.Groups {
		if g = cleanGroupName(g); g != "" {
			if _, ok := r.findGroupLocked(g); !ok {
				r.groups = append(r.groups, g)
			}
		}
	}
	// 旧版文件没有 seq 字段：先按机器 ID 字典序排好再补序号，
	// 保证升级后同一台机器始终落在同一个位置（不能依赖 map 迭代顺序）。
	ids := make([]string, 0, len(st.Students))
	for id := range st.Students {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		ent := st.Students[id]
		if ent.Mode == "" {
			ent.Mode = ModeDefault
		}
		if ent.Seq <= 0 {
			ent.Seq = r.nextSeq
		}
		if ent.Seq >= r.nextSeq {
			r.nextSeq = ent.Seq + 1
		}
		if ent.Group != "" {
			if _, ok := r.findGroupLocked(ent.Group); !ok {
				r.groups = append(r.groups, ent.Group)
			}
		}
		// 重启后不因旧时间戳误判为在线
		if time.Since(ent.LastSeen) > onlineWindow {
			ent.LastSeen = time.Time{}
		}
		e := ent
		e.ID = id
		r.students[id] = &e
	}
	if st.NextSeq > r.nextSeq {
		r.nextSeq = st.NextSeq
	}
}

// sameMACList 比较两个 MAC 列表是否相同（顺序敏感）。
func sameMACList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// cleanGroupName 清洗分组名：去控制字符、限长、去首尾空白。
func cleanGroupName(s string) string {
	rs := []rune(strings.TrimSpace(s))
	if len(rs) > 24 {
		rs = rs[:24]
	}
	out := make([]rune, 0, len(rs))
	for _, c := range rs {
		if c < 0x20 || c == 0x7f {
			continue
		}
		out = append(out, c)
	}
	return strings.TrimSpace(string(out))
}