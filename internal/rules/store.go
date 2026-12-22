package rules

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

// 网址名单模式：黑名单模式拦截名单内网址；白名单模式仅放行名单内网址（其余全部拦截）。
const (
	ModeBlacklist = "blacklist"
	ModeWhitelist = "whitelist"
)

// NormalizeMode 归一化名单模式：空串视为黑名单；未知值返回错误。
func NormalizeMode(m string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "", ModeBlacklist:
		return ModeBlacklist, nil
	case ModeWhitelist:
		return ModeWhitelist, nil
	default:
		return "", fmt.Errorf("无效的名单模式: %q（仅支持 blacklist / whitelist）", m)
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
	version   int64
	file      string // rules.json 路径；为空表示纯内存（客户端侧）
}

// NewStore 创建存储并从 file 加载已有规则；file 为空则纯内存运行。
func NewStore(file string) (*Store, error) {
	s := &Store{file: file, mode: ModeBlacklist}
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

// RulesText 返回当前生效名单的规则全文（换行分隔）。
func (s *Store) RulesText() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return rulesText(s.activeLocked())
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

// Snapshot 返回当前生效的规则列表副本、名单模式与当前版本号，供下发/匹配使用。
func (s *Store) Snapshot() ([]Rule, string, int64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	active := s.activeLocked()
	out := make([]Rule, len(active))
	copy(out, active)
	return out, s.modeOrBlacklistLocked(), s.version
}

func (s *Store) modeOrBlacklistLocked() string {
	if s.mode == "" {
		return ModeBlacklist
	}
	return s.mode
}

// activeLocked 返回当前模式对应的规则表（调用方需持有锁）。
func (s *Store) activeLocked() []Rule {
	if s.modeOrBlacklistLocked() == ModeWhitelist {
		return s.whitelist
	}
	return s.blacklist
}

// MatchAny 判断 host+path 是否命中当前生效名单中的任一规则（不考虑名单模式）。
func (s *Store) MatchAny(host, path string) bool {
	s.mu.RLock()
	rules := s.activeLocked()
	s.mu.RUnlock()
	for i := range rules {
		if rules[i].Match(host, path) {
			return true
		}
	}
	return false
}

// Blocked 按当前名单模式判断 host+path 是否应被拦截：
// 黑名单模式 = 命中黑名单任一规则；白名单模式 = 未命中白名单任一规则。
func (s *Store) Blocked(host, path string) bool {
	s.mu.RLock()
	rules := s.activeLocked()
	mode := s.modeOrBlacklistLocked()
	s.mu.RUnlock()
	hit := false
	for i := range rules {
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

// Update 用规则文本替换 mode 对应名单（mode 为空串表示当前模式）并持久化，版本号自增。
// 另一份名单保持不变；mode 非空时同时切换当前生效模式。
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
	} else {
		s.blacklist = newRules
	}
	s.mode = resolved
	s.version++
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

// UpdateLists 同时替换黑名单与白名单两份名单，并切换当前生效模式（mode 为空保持当前模式）。
// 版本号自增并持久化。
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
	}{
		Version:   s.version,
		Mode:      s.modeOrBlacklistLocked(),
		Blacklist: rulesText(s.blacklist),
		Whitelist: rulesText(s.whitelist),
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
	// 客户端只保存当前生效的名单（服务端已按模式下发对应名单）。
	if m == ModeWhitelist {
		s.whitelist = rules
		s.blacklist = nil
	} else {
		s.blacklist = rules
		s.whitelist = nil
	}
	s.version = version
	s.mu.Unlock()
}
