package main

import (
	"testing"
	"time"
)

func TestVisitTrackerIgnoreKeywords(t *testing.T) {
	tr := NewVisitTracker("http://127.0.0.1:1", "stu-test")
	tr.Add("https://www.bilibili.com/video/BV1", "chrome")
	tr.Add("https://www.baidu.com/s?wd=x", "edge")
	if n := len(tr.visits); n != 2 {
		t.Fatalf("应记录 2 条访问，实际 %d", n)
	}

	// 设置不监控关键字：已记录的匹配项立即清除，后续 Add 也直接忽略
	tr.SetIgnoreKeywords([]string{" BAIDU.com ", "baidu.com"})
	if n := len(tr.visits); n != 1 {
		t.Fatalf("命中关键字后应只剩 1 条，实际 %d", n)
	}
	if _, ok := tr.visits["https://www.bilibili.com/video/BV1"]; !ok {
		t.Fatal("未命中关键字的记录不应被清除")
	}
	tr.Add("https://www.baidu.com/s?wd=2", "edge")
	if n := len(tr.visits); n != 1 {
		t.Fatalf("命中关键字的网址不应再记录，实际 %d 条", n)
	}

	// 路径关键字 + 中文（URL 编码）关键字匹配
	tr.Add("https://www.bilibili.com/search?q=game", "chrome")
	tr.Add("https://example.com/path/%E6%B8%B8%E6%88%8F/1", "chrome")
	tr.SetIgnoreKeywords([]string{"search", "游戏"})
	if n := len(tr.visits); n != 1 {
		t.Fatalf("路径/中文关键字应过滤 2 条，实际剩 %d 条", n)
	}
}

// 学生停留在同一页面时，访问次数不应累加，但「最近访问时间」要刷新
func TestVisitTrackerTouchKeepsCount(t *testing.T) {
	tr := NewVisitTracker("http://127.0.0.1:1", "stu-touch")
	tr.Add("https://www.bilibili.com/video/BV1", "chrome")
	e := tr.visits["https://www.bilibili.com/video/BV1"]
	if e == nil || e.Count != 1 {
		t.Fatalf("首次访问应计 1 次，实际 %+v", e)
	}
	first := e.Last

	tr.Touch("https://www.bilibili.com/video/BV1", "chrome")
	e = tr.visits["https://www.bilibili.com/video/BV1"]
	if e.Count != 1 {
		t.Fatalf("Touch 不应累加访问次数，实际 %d", e.Count)
	}
	if e.Last.Before(first) {
		t.Fatal("Touch 后最近访问时间不应倒退")
	}
	// 时间精度有限，等待后再次 Touch 才能确保时间确实前移
	time.Sleep(5 * time.Millisecond)
	tr.Touch("https://www.bilibili.com/video/BV1", "chrome")
	e = tr.visits["https://www.bilibili.com/video/BV1"]
	if !e.Last.After(first) {
		t.Fatal("Touch 应刷新最近访问时间")
	}
}
