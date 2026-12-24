// Package version 保存服务端与客户端的构建版本号（由 build.ps1 通过 -ldflags 注入）。
package version

import (
	"bytes"
	"strconv"
	"strings"
)

// Version 是构建版本号，格式如 2026.12.21.1621；未注入时为 dev。
var Version = "dev"

// ClientStamp 是写入客户端安装包内的版本标记："urlblock-client-version=<版本号>"，
// 仅客户端构建时由 build.ps1 通过 -ldflags -X 注入。
// 服务端读取客户端安装包（urlblock-client.exe）时会解析这个标记，得到安装包的真实版本——
// 而不只是服务端的构建版本。这样即使只替换了服务端 exe（忘了同步替换旁边的客户端安装包），
// 服务端也能识别出"安装包版本旧了"，避免客户端反复下载同一个旧包却永远升不到最新版本。
var ClientStamp = "urlblock-client-version=dev"

const clientStampMarker = "urlblock-client-version="

// ParseClientStamp 从客户端安装包内容中解析版本标记；没有标记（旧版客户端）或为 dev 时返回空串。
// 注意：二进制里可能同时存在默认值 "urlblock-client-version=dev"（变量初始化字面量，后面常紧跟
// 其它字符串如 "uninitialized…"）与 -X 注入的真实版本串，因此要扫描全部出现位置，
// 只认"数字/点/横线/下划线组成且含数字"的版本段，取第一个合法的版本号。
func ParseClientStamp(data []byte) string {
	marker := []byte(clientStampMarker)
	rest := data
	for {
		i := bytes.Index(rest, marker)
		if i < 0 {
			return ""
		}
		rest = rest[i+len(marker):]
		end := 0
		for end < len(rest) && end < 40 {
			c := rest[end]
			ok := c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_'
			if !ok {
				break
			}
			end++
		}
		v := strings.Trim(string(rest[:end]), ".-_")
		if v != "" && strings.ContainsAny(v, "0123456789") {
			return v
		}
	}
}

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
