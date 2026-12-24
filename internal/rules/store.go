package rules

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// 网址名单模式：
//   - blacklist：黑名单模式，拦截名单内网址；
//   - whitelist：白名单模式，仅放行名单内网址（其余全部拦截）；
//   - open：开放模式，全部放行（不使用任何名单，相当于临时解除网址管控）。
const (
	ModeBlacklist = "blacklist"
	ModeWhitelist = "whitelist"
	ModeOpen      = "open"
)

// NormalizeMode 归一化名单模式：空串视为黑名单；未知值返回错误。
func NormalizeMode(m string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "", ModeBlacklist:
		return ModeBlacklist, nil
	case ModeWhitelist:
		return ModeWhitelist, nil
	case ModeOpen:
		return ModeOpen, nil
	default:
		return "", fmt.Errorf("无效的名单模式: %q（仅支持 blacklist / whitelist / open）", m)
	}
}

// Store 是线程安全的规则集合，支持持久化到 JSON 文件与版本号自增。
// 黑名单与白名单是两份相互独立的规则表：切换模式只改变"当前生效哪一份"，
// 不会把黑名单内容当成白名单（或反之）。服务端用 Update / UpdateLists 管理规则；
// 客户端用 Replace 热更新当前生效的规则表。
type Store struct {
	mu        sync.RWMutex
	blacklist []Rule
	whitelist []Rule
	mode      string // ModeBlacklist / ModeWhitelist：当前生效的名单
	// disabledBL / disabledWL 记录被取消勾选（停用）的规则 Pattern。
	// 名单里的规则**默认启用**：只有出现在这两个集合里的才不生效，
	// 因此旧版 rules.json（没有 disabled 字段）加载后全部规则照常生效。
	// 停用的规则仍保留在名单中，重新勾选即恢复，不必删除再重录。
	disabledBL map[string]bool
	disabledWL map[string]bool
	version    int64
	file       string // rules.json 路径；为空表示纯内存（客户端侧）
}

