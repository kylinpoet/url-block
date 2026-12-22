package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProcessSummaryExcludesSystemByDefault(t *testing.T) {
	r := NewProcessRegistry()
	r.Report("a01", []ProcItem{
		{Name: "svchost.exe", Count: 3},
		{Name: "chrome.exe", Count: 2},
		{Name: "System", Count: 1},
		{Name: "myapp.exe", Count: 1},
	})
	r.Report("a02", []ProcItem{
		{Name: "chrome.exe", Count: 1},
		{Name: "myapp.exe", Count: 2},
	})

	items, hidden := r.Summary("", false)
	if hidden != 2 {
		t.Fatalf("hidden = %d, want 2 (svchost.exe + system)", hidden)
	}
	got := map[string]ProcSummaryItem{}
	for _, it := range items {
		if it.System {
			t.Fatalf("item %s should not be marked system when filtered", it.Name)
		}
		got[it.Name] = it
	}
	if len(got) != 2 || got["chrome.exe"].Students != 2 || got["chrome.exe"].Instances != 3 {
		t.Fatalf("unexpected default summary: %+v", items)
	}
	if got["myapp.exe"].Instances != 3 {
		t.Fatalf("myapp instances = %d, want 3", got["myapp.exe"].Instances)
	}

	all, hidden2 := r.Summary("", true)
	if hidden2 != 0 {
		t.Fatalf("hidden with includeSystem = %d, want 0", hidden2)
	}
	if len(all) != 4 {
		t.Fatalf("includeSystem items = %d, want 4", len(all))
	}
	sys := map[string]bool{}
	for _, it := range all {
		sys[it.Name] = it.System
	}
	if !sys["svchost.exe"] || !sys["system"] || sys["chrome.exe"] || sys["myapp.exe"] {
		t.Fatalf("system flags wrong: %+v", sys)
	}

	// q 过滤同样生效，hidden 只统计匹配 q 的系统进程
	qItems, qHidden := r.Summary("svchost", false)
	if len(qItems) != 0 || qHidden != 1 {
		t.Fatalf("q=svchost => items=%v hidden=%d", qItems, qHidden)
	}
}

func TestUpdateSystemProcs(t *testing.T) {
	r := NewProcessRegistry()
	r.Report("a01", []ProcItem{{Name: "chrome.exe"}, {Name: "myapp.exe"}, {Name: "svchost.exe"}})

	// 添加：自动补 .exe、去重、转小写
	list, rejected := r.UpdateSystemProcs("add", []string{"MyApp", "myapp.exe", "System"})
	if len(rejected) != 0 {
		t.Fatalf("unexpected rejected: %v", rejected)
	}
	if !containsStr(list, "myapp.exe") || !containsStr(list, "system") || !containsStr(list, "svchost.exe") {
		t.Fatalf("list after add: %v", list)
	}
	items, hidden := r.Summary("", false)
	if len(items) != 1 || items[0].Name != "chrome.exe" || hidden != 2 {
		t.Fatalf("summary after add: items=%+v hidden=%d", items, hidden)
	}

	// 非法名称被拒绝
	_, rejected = r.UpdateSystemProcs("add", []string{"bad/name"})
	if len(rejected) != 1 {
		t.Fatalf("bad name should be rejected, got %v", rejected)
	}
	_, rejected = r.UpdateSystemProcs("add", []string{""})
	if len(rejected) != 1 {
		t.Fatalf("empty name should be rejected, got %v", rejected)
	}

	// 移出默认系统进程后重新出现在统计中
	list, _ = r.UpdateSystemProcs("remove", []string{"svchost.exe"})
	if containsStr(list, "svchost.exe") {
		t.Fatalf("svchost.exe should be removed: %v", list)
	}
	items, _ = r.Summary("", false)
	if len(items) != 2 {
		t.Fatalf("svchost.exe should reappear in summary, got %+v", items)
	}

	// reset 恢复默认
	list, _ = r.UpdateSystemProcs("reset", nil)
	if !containsStr(list, "svchost.exe") || containsStr(list, "myapp.exe") || len(list) != len(defaultSystemProcNames) {
		t.Fatalf("reset list wrong (%d items)", len(list))
	}

	// set 清空后统计全部进程
	list, _ = r.UpdateSystemProcs("set", nil)
	if len(list) != 0 {
		t.Fatalf("set empty => %v", list)
	}
	items, hidden = r.Summary("", false)
	if len(items) != 3 || hidden != 0 {
		t.Fatalf("after set empty: items=%d hidden=%d", len(items), hidden)
	}
}

