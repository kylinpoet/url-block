// Package version 保存服务端与客户端的构建版本号（由 build.ps1 通过 -ldflags 注入）。
package version

import (
	"strconv"
	"strings"
)

// Version 是构建版本号，格式如 2026.12.21.1621；未注入时为 dev。
var Version = "dev"

// Compare 比较两个版本号：a<b 返回 -1，相等返回 0，a>b 返回 1。
// 版本号按点/横线/下划线拆成数字段逐段比较；"dev" 视为最小版本。
func Compare(a, b string) int {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == b {
		return 0
	}
	if a == "" || a == "dev" {
		return -1
	}
	if b == "" || b == "dev" {
		return 1
	}
	as, bs := splitNums(a), splitNums(b)
	n := len(as)
	if len(bs) > n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(as) {
			x = as[i]
		}
		if i < len(bs) {
			y = bs[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(a, b)
}

// splitNums 把版本串拆成数字段（非数字字符作为分隔符）。
func splitNums(s string) []int {
	var out []int
	cur := -1
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			if cur < 0 {
				cur = 0
			}
			cur = cur*10 + int(c-'0')
		} else if cur >= 0 {
			out = append(out, cur)
			cur = -1
		}
	}
	if cur >= 0 {
		out = append(out, cur)
	}
	if len(out) == 0 {
		if n, err := strconv.Atoi(s); err == nil {
			out = append(out, n)
		}
	}
	return out
}
