package rules

import "testing"

func TestRuleMatch(t *testing.T) {
	cases := []struct {
		pattern string
		host    string
		path    string
		want    bool
	}{
		// 精确域名
		{"a.com", "a.com", "/", true},
		{"a.com", "b.com", "/", false},
		{"a.com", "x.a.com", "/", false}, // 精确规则不匹配子域名

		// 通配子域名：*.a.com 匹配 a.com 本身及任意层级子域名
		{"*.a.com", "a.com", "/", true},
		{"*.a.com", "x.a.com", "/", true},
		{"*.a.com", "y.z.a.com", "/", true},
		{"*.a.com", "not_a.com", "/", false}, // 后缀假阳性防串（xa.com 不匹配）
		{"*.a.com", "b.a.com.evil.com", "/", false},

		// 路径前缀
		{"a.com/game", "a.com", "/game", true},
		{"a.com/game", "a.com", "/game/level1", true},
		{"a.com/game", "a.com", "/", false},
		{"a.com/game", "b.com", "/game", false},
		{"*.a.com/video", "x.a.com", "/video/1", true},
		{"*.a.com/video", "x.a.com", "/videox", false},

		// 大小写归一化
		{"A.COM", "a.Com", "/", true},

		// 非法规则不匹配任何内容
		{"", "a.com", "/", false},
		{"*", "a.com", "/", false},
	}

	for _, c := range cases {
		r := NewRule(c.pattern)
		if got := r.Match(c.host, c.path); got != c.want {
			t.Errorf("pattern=%q host=%q path=%q: got %v, want %v",
				c.pattern, c.host, c.path, got, c.want)
		}
	}
}

func TestNormalizeHost(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"a.com:8080", "a.com"},
		{"A.COM", "a.com"},
		{"  a.com  ", "a.com"},
		{"*.A.com:443", "*.a.com"},
	}
	for _, c := range cases {
		if got := normalizePattern(c.in); got != c.want {
			t.Errorf("normalizePattern(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