func TestSystemProcsPersistence(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "processes.json")

	r := NewProcessRegistry()
	r.SetFile(file)
	// 旧版文件（无 system_processes 字段）→ 使用默认列表
	if err := os.WriteFile(file, []byte(`{"blacklist":["game.exe"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	r = NewProcessRegistry()
	r.SetFile(file)
	if got := r.SystemProcs(); len(got) != len(defaultSystemProcNames) {
		t.Fatalf("legacy file should load defaults, got %d", len(got))
	}
	if bl := r.Blacklist(); len(bl) != 1 || bl[0] != "game.exe" {
		t.Fatalf("blacklist not loaded: %v", bl)
	}

	// 修改后落盘，重新加载保持
	r.UpdateSystemProcs("add", []string{"myapp.exe"})
	r.UpdateBlacklist("add", []string{"badgame.exe"})
	r2 := NewProcessRegistry()
	r2.SetFile(file)
	if !containsStr(r2.SystemProcs(), "myapp.exe") {
		t.Fatalf("system procs not persisted: %v", r2.SystemProcs())
	}
	if !containsStr(r2.Blacklist(), "badgame.exe") {
		t.Fatalf("blacklist not persisted: %v", r2.Blacklist())
	}

	// 清空后落盘为空数组，重新加载不再回落默认
	r2.UpdateSystemProcs("set", nil)
	r3 := NewProcessRegistry()
	r3.SetFile(file)
	if len(r3.SystemProcs()) != 0 {
		t.Fatalf("empty system procs should persist, got %v", r3.SystemProcs())
	}
}

// TestDefaultSystemProcsIncludeTeacherList 验证老师要求的进程均在默认系统进程清单中。
func TestDefaultSystemProcsIncludeTeacherList(t *testing.T) {
	want := []string{
		"chsime.exe", "rtkauduservice64.exe", "ezmonitor.exe", "gatesrv.exe",
		"igfxcuiservice.exe", "igfxem.exe", "intelcphdcpsvc.exe", "intelcphecisvc.exe",
		"jhi_service.exe", "masterhelper.exe", "microsoft.photos.exe",
		"oneapp.igcc.winservice.exe", "onedrive.exe", "onedrive.sync.service.exe",
		"prochelper64.exe", "rstmwservice.exe", "secmon.exe", "sgrmbroker.exe",
		"sgtool.exe", "studentmain.exe", "wavessvc64.exe", "wavessyssvc64.exe",
		"wmiregistrationservice.exe", "[system process]",
	}
	defs := map[string]bool{}
	for _, n := range defaultSystemProcs() {
		defs[n] = true
	}
	r := NewProcessRegistry()
	// 全部默认存在，且可被 cleanSysProcName 保留（不会误加 .exe）
	for _, n := range want {
		if !defs[n] {
			t.Errorf("默认系统进程列表缺少 %s", n)
		}
		if c, ok := cleanSysProcName(n); !ok || c != n {
			t.Errorf("cleanSysProcName(%q) = %q,%v", n, c, ok)
		}
	}
	if got := r.SystemProcs(); len(got) != len(defaultSystemProcs()) {
		t.Errorf("SystemProcs 数量 %d != %d", len(got), len(defaultSystemProcs()))
	}
}

// TestLegacyProcessFileMergesNewDefaults 验证旧版 processes.json（旧内置清单、无版本号）
// 升级时会把新增的内置系统进程合并进来，且之后移出不会再被合并覆盖。
func TestLegacyProcessFileMergesNewDefaults(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "processes.json")
	// 旧版：只保存了昨天的部分默认清单 + 用户自定义项，没有 system_defaults_version
	legacy := `{"mode":"blacklist","blacklist":[],"system_processes":["svchost.exe","mycustom.exe"]}`
	if err := os.WriteFile(file, []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}
	r := NewProcessRegistry()
	r.SetFile(file)
	list := r.SystemProcs()
	for _, want := range []string{"svchost.exe", "mycustom.exe", "chsime.exe", "studentmain.exe", "[system process]"} {
		if !containsStr(list, want) {
			t.Fatalf("升级后系统进程清单缺少 %s: %v", want, list)
		}
	}
	// 升级后立即落盘新版本号；移出内置项后重新加载不应再被合并
	r.UpdateSystemProcs("remove", []string{"chsime.exe"})
	r2 := NewProcessRegistry()
	r2.SetFile(file)
	if containsStr(r2.SystemProcs(), "chsime.exe") {
		t.Fatalf("移出的 chsime.exe 不应在重启后被重新合并: %v", r2.SystemProcs())
	}
	if !containsStr(r2.SystemProcs(), "mycustom.exe") {
		t.Fatalf("自定义项丢失: %v", r2.SystemProcs())
	}
}

// TestProcessMode 验证进程名单模式默认黑名单、切换、持久化与旧文件回落。
func TestProcessMode(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "processes.json")
	r := NewProcessRegistry()
	r.SetFile(file)
	if r.Mode() != "blacklist" {
		t.Fatalf("默认模式应为 blacklist，实际 %q", r.Mode())
	}
	if m, err := r.SetMode("whitelist"); err != nil || m != "whitelist" {
		t.Fatalf("SetMode whitelist = %q, %v", m, err)
	}
	if _, err := r.SetMode("bogus"); err == nil {
		t.Error("非法模式应报错")
	}
	if r.Mode() != "whitelist" {
		t.Error("非法模式不应改变当前模式")
	}
	// 重新加载保持模式
	r2 := NewProcessRegistry()
	r2.SetFile(file)
	if r2.Mode() != "whitelist" {
		t.Fatalf("模式未持久化，重新加载为 %q", r2.Mode())
	}
	// 旧文件（无 mode 字段）回落黑名单
	if err := os.WriteFile(file, []byte(`{"blacklist":["a.exe"]}`), 0644); err != nil {
		t.Fatal(err)
	}
	r3 := NewProcessRegistry()
	r3.SetFile(file)
	if r3.Mode() != "blacklist" {
		t.Fatalf("旧文件模式应为 blacklist，实际 %q", r3.Mode())
	}
	if bl := r3.Blacklist(); len(bl) != 1 || bl[0] != "a.exe" {
		t.Fatalf("旧文件名单加载失败: %v", bl)
	}
}
