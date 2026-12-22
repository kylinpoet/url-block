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

func TestKeywordRule(t *testing.T) {
	cases := []struct {
		pattern string
		host    string
		path    string
		want    bool
	}{
		{"kw:bilibili", "www.bilibili.com", "/", true},
		{"kw:bilibili", "bilibili.com", "/video/BV1", true},
		{"kw:bilibili", "example.com", "/bilibili", true}, // 路径关键字同样命中
		{"KW:Game", "a.com", "/Game/level1", true},        // 大小写不敏感
		{"kw:game", "a.com", "/news", false},
		{"kw:123", "a.com", "/123", true}, // 关键字的数字部分不能被当成端口去掉
		{"kw:", "a.com", "/", false},
		{"kw: a", "a.com", "/a", true}, // 首尾空白归一化
	}
	for _, c := range cases {
		r := NewRule(c.pattern)
		if got := r.Match(c.host, c.path); got != c.want {
			t.Errorf("pattern=%q host=%q path=%q: got %v, want %v", c.pattern, c.host, c.path, got, c.want)
		}
	}
}

func TestStoreMode(t *testing.T) {
	s, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	if s.Mode() != ModeBlacklist {
		t.Fatalf("默认应为黑名单模式，实际 %q", s.Mode())
	}
	if err := s.Update("a.com\nkw:game", ModeWhitelist); err != nil {
		t.Fatal(err)
	}
	if !s.Blocked("b.com", "/") {
		t.Error("白名单模式下未在名单内的 b.com 应被拦截")
	}
	if s.Blocked("a.com", "/") {
		t.Error("白名单模式下名单内 a.com 应放行")
	}
	if s.Blocked("x.com", "/game/1") {
		t.Error("白名单模式下命中关键字 kw:game 的网址应放行")
	}
	// mode 为空保持当前模式
	if err := s.Update("a.com", ""); err != nil {
		t.Fatal(err)
	}
	if s.Mode() != ModeWhitelist {
		t.Error("mode 为空应保持当前模式")
	}
	if err := s.Update("a.com", ModeBlacklist); err != nil {
		t.Fatal(err)
	}
	if !s.Blocked("a.com", "/") || s.Blocked("b.com", "/") {
		t.Error("黑名单模式行为不正确")
	}
	if _, err := NormalizeMode("xxx"); err == nil {
		t.Error("未知模式应报错")
	}
}
