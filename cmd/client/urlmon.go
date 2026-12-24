package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 本文件实现客户端"访问网址记录"的公共部分：
//   - VisitTracker 汇总浏览器窗口采集到的网址（仅学生机上打开的页面，不含代理看到的
//     后台网络请求），按 URL 去重聚合并套用"不监控网址"关键字过滤；
//   - 每 5 秒把最新快照上报服务端（POST /api/client/urls），供管理页按 URL 筛选学生机、
//     选取网址加入封禁规则、批量关闭窗口。

const (
	visitMaxEntries = 300
	visitFlushEvery = 5 * time.Second
)

// visitEntry 是一条访问记录。
type visitEntry struct {
	URL     string    `json:"url"`
	Browser string    `json:"browser,omitempty"`
	Count   int       `json:"count"`
	Last    time.Time `json:"-"`
}

// VisitTracker 记录本机访问过的网址并周期上报。
type VisitTracker struct {
	serverURL atomic.Value // string
	clientID  string
	client    *http.Client
	mu        sync.Mutex
	visits    map[string]*visitEntry
	ignore    []string // 不监控网址关键字（小写）：网址包含任一关键字即不记录
	dirty     bool
	lastSend  time.Time
}

// NewVisitTracker 创建访问记录器。
func NewVisitTracker(serverURL, clientID string) *VisitTracker {
	t := &VisitTracker{
		clientID: clientID,
		client:   &http.Client{Timeout: 8 * time.Second},
		visits:   make(map[string]*visitEntry),
	}
	t.serverURL.Store(serverURL)
	return t
}

// SetServerURL 更新服务端地址。
func (t *VisitTracker) SetServerURL(u string) {
	if u != "" {
		t.serverURL.Store(u)
	}
}

// Add 记录一次访问。browser 为 chrome / edge / web；无效或本机地址会被忽略。
// count=false 表示只刷新"最近访问时间"、不累加访问次数：学生停留在同一页面时，
// 管理页「最近访问」仍应显示为刚刚（否则会一直停在打开页面的那一刻）。
func (t *VisitTracker) Add(rawURL, browser string) { t.add(rawURL, browser, true) }

// Touch 只刷新一条记录的最近访问时间（不累加次数），用于学生停留在同一页面的场景。
func (t *VisitTracker) Touch(rawURL, browser string) { t.add(rawURL, browser, false) }

func (t *VisitTracker) add(rawURL, browser string, count bool) {
	u := normalizeVisitURL(rawURL)
	if u == "" {
		return
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if urlIgnoredByKeyword(u, t.ignore) {
		return
	}
	if e, ok := t.visits[u]; ok {
		if count {
			e.Count++
		}
		e.Last = now
		if browser != "" && browser != "web" {
			e.Browser = browser
		}
		t.dirty = true
		return
	}
	if len(t.visits) >= visitMaxEntries {
		// 淘汰最久未访问的一条
		var oldestKey string
		var oldest time.Time
		for k, e := range t.visits {
			if oldestKey == "" || e.Last.Before(oldest) {
				oldestKey, oldest = k, e.Last
			}
		}
		if oldestKey != "" {
			delete(t.visits, oldestKey)
		}
	}
	t.visits[u] = &visitEntry{URL: u, Browser: browser, Count: 1, Last: now}
	t.dirty = true
}

// SetIgnoreKeywords 更新「不监控网址」关键字列表（包含匹配、不区分大小写）：
// 命中关键字的网址不再记录，并立即清除已记录的匹配项。
func (t *VisitTracker) SetIgnoreKeywords(list []string) {
	norm := make([]string, 0, len(list))
	seen := make(map[string]bool)
	for _, k := range list {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" || len(k) > 200 || seen[k] {
			continue
		}
		seen[k] = true
		norm = append(norm, k)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ignore = norm
	removed := false
	for u := range t.visits {
		if urlIgnoredByKeyword(u, norm) {
			delete(t.visits, u)
			removed = true
		}
	}
	if removed {
		t.dirty = true
	}
}

// normalizeVisitURL 归一化访问网址：仅保留 http/https，去掉片段与本机回环地址。
func normalizeVisitURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 900 {
		return ""
	}
	if !strings.HasPrefix(strings.ToLower(raw), "http://") && !strings.HasPrefix(strings.ToLower(raw), "https://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "localhost" || host == "127.0.0.1" || host == "::1" || host == "0.0.0.0" {
		return ""
	}
	u.Fragment = ""
	u.User = nil
	return u.String()
}

// urlIgnoredByKeyword 判断网址是否命中「不监控网址」关键字（不区分大小写；对网址原文
// 及解码后的域名 + 路径 + 查询串做包含匹配，兼顾中文等被百分号编码的路径）。
func urlIgnoredByKeyword(rawURL string, keywords []string) bool {
	if len(keywords) == 0 {
		return false
	}
	low := strings.ToLower(rawURL)
	decoded := ""
	if u, err := url.Parse(rawURL); err == nil {
		if p, err := url.PathUnescape(u.EscapedPath()); err == nil && p != "" {
			decoded = strings.ToLower(u.Host + p)
		}
		if q, err := url.QueryUnescape(u.RawQuery); err == nil && q != "" {
			decoded += "?" + strings.ToLower(q)
		}
	}
	for _, kw := range keywords {
		if kw == "" {
			continue
		}
		if strings.Contains(low, kw) || (decoded != "" && strings.Contains(decoded, kw)) {
			return true
		}
	}
	return false
}

// Run 周期上报循环（阻塞，建议放 goroutine）。
func (t *VisitTracker) Run() {
	ticker := time.NewTicker(visitFlushEvery)
	defer ticker.Stop()
	for {
		t.flush(false)
		<-ticker.C
	}
}

// flush 上报最新快照。force=false 时仅在数据有变化时发送；每 30 秒强制心跳一次。
func (t *VisitTracker) flush(force bool) {
	t.mu.Lock()
	if !t.dirty && !force && time.Since(t.lastSend) < 30*time.Second {
		t.mu.Unlock()
		return
	}
	list := make([]visitEntry, 0, len(t.visits))
	for _, e := range t.visits {
		list = append(list, *e)
	}
	t.dirty = false
	t.mu.Unlock()
	if len(list) == 0 {
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Last.After(list[j].Last) })
	type wireVisit struct {
		URL     string `json:"url"`
		Browser string `json:"browser"`
		Count   int    `json:"count"`
		Last    string `json:"last"`
	}
	wire := make([]wireVisit, 0, len(list))
	for _, e := range list {
		wire = append(wire, wireVisit{URL: e.URL, Browser: e.Browser, Count: e.Count, Last: e.Last.Format(time.RFC3339)})
	}
	body, err := json.Marshal(map[string]any{"id": t.clientID, "urls": wire})
	if err != nil {
		return
	}
	u, _ := t.serverURL.Load().(string)
	if u == "" {
		return
	}
	resp, err := t.client.Post(u+"/api/client/urls", "application/json; charset=utf-8", bytes.NewReader(body))
	if err != nil {
		t.mu.Lock()
		t.dirty = true
		t.mu.Unlock()
		return
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.mu.Lock()
		t.dirty = true
		t.mu.Unlock()
		return
	}
	t.mu.Lock()
	t.lastSend = time.Now()
	t.mu.Unlock()
}

// logVisitReport 输出首次上报的调试日志（仅一次）。
var visitLogged atomic.Bool

func logVisitOnce() {
	if visitLogged.CompareAndSwap(false, true) {
		log.Printf("[客户端] 访问网址采集已启用（仅记录 Chrome/Edge 打开的页面）")
	}
}
