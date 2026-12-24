package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"url-block/internal/rules"
)

func TestURLIgnoreKeywordsFilterAndPersist(t *testing.T) {
	reg := NewURLRegistry()
	file := filepath.Join(t.TempDir(), "urlignore.json")
	reg.SetIgnoreFile(file)

	const id = "stu-1111111111111111"
	reg.Report(id, []URLVisit{
		{URL: "https://www.baidu.com/s?wd=1", Browser: "edge", Count: 1},
		{URL: "https://www.bilibili.com/video/BV1", Browser: "chrome", Count: 2},
		{URL: "https://www.bilibili.com/search?q=game", Browser: "chrome", Count: 1},
		{URL: "https://example.com/path/%E6%B8%B8%E6%88%8F/1", Browser: "chrome", Count: 1},
	})
	if got := len(reg.Query("", "", "")); got != 4 {
		t.Fatalf("设置前应有 4 条记录，实际 %d", got)
	}

	// 归一化：去空白、转小写、去空、去重；同时命中域名关键字、路径关键字与中文（URL 编码）关键字
	kws := reg.SetIgnoreKeywords([]string{" BAIDU.com ", "Search", "baidu.com", "", "游戏"})
	if len(kws) != 3 || kws[0] != "baidu.com" || kws[1] != "search" || kws[2] != "游戏" {
		t.Fatalf("归一化结果不符：%#v", kws)
	}

	rows := reg.Query("", "", "")
	if len(rows) != 1 || rows[0].URL != "https://www.bilibili.com/video/BV1" {
		t.Fatalf("过滤后应只剩 bilibili 视频页，实际 %#v", rows)
	}
	items := reg.DomainSummary("")
	if len(items) != 1 || items[0].Domain != "www.bilibili.com" || items[0].Visits != 2 {
		t.Fatalf("按域名汇总应只剩视频页 2 次，实际 %#v", items)
	}

	// 新上报中命中关键字的网址直接丢弃
	reg.Report(id, []URLVisit{
		{URL: "https://www.baidu.com/s?wd=2", Browser: "edge", Count: 1},
		{URL: "https://www.bilibili.com/video/BV2", Browser: "chrome", Count: 1},
	})
	rows = reg.Query("", "", "")
	if len(rows) != 1 || rows[0].URL != "https://www.bilibili.com/video/BV2" {
		t.Fatalf("上报过滤不正确，实际 %#v", rows)
	}

	// 持久化：重新创建注册表并从文件加载
	reg2 := NewURLRegistry()
	reg2.SetIgnoreFile(file)
	got := reg2.IgnoreKeywords()
	if len(got) != 3 || got[0] != "baidu.com" || got[1] != "search" || got[2] != "游戏" {
		t.Fatalf("重新加载关键字不符：%#v", got)
	}

	// 清空关键字后不再过滤
	reg2.SetIgnoreKeywords(nil)
	if got := reg2.IgnoreKeywords(); len(got) != 0 || got == nil {
		t.Fatalf("清空后应返回空切片（非 nil），实际 %#v", got)
	}
}

// 域名汇总按「最近访问时间」优先排序：最近有人访问的域名排最前
func TestDomainSummaryOrdersByLastVisit(t *testing.T) {
	reg := NewURLRegistry()
	old := time.Now().Add(-2 * time.Hour)
	older := time.Now().Add(-30 * time.Minute)
	fresh := time.Now().Add(-10 * time.Second)
	reg.Report("stu-aaaaaaaaaaaaaaaa", []URLVisit{
		{URL: "https://old.example.com/a", Browser: "chrome", Count: 9, Last: old},
	})
	reg.Report("stu-bbbbbbbbbbbbbbbb", []URLVisit{
		{URL: "https://older.example.com/a", Browser: "chrome", Count: 5, Last: older},
		{URL: "https://fresh.example.com/a", Browser: "chrome", Count: 1, Last: fresh},
	})
	items := reg.DomainSummary("")
	if len(items) != 3 {
		t.Fatalf("应有 3 个域名，实际 %d", len(items))
	}
	// 访问次数最多的 old.example.com 访问时间最旧，应排最后；只访问 1 次的 fresh.example.com 应排第一
	if items[0].Domain != "fresh.example.com" || items[1].Domain != "older.example.com" || items[2].Domain != "old.example.com" {
		t.Fatalf("排序应为最近访问优先，实际 %s / %s / %s", items[0].Domain, items[1].Domain, items[2].Domain)
	}
}

// 学生机离线后其访问记录应被清空：不再出现在「学生机访问概览」与「按域名统计」中。
func TestDropOfflineClearsURLData(t *testing.T) {
	reg := NewURLRegistry()
	const on = "stu-online-000000001"
	const off = "stu-offline-00000002"
	reg.Report(on, []URLVisit{{URL: "https://a.example.com/x", Browser: "chrome", Count: 2}})
	reg.Report(off, []URLVisit{{URL: "https://b.example.com/y", Browser: "chrome", Count: 5}})
	if len(reg.Query("", "", "")) != 2 || len(reg.DomainSummary("")) != 2 {
		t.Fatalf("清理前应有两台机器的记录")
	}
	// 离线机器（off）被清空，在线机器（on）保留
	n := reg.DropOffline(func(id string) bool { return id == on })
	if n != 1 {
		t.Fatalf("应清理 1 台离线机器，实际 %d", n)
	}
	rows := reg.Query("", "", "")
	if len(rows) != 1 || rows[0].ID != on {
		t.Fatalf("离线机器记录应已清空，实际 %#v", rows)
	}
	items := reg.DomainSummary("")
	if len(items) != 1 || items[0].Domain != "a.example.com" || items[0].Students != 1 {
		t.Fatalf("按域名统计不应再包含离线机器，实际 %#v", items)
	}
	if reg.Count() != 1 {
		t.Fatalf("Count = %d, want 1", reg.Count())
	}
	// 再次清理无事发生
	if n := reg.DropOffline(func(id string) bool { return id == on }); n != 0 {
		t.Fatalf("再次清理应为 0，实际 %d", n)
	}
}

// 接口层：离线学生机（无心跳）的访问记录在查询前即被清空，
// 「学生机访问概览」(/api/urls) 与「按域名统计」(/api/urls/summary) 都不再包含它。
func TestOfflineStudentURLDataClearedByAPI(t *testing.T) {
	store, err := rules.NewStore("")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(New(store, "").Handler())
	defer srv.Close()

	const onlineID = "stu-online-1111111111"
	const offlineID = "stu-offline-222222222"
	// 在线学生机先心跳（/api/rules?id=），再上报访问记录
	r1, err := http.Get(srv.URL + "/api/rules?id=" + onlineID + "&name=A01")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, r1.Body)
	r1.Body.Close()

	post := func(id, url string) {
		body := `{"id":"` + id + `","urls":[{"url":"` + url + `","browser":"chrome","count":1}]}`
		resp, err := http.Post(srv.URL+"/api/client/urls", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	post(onlineID, "https://a.example.com/x")
	post(offlineID, "https://b.example.com/y")

	get := func(path string) string {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if s := get("/api/urls/summary"); !strings.Contains(s, "a.example.com") || strings.Contains(s, "b.example.com") {
		t.Fatalf("按域名统计应只含在线机器域名: %s", s)
	}
	rows := get("/api/urls")
	if !strings.Contains(rows, onlineID) || strings.Contains(rows, offlineID) {
		t.Fatalf("访问概览应已清空离线机器记录: %s", rows)
	}
}
