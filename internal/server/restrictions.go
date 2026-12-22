package server

import (
	"log"
	"net/http"
	"os"
	"sort"
	"sync"
)

// 本文件实现"机房常用封禁"（系统策略开关）的服务端部分：
//   - 教师在管理页勾选禁用任务管理器 / 注册表编辑器 / 控制面板 / 命令提示符 / 运行 /
//     防火墙 / U 盘等，服务端持久化到 restrictions.json；
//   - 启用的策略随规则载荷（restrictions 字段）秒级下发到所有客户端；
//   - 客户端按策略写入注册表 / 关闭防火墙，取消勾选时自动恢复。

// RestrictionItem 描述一项可下发的机房策略。
type RestrictionItem struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Desc  string `json:"desc"`
	Admin bool   `json:"admin"` // 是否需要管理员权限（客户端非管理员时可能失败）
}

// restrictionItems 是所有支持的机房策略（顺序即管理页展示顺序）。
var restrictionItems = []RestrictionItem{
	{Key: "taskmgr", Label: "禁用任务管理器", Desc: "阻止学生打开任务管理器（Ctrl+Shift+Esc / taskmgr.exe）"},
	{Key: "regedit", Label: "禁用注册表编辑器", Desc: "阻止学生打开 regedit 修改注册表"},
	{Key: "controlpanel", Label: "禁用控制面板", Desc: "隐藏控制面板与系统设置入口"},
	{Key: "cmd", Label: "禁用命令提示符", Desc: "禁用 cmd.exe 与批处理脚本执行"},
	{Key: "run", Label: "禁用“运行”对话框", Desc: "阻止 Win+R 打开运行窗口"},
	{Key: "shutdown", Label: "禁用关机 / 重启", Desc: "隐藏开始菜单中的关机、重启、注销入口（NoClose）"},
	{Key: "firewall", Label: "关闭防火墙", Desc: "关闭 Windows 防火墙，避免拦截本地代理与远程工具", Admin: true},
	{Key: "usb", Label: "禁用 U 盘", Desc: "禁止 USB 存储设备读写（U 盘 / 移动硬盘）", Admin: true},
}

// knownRestriction 判断 key 是否为支持的策略。
func knownRestriction(key string) bool {
	for _, it := range restrictionItems {
		if it.Key == key {
			return true
		}
	}
	return false
}

// RestrictionRegistry 保存已启用的机房策略（全局，对所有学生机生效）。
type RestrictionRegistry struct {
	mu      sync.Mutex
	file    string
	enabled map[string]bool
}

// NewRestrictionRegistry 创建策略注册表。
func NewRestrictionRegistry() *RestrictionRegistry {
	return &RestrictionRegistry{enabled: make(map[string]bool)}
}

// SetFile 设置持久化文件并加载。
func (r *RestrictionRegistry) SetFile(file string) {
	r.mu.Lock()
	r.file = file
	r.mu.Unlock()
	r.load()
}

// List 返回已启用的策略 key（按定义顺序）。
func (r *RestrictionRegistry) List() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.enabled))
	for _, it := range restrictionItems {
		if r.enabled[it.Key] {
			out = append(out, it.Key)
		}
	}
	return out
}

// Set 用新的启用列表整体替换（忽略未知 key），并持久化。
func (r *RestrictionRegistry) Set(keys []string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	next := make(map[string]bool)
	for _, k := range keys {
		if knownRestriction(k) {
			next[k] = true
		}
	}
	r.enabled = next
	r.saveLocked()
	out := make([]string, 0, len(next))
	for _, it := range restrictionItems {
		if next[it.Key] {
			out = append(out, it.Key)
		}
	}
	return out
}

func (r *RestrictionRegistry) saveLocked() {
	if r.file == "" {
		return
	}
	keys := make([]string, 0, len(r.enabled))
	for k := range r.enabled {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	data, err := jsonMarshalIndent(struct {
		Enabled []string `json:"enabled"`
	}{Enabled: keys})
	if err != nil {
		return
	}
	tmp := r.file + ".tmp"
	if os.WriteFile(tmp, data, 0644) != nil {
		return
	}
	_ = os.Rename(tmp, r.file)
}

func (r *RestrictionRegistry) load() {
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
		Enabled []string `json:"enabled"`
	}{}
	if jsonUnmarshal(data, &st) != nil {
		return
	}
	r.enabled = make(map[string]bool)
	for _, k := range st.Enabled {
		if knownRestriction(k) {
			r.enabled[k] = true
		}
	}
}

// ---- HTTP 接口 ----

// handleGetRestrictions 返回可用的机房策略与当前启用状态。
func (s *Server) handleGetRestrictions(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{
		"items":   restrictionItems,
		"enabled": s.restrict.List(),
	})
}

// restrictionsRequest 是修改机房策略的请求体（整体替换启用列表）。
type restrictionsRequest struct {
	Enabled []string `json:"enabled"`
}

// handleSetRestrictions 保存机房策略并广播下发（客户端秒级生效）。
func (s *Server) handleSetRestrictions(w http.ResponseWriter, r *http.Request) {
	var req restrictionsRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	list := s.restrict.Set(req.Enabled)
	log.Printf("[服务端] 机房常用封禁已更新：%v", list)
	s.store.BumpVersion()
	s.notifyChanged()
	writeJSON(w, map[string]any{"ok": true, "enabled": list})
}
