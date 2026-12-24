package main

import "testing"

// TestProcMatcherBlacklist 验证黑名单模式：命中进程名 / kw: 关键字才结束。
func TestProcMatcherBlacklist(t *testing.T) {
	b := newProcBlacklist()
	b.Set([]string{"chrome.exe", "kw:game", "KW:  "}, "blacklist", []string{"svchost.exe"})
	mp := b.Rules().matcher()
	cases := []struct {
		name string
		kill bool
	}{
		{"chrome.exe", true},
		{"mygame.exe", true},
		{"supergamecenter.exe", true},
		{"firefox.exe", false},
		{"svchost.exe", false},
	}
	for _, c := range cases {
		if got, _ := mp.decide(c.name); got != c.kill {
			t.Errorf("黑名单 decide(%q) = %v, want %v", c.name, got, c.kill)
		}
	}
}

// TestProcMatcherWhitelist 验证白名单模式：名单外进程结束，名单内与系统进程列表默认放行。
func TestProcMatcherWhitelist(t *testing.T) {
	b := newProcBlacklist()
	b.Set([]string{"chrome.exe", "kw:teach"}, "whitelist", []string{"svchost.exe", "StudentMain.exe"})
	r := b.Rules()
	if !r.whitelist {
		t.Fatal("应为白名单模式")
	}
	mp := r.matcher()
	cases := []struct {
		name string
		kill bool
	}{
		{"chrome.exe", false},      // 白名单精确命中
		{"teachsoft.exe", false},   // 白名单关键字命中
		{"firefox.exe", true},      // 不在白名单 → 结束
		{"svchost.exe", false},     // 系统进程列表默认放行
		{"studentmain.exe", false}, // 系统进程列表默认放行（来自服务器下发）
	}
	for _, c := range cases {
		if got, _ := mp.decide(c.name); got != c.kill {
			t.Errorf("白名单 decide(%q) = %v, want %v", c.name, got, c.kill)
		}
	}
	// 白名单为空：除系统进程外全部结束
	b.Set(nil, "whitelist", nil)
	mp = b.Rules().matcher()
	if kill, _ := mp.decide("anything.exe"); !kill {
		t.Error("白名单为空时非系统进程应被结束")
	}
	// 未知模式按黑名单处理
	b.Set([]string{"bad.exe"}, "bogus", nil)
	if b.Rules().whitelist {
		t.Error("未知模式应回落黑名单")
	}
}

// TestProcMatcherOpen 验证开放模式：任何进程都不结束（名单与系统列表仅作展示）。
func TestProcMatcherOpen(t *testing.T) {
	b := newProcBlacklist()
	b.Set([]string{"chrome.exe", "kw:game"}, "open", []string{"svchost.exe"})
	r := b.Rules()
	if !r.open || r.whitelist {
		t.Fatalf("应为开放模式，实际 open=%v whitelist=%v", r.open, r.whitelist)
	}
	mp := r.matcher()
	for _, name := range []string{"chrome.exe", "mygame.exe", "firefox.exe", "svchost.exe"} {
		if got, reason := mp.decide(name); got {
			t.Errorf("开放模式 decide(%q) 不应结束，实际 %v（%s）", name, got, reason)
		}
	}
}
