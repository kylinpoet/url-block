package server

import (
	"path/filepath"
	"testing"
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
