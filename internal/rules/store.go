package rules

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

// Store 是线程安全的规则集合，支持持久化到 JSON 文件与版本号自增。
// 服务端用 Update 管理规则；客户端用 Replace 热更新下拉的规则表。
type Store struct {
	mu      sync.RWMutex
	rules   []Rule
	version int64
	file    string // rules.json 路径；为空表示纯内存（客户端侧）
}

// NewStore 创建存储并从 file 加载已有规则；file 为空则纯内存运行。
func NewStore(file string) (*Store, error) {
	s := &Store{file: file}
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
		Version int64  `json:"version"`
		Rules   string `json:"rules"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("解析 %s 失败: %w", file, err)
	}
	s.version = raw.Version
	s.rules = parseRules(raw.Rules)
	return s, nil
}

// parseRules 把换行分隔的规则文本解析为 Rule 列表（去重、去空行）。
func parseRules(text string) []Rule {
	seen := make(map[string]bool)
	var out []Rule
	for _, line := range splitLines(text) {
		if line == "" || seen[line] {
			continue
		}
		seen[line] = true
		out = append(out, NewRule(line))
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

// RulesText 返回换行分隔的规则全文（管理页展示用）。
func (s *Store) RulesText() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	lines := make([]string, len(s.rules))
	for i, r := range s.rules {
		lines[i] = r.Pattern
	}
	return strings.Join(lines, "\n")
}

// Version 返回当前规则版本号。
func (s *Store) Version() int64 {
	return atomic.LoadInt64(&s.version)
}

// Snapshot 返回规则列表副本与当前版本号，供下发/匹配使用。
func (s *Store) Snapshot() ([]Rule, int64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Rule, len(s.rules))
	copy(out, s.rules)
	return out, s.version
}

// MatchAny 判断 host+path 是否命中任一规则。
func (s *Store) MatchAny(host, path string) bool {
	s.mu.RLock()
	rules := s.rules
	s.mu.RUnlock()
	for i := range rules {
		if rules[i].Match(host, path) {
			return true
		}
	}
	return false
}

// Update 用规则文本整体替换规则集并持久化，版本号自增。
func (s *Store) Update(text string) error {
	newRules := parseRules(text)
	s.mu.Lock()
	s.rules = newRules
	s.version++
	if s.file == "" {
		s.mu.Unlock()
		return nil
	}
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
	raw := struct {
		Version int64  `json:"version"`
		Rules   string `json:"rules"`
	}{Version: s.version, Rules: s.RulesTextUnsafe()}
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

// RulesTextUnsafe 无锁版，仅内部 saveLocked 调用。
func (s *Store) RulesTextUnsafe() string {
	lines := make([]string, len(s.rules))
	for i, r := range s.rules {
		lines[i] = r.Pattern
	}
	return strings.Join(lines, "\n")
}

// Replace 客户端侧热更新规则表（不落盘），版本号由服务端下发。
func (s *Store) Replace(rules []Rule, version int64) {
	s.mu.Lock()
	s.rules = rules
	s.version = version
	s.mu.Unlock()
}
