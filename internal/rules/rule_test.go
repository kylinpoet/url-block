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

func TestStoreOpenMode(t *testing.T) {
	s, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	// 黑名单里有一条规则，但切到开放模式后应全部放行
	if err := s.Update("a.com\ngame.com", ModeBlacklist); err != nil {
		t.Fatal(err)
	}
	if !s.Blocked("a.com", "/") {
		t.Fatal("前置条件：黑名单模式应拦截 a.com")
	}
	// Update 会用 text 替换 mode 对应名单，因此切模式时把原名单一起传入
	if err := s.Update("a.com\ngame.com", ModeOpen); err != nil {
		t.Fatal(err)
	}
	if s.Mode() != ModeOpen {
		t.Fatalf("模式应为 open，实际 %q", s.Mode())
	}
	if s.Blocked("a.com", "/") || s.Blocked("game.com", "/x") || s.Blocked("other.com", "/") {
		t.Error("开放模式下任何网址都不应被拦截")
	}
	if got := s.RulesText(); got != "" {
		t.Errorf("开放模式 RulesText 应为空，实际 %q", got)
	}
	// 开放模式下黑/白名单草稿仍保留，切回后恢复生效
	if got := s.BlacklistText(); got != "a.com\ngame.com" {
		t.Errorf("开放模式不应清空黑名单草稿，实际 %q", got)
	}
	if err := s.Update("a.com\ngame.com", ModeBlacklist); err != nil {
		t.Fatal(err)
	}
	if !s.Blocked("a.com", "/") {
		t.Error("切回黑名单模式后 a.com 应重新被拦截")
	}
	// 持久化往返
	dir := t.TempDir()
	file := dir + "/rules.json"
	s2, err := NewStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := s2.UpdateLists("a.com", "b.com", ModeOpen); err != nil {
		t.Fatal(err)
	}
	s3, err := NewStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if s3.Mode() != ModeOpen || s3.Blocked("zzz.com", "/") {
		t.Errorf("开放模式应持久化：mode=%q blocked=%v", s3.Mode(), s3.Blocked("zzz.com", "/"))
	}
	if s3.BlacklistText() != "a.com" || s3.WhitelistText() != "b.com" {
		t.Error("开放模式下两份名单应原样持久化")
	}
	// 客户端 Replace：开放模式清空两份名单
	s4, err := NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	s4.Replace([]Rule{NewRule("a.com")}, ModeOpen, 3)
	if s4.Blocked("a.com", "/") || len(s4.activeLocked()) != 0 {
		t.Error("客户端开放模式 Replace 后不应保留任何生效规则")
	}
	if _, err := NormalizeMode("open"); err != nil {
		t.Error("NormalizeMode 应接受 open")
	}
}
