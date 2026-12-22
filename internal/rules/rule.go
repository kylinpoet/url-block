// Package rules 实现网址名单规则的定义、通配符/关键字匹配、白名单模式与持久化存储。
package rules

import (
	"strings"
)

// Rule 是一条网址名单规则，Pattern 支持四种形式：
//   - "a.com"        精确匹配域名
//   - "*.a.com"      匹配 a.com 及其任意层级子域名
//   - "a.com/game"   匹配域名 + 路径前缀（对 HTTPS 仅域名部分生效）
//   - "kw:关键字"    关键字匹配：host+path 包含该关键字即命中（如 kw:bilibili）
//
// host 与 path 是归一化后的匹配条件；keyword 非空表示关键字规则。
type Rule struct {
	Pattern    string `json:"pattern"`
	wildcard   bool   // 是否为 *. 开头的通配规则
	host       string // 归一化后的小写 host
	pathPrefix string // 归一化后的小写路径前缀（可为空）
	keyword    string // 关键字（小写，关键字规则时非空）
	isKeyword  bool   // 是否为 kw: 关键字规则
}

// NewRule 根据规则文本构造 Rule，内部做归一化（去空白、小写）。
func NewRule(pattern string) Rule {
	trimmed := strings.TrimSpace(pattern)
	// 关键字规则：kw:关键字（大小写不敏感的前缀），必须在端口归一化之前识别，
	// 否则 "kw:123" 会被误当成 "host:port" 去掉 :123。
	if len(trimmed) >= 3 && strings.EqualFold(trimmed[:3], "kw:") {
		kw := cleanKeyword(trimmed[3:])
		if kw == "" {
			return Rule{Pattern: trimmed} // 空关键字：不匹配任何内容
		}
		return Rule{
			Pattern:   "kw:" + kw,
			keyword:   kw,
			isKeyword: true,
		}
	}

	p := normalizePattern(pattern)
	r := Rule{Pattern: p}

	// 拆分 host 与 path
	hostPart := p
	if i := strings.Index(p, "/"); i >= 0 {
		hostPart = p[:i]
		r.pathPrefix = p[i:] // 保留开头的 "/"，作为路径前缀
	}

	if strings.HasPrefix(hostPart, "*.") {
		r.wildcard = true
		r.host = strings.TrimPrefix(hostPart, "*.")
	} else {
		r.host = hostPart
	}
	return r
}

// cleanKeyword 归一化关键字（小写、去首尾空白、压缩连续空白）。
func cleanKeyword(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.Join(strings.Fields(s), " ")
}

// IsKeyword 返回该规则是否为关键字规则。
func (r Rule) IsKeyword() bool { return r.isKeyword }

// Keyword 返回关键字内容（非关键字规则返回空串）。
func (r Rule) Keyword() string { return r.keyword }

// Match 判断给定 host（不带端口、已小写）与 path 是否命中本规则。
func (r Rule) Match(host, path string) bool {
	if r.isKeyword {
		if r.keyword == "" {
			return false
		}
		// 关键字对「域名 + 路径」整串做包含匹配，不区分大小写。
		target := strings.ToLower(host) + strings.ToLower(path)
		return strings.Contains(target, r.keyword)
	}
	if r.host == "" {
		return false // 空规则不匹配
	}
	host = strings.ToLower(host)

	hostOK := false
	if r.wildcard {
		// *.a.com：host 等于 a.com，或以 ".a.com" 结尾（任意层级子域名）
		hostOK = host == r.host || strings.HasSuffix(host, "."+r.host)
	} else {
		hostOK = host == r.host
	}
	if !hostOK {
		return false
	}
	if r.pathPrefix == "" {
		return true
	}
	// 路径前缀匹配：/game 命中 /game、/game/xxx，但不命中 /gamex
	path = strings.ToLower(path)
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, r.pathPrefix) {
		return false
	}
	// 保证前缀在路径边界上结束：/game 不应命中 /gamex
	if len(path) > len(r.pathPrefix) &&
		r.pathPrefix != "/" &&
		path[len(r.pathPrefix)] != '/' && path[len(r.pathPrefix)] != '?' {
		return false
	}
	return true
}

// normalizePattern 去除首尾空白、端口并转小写；通配符保留。
// 统一在匹配时忽略端口（学生访问 a.com:8080 与 a.com 视为同一站点）。
func normalizePattern(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	if i := strings.LastIndex(s, ":"); i > 0 && isPortDigits(s[i+1:]) {
		s = s[:i]
	}
	return s
}

func isPortDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