// NewStore 创建存储并从 file 加载已有规则；file 为空则纯内存运行。
func NewStore(file string) (*Store, error) {
	s := &Store{file: file, mode: ModeBlacklist, disabledBL: map[string]bool{}, disabledWL: map[string]bool{}}
	if file == "" {
		return s, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		if os.IsNotExist(err) {
			return s, nil // 首次运行，空规则起步
		}
		return nil, err
	}
	var raw struct {
		Version   int64  `json:"version"`
		Mode      string `json:"mode"`
		Blacklist string `json:"blacklist"`
		Whitelist string `json:"whitelist"`
		// DisabledBlacklist / DisabledWhitelist 是被取消勾选（停用）的规则，名单内其余规则默认启用。
		DisabledBlacklist []string `json:"disabled_blacklist"`
		DisabledWhitelist []string `json:"disabled_whitelist"`
		// Rules 是旧版单名单格式（黑/白名单共用一份），仅用于迁移。
		Rules string `json:"rules"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", file, err)
	}
	s.version = raw.Version
	if m, err := NormalizeMode(raw.Mode); err == nil {
		s.mode = m
	}
	for _, p := range raw.DisabledBlacklist {
		s.disabledBL[strings.TrimSpace(p)] = true
	}
	for _, p := range raw.DisabledWhitelist {
		s.disabledWL[strings.TrimSpace(p)] = true
	}
	if raw.Blacklist == "" && raw.Whitelist == "" && raw.Rules != "" {
		// 旧版数据迁移：原单一名单归入当时生效模式对应的那份名单，另一份留空。
		if s.mode == ModeWhitelist {
			s.whitelist = parseRules(raw.Rules)
		} else {
			s.blacklist = parseRules(raw.Rules)
		}
		return s, nil
	}
	s.blacklist = parseRules(raw.Blacklist)
	s.whitelist = parseRules(raw.Whitelist)
	return s, nil
}

// parseRules 把换行分隔的规则文本解析为 Rule 列表（去重、去空行）。
func parseRules(text string) []Rule {
	seen := make(map[string]bool)
	var out []Rule
	for _, line := range splitLines(text) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		r := NewRule(line)
		if seen[r.Pattern] {
			continue
		}
		seen[r.Pattern] = true
		out = append(out, r)
	}
	return out
}

func splitLines(text string) []string {
	var out []string
	start := 0
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' {
			out = append(out, strings.TrimSuffix(text[start:i], "\r"))
			start = i + 1
		}
	}
	if start < len(text) {
		out = append(out, text[start:])
	}
	return out
}

// rulesText 把规则列表拼成换行分隔的全文。
func rulesText(rules []Rule) string {
	lines := make([]string, len(rules))
	for i, r := range rules {
		lines[i] = r.Pattern
	}
	return strings.Join(lines, "\n")
}

// RulesText 返回当前生效名单中**已启用**规则的全文（换行分隔）。
// 这是下发给客户端的名单：未勾选（停用）的规则不会发给学生端，因此不会被拦截。
func (s *Store) RulesText() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	active := s.activeLocked()
	disabled := s.disabledLocked()
	lines := make([]string, 0, len(active))
	for _, r := range active {
		if disabled[r.Pattern] {
			continue
		}
		lines = append(lines, r.Pattern)
	}
	return strings.Join(lines, "\n")
}

// BlacklistText 返回黑名单全文（换行分隔）。
func (s *Store) BlacklistText() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return rulesText(s.blacklist)
}

// WhitelistText 返回白名单全文（换行分隔）。
func (s *Store) WhitelistText() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return rulesText(s.whitelist)
}

// Mode 返回当前名单模式（blacklist / whitelist）。
func (s *Store) Mode() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.mode == "" {
		return ModeBlacklist
	}
	return s.mode
}

// Version 返回当前规则版本号。
func (s *Store) Version() int64 {
	return atomic.LoadInt64(&s.version)
}

// SetDisabledLists 一次性设置两份名单的"停用（未勾选）规则"集合；传 nil 表示该名单保持原状。
// 自动忽略不在名单中的规则。调用方随后需要自增版本号（Update / UpdateLists 已做）。
func (s *Store) SetDisabledLists(blacklist, whitelist []string) error {
	s.mu.Lock()
	if blacklist != nil {
		s.disabledBL = make(map[string]bool)
		for _, p := range blacklist {
			if p = strings.TrimSpace(p); p != "" && s.hasPatternLocked(s.blacklist, p) {
				s.disabledBL[p] = true
			}
		}
	}
	if whitelist != nil {
		s.disabledWL = make(map[string]bool)
		for _, p := range whitelist {
			if p = strings.TrimSpace(p); p != "" && s.hasPatternLocked(s.whitelist, p) {
				s.disabledWL[p] = true
			}
		}
	}
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

func (s *Store) hasPatternLocked(rules []Rule, pattern string) bool {
	for _, r := range rules {
		if r.Pattern == pattern {
			return true
		}
	}
	return false
}

// DisabledRules 返回指定名单里当前被停用（未勾选）的规则 Pattern 列表（已排序）。
func (s *Store) DisabledRules(mode string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if mode == ModeWhitelist {
		return sortedKeys(s.disabledWL)
	}
	return sortedKeys(s.disabledBL)
}

// Snapshot 返回当前生效的规则列表副本（仅已启用）、名单模式与当前版本号，供下发/匹配使用。
func (s *Store) Snapshot() ([]Rule, string, int64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	active := s.activeLocked()
	disabled := s.disabledLocked()
	out := make([]Rule, 0, len(active))
	for _, r := range active {
		if disabled[r.Pattern] {
			continue // 未勾选启用的规则不下发
		}
		out = append(out, r)
	}
	return out, s.modeOrBlacklistLocked(), s.version
}

func (s *Store) modeOrBlacklistLocked() string {
	if s.mode == "" {
		return ModeBlacklist
	}
	return s.mode
}

// activeLocked 返回当前模式对应的规则表（调用方需持有锁）；开放模式没有对应名单，返回空。
func (s *Store) activeLocked() []Rule {
	switch s.modeOrBlacklistLocked() {
	case ModeWhitelist:
		return s.whitelist
	case ModeOpen:
		return nil
	default:
		return s.blacklist
	}
}

// disabledLocked 返回当前生效名单对应的"停用规则"集合（调用方需持有锁）。
func (s *Store) disabledLocked() map[string]bool {
	if s.modeOrBlacklistLocked() == ModeWhitelist {
		return s.disabledWL
	}
	return s.disabledBL
}

// MatchAny 判断 host+path 是否命中当前生效名单中任一**已启用**的规则（不考虑名单模式）。
func (s *Store) MatchAny(host, path string) bool {
	s.mu.RLock()
	rules := s.activeLocked()
	disabled := s.disabledLocked()
	s.mu.RUnlock()
	for i := range rules {
		if disabled[rules[i].Pattern] {
			continue
		}
		if rules[i].Match(host, path) {
			return true
		}
	}
	return false
}

// Blocked 按当前名单模式判断 host+path 是否应被拦截：
// 黑名单模式 = 命中黑名单任一**已启用**规则；白名单模式 = 未命中白名单任一**已启用**规则；开放模式 = 永不拦截。
func (s *Store) Blocked(host, path string) bool {
	s.mu.RLock()
	rules := s.activeLocked()
	mode := s.modeOrBlacklistLocked()
	disabled := s.disabledLocked()
	s.mu.RUnlock()
	if mode == ModeOpen {
		return false
	}
	hit := false
	for i := range rules {
		if disabled[rules[i].Pattern] {
			continue // 未勾选启用的规则不参与匹配
		}
		if rules[i].Match(host, path) {
			hit = true
			break
		}
	}
	if mode == ModeWhitelist {
		return !hit
	}
	return hit
}

// pruneDisabled 清理已不在名单中的停用项（规则被删除后，其勾选状态没有意义）。
func pruneDisabled(rules []Rule, disabled map[string]bool) {
	if len(disabled) == 0 {
		return
	}
	live := make(map[string]bool, len(rules))
	for _, r := range rules {
		live[r.Pattern] = true
	}
	for k := range disabled {
		if !live[k] {
			delete(disabled, k)
		}
	}
}

// Update 用规则文本替换 mode 对应名单（mode 为空串表示当前模式）并持久化，版本号自增。
// 另一份名单保持不变；mode 非空时同时切换当前生效模式。
// 名单内新增的规则默认启用；已被删除的规则其停用记录一并清理。
func (s *Store) Update(text, mode string) error {
	newRules := parseRules(text)
	resolved := s.Mode()
	if strings.TrimSpace(mode) != "" {
		m, err := NormalizeMode(mode)
		if err != nil {
			return err
		}
		resolved = m
	}
	s.mu.Lock()
	if resolved == ModeWhitelist {
		s.whitelist = newRules
		pruneDisabled(s.whitelist, s.disabledWL)
	} else {
		s.blacklist = newRules
		pruneDisabled(s.blacklist, s.disabledBL)
	}
	s.mode = resolved
	s.version++
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

// UpdateLists 同时替换黑名单与白名单两份名单，并切换当前生效模式（mode 为空保持当前模式）。
// 版本号自增并持久化。名单内规则默认启用，已被删除规则的停用记录一并清理。
func (s *Store) UpdateLists(blacklistText, whitelistText, mode string) error {
	resolved := s.Mode()
	if strings.TrimSpace(mode) != "" {
		m, err := NormalizeMode(mode)
		if err != nil {
			return err
		}
		resolved = m
	}
	bl := parseRules(blacklistText)
	wl := parseRules(whitelistText)
	s.mu.Lock()
	s.blacklist = bl
	s.whitelist = wl
	pruneDisabled(s.blacklist, s.disabledBL)
	pruneDisabled(s.whitelist, s.disabledWL)
	s.mode = resolved
	s.version++
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

// BumpVersion 递增版本号（规则内容不变）。
// 用于学生机单独管控模式、服务端地址下发等"载荷携带的元数据"变更，
// 让长轮询客户端被唤醒后版本比对不一致，强制收到含 mode/server_url 的完整响应。
func (s *Store) BumpVersion() {
	s.mu.Lock()
	s.version++
	s.mu.Unlock()
}

// sortedKeys 把停用集合输出为排好序的切片（持久化用，顺序稳定便于比对）。
func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// saveLocked 写入 rules.json（临时文件 + rename 原子替换）。调用方需持有写锁。
func (s *Store) saveLocked() error {
	if s.file == "" {
		return nil
	}
	raw := struct {
		Version   int64  `json:"version"`
		Mode      string `json:"mode"`
		Blacklist string `json:"blacklist"`
		Whitelist string `json:"whitelist"`
		// 停用（未勾选）的规则；名单内其余规则默认启用。
		DisabledBlacklist []string `json:"disabled_blacklist,omitempty"`
		DisabledWhitelist []string `json:"disabled_whitelist,omitempty"`
	}{
		Version:           s.version,
		Mode:              s.modeOrBlacklistLocked(),
		Blacklist:         rulesText(s.blacklist),
		Whitelist:         rulesText(s.whitelist),
		DisabledBlacklist: sortedKeys(s.disabledBL),
		DisabledWhitelist: sortedKeys(s.disabledWL),
	}
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.file + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, s.file)
}

// Replace 客户端侧热更新当前生效的规则表与名单模式（不落盘），版本号由服务端下发。
// mode 为空或未知时保持当前模式。
func (s *Store) Replace(rules []Rule, mode string, version int64) {
	s.mu.Lock()
	m := s.modeOrBlacklistLocked()
	if mm, err := NormalizeMode(mode); err == nil && strings.TrimSpace(mode) != "" {
		m = mm
	}
	s.mode = m
	// 客户端只保存当前生效的名单（服务端已按模式下发对应名单）；开放模式不使用名单。
	switch m {
	case ModeWhitelist:
		s.whitelist = rules
		s.blacklist = nil
	case ModeOpen:
		s.blacklist = nil
		s.whitelist = nil
	default:
		s.blacklist = rules
		s.whitelist = nil
	}
	s.version = version
	s.mu.Unlock()
}
