package server

import (
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// 本文件实现"学生机访问网址记录"的服务端部分：
//   - 客户端通过本地代理与浏览器地址栏（Chrome / Edge）采集访问的网址，每 5 秒上报一次；
//   - 管理页可按 URL 关键字筛选学生机（GET /api/urls?url=...）；
//   - 支持批量关闭显示某个网址的浏览器窗口（POST /api/urls/close）；
//   - 可从访问记录中选取网址加入封禁规则（由管理页调用 /api/rules 完成）。

// URLVisit 是一条访问记录（按 URL 聚合）。
type URLVisit struct {
	URL     string    `json:"url"`
	Browser string    `json:"browser,omitempty"` // chrome / edge / web
	Count   int       `json:"count"`
	First   time.Time `json:"-"`
	Last    time.Time `json:"-"`
}

// URLRow 是返回给管理页的一行访问记录（学生机 × URL）。
type URLRow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	IP      string `json:"ip"`
	Online  bool   `json:"online"`
	URL     string `json:"url"`
	Host    string `json:"host"`
	Browser string `json:"browser"`
	Count   int    `json:"count"`
	Last    string `json:"last"`
	Updated string `json:"updated,omitempty"`
}

type urlReport struct {
	ID      string
	Updated time.Time
	Visits  []URLVisit
}

// URLRegistry 保存各学生机最近上报的访问网址，以及「监控白名单」关键字列表
// （白名单内的网址默认不在网页访问监控中显示，批量关闭窗口时也不会出现）。
type URLRegistry struct {
	mu         sync.Mutex
	hosts      map[string]*urlReport
	ignoreFile string   // urlignore.json 路径；为空表示不持久化
	ignore     []string // 不监控网址关键字（小写、去重）
}

// NewURLRegistry 创建访问记录注册表。
func NewURLRegistry() *URLRegistry {
	return &URLRegistry{hosts: make(map[string]*urlReport), ignore: []string{}}
}

// SetIgnoreFile 设置「监控白名单」关键字的持久化文件并加载已有内容。
func (r *URLRegistry) SetIgnoreFile(file string) {
	r.mu.Lock()
	r.ignoreFile = file
	r.mu.Unlock()
	data, err := os.ReadFile(file)
	if err != nil {
		return
	}
	var raw struct {
		Keywords []string `json:"keywords"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	norm := normalizeIgnoreKeywords(raw.Keywords)
	r.mu.Lock()
	r.ignore = norm
	r.purgeIgnoredLocked()
	r.mu.Unlock()
}

// normalizeIgnoreKeywords 归一化关键字：去首尾空白、转小写、去空、去重、限制长度。
func normalizeIgnoreKeywords(list []string) []string {
	out := make([]string, 0, len(list))
	seen := make(map[string]bool)
	for _, k := range list {
		k = strings.ToLower(strings.TrimSpace(k))
		if k == "" || len(k) > 200 || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
		if len(out) >= 200 {
			break
		}
	}
	return out
}

// urlIgnored 判断网址是否命中任一"不监控"关键字（不区分大小写，对完整网址 / 解码后的路径包含匹配）。
func urlIgnored(rawURL string, keywords []string) bool {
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

// IgnoreKeywords 返回当前「不监控网址」关键字列表副本（永不为 nil）。
func (r *URLRegistry) IgnoreKeywords() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.ignore))
	copy(out, r.ignore)
	return out
}

// SetIgnoreKeywords 替换「不监控网址」关键字列表：持久化并立即清理已记录中命中的网址，
// 返回归一化后的列表。
func (r *URLRegistry) SetIgnoreKeywords(list []string) []string {
	norm := normalizeIgnoreKeywords(list)
	r.mu.Lock()
	r.ignore = norm
	r.purgeIgnoredLocked()
	r.saveIgnoreLocked()
	r.mu.Unlock()
	return norm
}

// purgeIgnoredLocked 删除已上报记录中命中不监控关键字的条目（调用方需持有锁）。
func (r *URLRegistry) purgeIgnoredLocked() {
	if len(r.ignore) == 0 {
		return
	}
	for _, h := range r.hosts {
		out := h.Visits[:0]
		for _, v := range h.Visits {
			if !urlIgnored(v.URL, r.ignore) {
				out = append(out, v)
			}
		}
		h.Visits = out
	}
}

// saveIgnoreLocked 持久化不监控关键字到 urlignore.json。
func (r *URLRegistry) saveIgnoreLocked() {
	if r.ignoreFile == "" {
		return
	}
	data, err := json.MarshalIndent(struct {
		Keywords []string `json:"keywords"`
	}{Keywords: r.ignore}, "", "  ")
	if err != nil {
		return
	}
	tmp := r.ignoreFile + ".tmp"
	if os.WriteFile(tmp, data, 0644) != nil {
		return
	}
	_ = os.Rename(tmp, r.ignoreFile)
}

// cleanVisitURL 校验并归一化访问网址：仅接受 http/https，去掉首尾空白，限制长度。
func cleanVisitURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1024 {
		return ""
	}
	low := strings.ToLower(raw)
	if !strings.HasPrefix(low, "http://") && !strings.HasPrefix(low, "https://") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	return raw
}

// Report 记录一台学生机的访问网址列表（整体替换为最新快照）。
func (r *URLRegistry) Report(id string, visits []URLVisit) {
	if !safeClientID(id) {
		return
	}
	now := time.Now()
	r.mu.Lock()
	ignore := append([]string(nil), r.ignore...)
	r.mu.Unlock()
	out := make([]URLVisit, 0, len(visits))
	seen := make(map[string]int)
	for _, v := range visits {
		u := cleanVisitURL(v.URL)
		if u == "" || urlIgnored(u, ignore) {
			continue
		}
		b := cleanBrowser(v.Browser)
		if idx, ok := seen[u]; ok {
			out[idx].Count += maxInt(v.Count, 1)
			if b != "" && out[idx].Browser == "" {
				out[idx].Browser = b
			}
			if !v.Last.IsZero() && v.Last.After(out[idx].Last) {
				out[idx].Last = v.Last
			}
			continue
		}
		seen[u] = len(out)
		if v.Count <= 0 {
			v.Count = 1
		}
		if v.Last.IsZero() {
			v.Last = now
		}
		if v.First.IsZero() {
			v.First = v.Last
		}
		out = append(out, URLVisit{URL: u, Browser: b, Count: v.Count, First: v.First, Last: v.Last})
		if len(out) >= 300 {
			break
		}
	}
	r.mu.Lock()
	r.hosts[id] = &urlReport{ID: id, Updated: now, Visits: out}
	r.mu.Unlock()
}

// DropHost 移除某台学生机的访问记录。
func (r *URLRegistry) DropHost(id string) {
	r.mu.Lock()
	delete(r.hosts, id)
	r.mu.Unlock()
}

// DropOffline 清空已离线学生机的访问记录：isOnline 返回 false 的机器其全部访问数据被删除，
// 不再出现在「学生机访问概览」与「按域名统计访问学生机」中（重新上线后由客户端重新上报）。
// 返回本次清理的机器台数。
func (r *URLRegistry) DropOffline(isOnline func(id string) bool) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for id := range r.hosts {
		if !isOnline(id) {
			delete(r.hosts, id)
			n++
		}
	}
	return n
}

// Count 返回访问记录总条数。
func (r *URLRegistry) Count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, h := range r.hosts {
		n += len(h.Visits)
	}
	return n
}

// DomainOf 提取网址的根域名：去掉协议后取第一个 "/"（以及 ? / #）之前的内容，
// 例如 https://www.bilibili.com/video/BV1 → www.bilibili.com。
func DomainOf(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	s := raw
	if i := strings.Index(s, "://"); i >= 0 {
		s = s[i+3:]
	}
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		s = s[:i]
	}
	// 去掉可能存在的用户信息与端口
	if i := strings.LastIndex(s, "@"); i >= 0 {
		s = s[i+1:]
	}
	if i := strings.LastIndex(s, ":"); i >= 0 && !strings.Contains(s[i:], "]") {
		s = s[:i]
	}
	return strings.ToLower(strings.TrimSpace(s))
}

// URLDomainItem 是按根域名汇总的一条统计：有多少台学生机访问过该域名。
type URLDomainItem struct {
	Domain   string `json:"domain"`   // 根域名（第一个 / 前的内容）
	Students int    `json:"students"` // 访问过该域名的学生机台数
	Visits   int    `json:"visits"`   // 访问总次数
	Last     string `json:"last"`     // 最近访问时间（RFC3339）
}

// DomainSummary 按根域名汇总所有学生机的访问记录（q 非空时只保留域名包含 q 的项），
// 按「最近访问时间降序 → 学生机台数降序 → 访问次数降序 → 域名」排序：
// 监控页最关心"此刻谁在访问什么"，最近访问的域名排在最前。
func (r *URLRegistry) DomainSummary(q string) []URLDomainItem {
	q = strings.ToLower(strings.TrimSpace(q))
	r.mu.Lock()
	defer r.mu.Unlock()
	type agg struct {
		students int
		visits   int
		last     time.Time
	}
	byDomain := make(map[string]*agg)
	for _, h := range r.hosts {
		seenHost := make(map[string]bool)
		for _, v := range h.Visits {
			if urlIgnored(v.URL, r.ignore) {
				continue
			}
			d := DomainOf(v.URL)
			if d == "" {
				continue
			}
			if q != "" && !strings.Contains(d, q) {
				continue
			}
			a, ok := byDomain[d]
			if !ok {
				a = &agg{}
				byDomain[d] = a
			}
			if !seenHost[d] {
				seenHost[d] = true
				a.students++
			}
			a.visits += v.Count
			if v.Last.After(a.last) {
				a.last = v.Last
			}
		}
	}
	out := make([]URLDomainItem, 0, len(byDomain))
	for d, a := range byDomain {
		item := URLDomainItem{Domain: d, Students: a.students, Visits: a.visits}
		if !a.last.IsZero() {
			item.Last = a.last.Format(time.RFC3339)
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Last != out[j].Last {
			return out[i].Last > out[j].Last
		}
		if out[i].Students != out[j].Students {
			return out[i].Students > out[j].Students
		}
		if out[i].Visits != out[j].Visits {
			return out[i].Visits > out[j].Visits
		}
		return out[i].Domain < out[j].Domain
	})
	return out
}

// Query 按 URL 关键字、浏览器、根域名筛选访问记录，按最近访问时间倒序返回（最多 1000 行）。
// domainFilter 非空时只保留根域名完全相同的记录（不区分大小写）。
func (r *URLRegistry) Query(urlFilter, browserFilter, domainFilter string) []URLRow {
	urlFilter = strings.ToLower(strings.TrimSpace(urlFilter))
	browserFilter = cleanBrowser(browserFilter)
	domainFilter = strings.ToLower(strings.TrimSpace(domainFilter))
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]URLRow, 0)
	for _, h := range r.hosts {
		updated := ""
		if !h.Updated.IsZero() {
			updated = h.Updated.Format(time.RFC3339)
		}
		for _, v := range h.Visits {
			if urlIgnored(v.URL, r.ignore) {
				continue
			}
			if urlFilter != "" && !strings.Contains(strings.ToLower(v.URL), urlFilter) {
				continue
			}
			if browserFilter != "" && cleanBrowser(v.Browser) != browserFilter {
				continue
			}
			if domainFilter != "" && DomainOf(v.URL) != domainFilter {
				continue
			}
			host := ""
			if u, err := url.Parse(v.URL); err == nil {
				host = u.Hostname()
			}
			row := URLRow{
				ID:      h.ID,
				URL:     v.URL,
				Host:    host,
				Browser: v.Browser,
				Count:   v.Count,
				Last:    v.Last.Format(time.RFC3339),
				Updated: updated,
			}
			out = append(out, row)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Last != out[j].Last {
			return out[i].Last > out[j].Last
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].URL < out[j].URL
	})
	if len(out) > 1000 {
		out = out[:1000]
	}
	return out
}

// ---- HTTP 接口 ----

// clientURLsRequest 是客户端上报访问网址的请求体。
type clientURLsRequest struct {
	ID   string `json:"id"`
	URLs []struct {
		URL     string `json:"url"`
		Browser string `json:"browser"`
		Count   int    `json:"count"`
		Last    string `json:"last"`
	} `json:"urls"`
}

// handleClientURLs 接收学生端上报的访问网址（免鉴权，学生端无管理密码）。
func (s *Server) handleClientURLs(w http.ResponseWriter, r *http.Request) {
	var req clientURLsRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if !safeClientID(req.ID) {
		http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
		return
	}
	visits := make([]URLVisit, 0, len(req.URLs))
	for _, u := range req.URLs {
		v := URLVisit{URL: u.URL, Browser: u.Browser, Count: u.Count}
		if t, err := time.Parse(time.RFC3339, u.Last); err == nil {
			v.Last = t
			v.First = t
		}
		visits = append(visits, v)
	}
	s.urls.Report(req.ID, visits)
	writeJSON(w, map[string]any{"ok": true})
}

// handleURLsSummary 返回按根域名汇总的统计（域名 → 访问过的学生机台数/次数）。
// 汇总前先清空已离线学生机的访问记录，避免离线机器的旧数据残留在统计里。
func (s *Server) handleURLsSummary(w http.ResponseWriter, r *http.Request) {
	s.purgeOfflineURLs()
	items := s.urls.DomainSummary(r.URL.Query().Get("q"))
	writeJSON(w, map[string]any{
		"items":     items,
		"total":     len(items),
		"rule_mode": s.store.Mode(),
	})
}

// purgeOfflineURLs 清空已离线学生机的访问数据（学生机访问概览 / 按域名统计同步消失）。
func (s *Server) purgeOfflineURLs() {
	s.urls.DropOffline(s.students.Online)
}

// urlJanitor 周期清理已离线学生机的访问记录：学生离线后其「学生机访问概览」与
// 「按域名统计访问学生机」数据自动清空，无需等管理页请求触发。
func (s *Server) urlJanitor() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		s.purgeOfflineURLs()
	}
}

// handleURLIgnoreGet 返回「监控白名单」关键字列表。
func (s *Server) handleURLIgnoreGet(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"keywords": s.urls.IgnoreKeywords()})
}

// handleURLIgnoreSet 保存「监控白名单」关键字列表并下发（版本递增唤醒长轮询客户端）。
func (s *Server) handleURLIgnoreSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Keywords []string `json:"keywords"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	keywords := s.urls.SetIgnoreKeywords(req.Keywords)
	s.store.BumpVersion()
	s.notifyChanged()
	log.Printf("[服务端] 监控白名单关键字已更新，共 %d 个：%s", len(keywords), strings.Join(keywords, ", "))
	writeJSON(w, map[string]any{"ok": true, "keywords": keywords})
}

// handleURLs 返回访问记录（可按 URL 关键字、浏览器、根域名、学生机关键字筛选）。
// 同样先清空已离线学生机的访问数据，保证「学生机访问概览」与明细都不含离线机器。
func (s *Server) handleURLs(w http.ResponseWriter, r *http.Request) {
	s.purgeOfflineURLs()
	q := r.URL.Query()
	rows := s.urls.Query(q.Get("url"), q.Get("browser"), q.Get("domain"))
	kw := strings.ToLower(strings.TrimSpace(q.Get("q")))
	if kw != "" {
		filtered := rows[:0]
		for _, row := range rows {
			hay := strings.ToLower(row.Name + " " + row.IP + " " + row.ID)
			if strings.Contains(hay, kw) {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}
	for i := range rows {
		if st, ok := s.students.Get(rows[i].ID); ok {
			rows[i].Name = st.Name
			rows[i].IP = st.IP
			rows[i].Online = st.Online
		}
	}
	writeJSON(w, map[string]any{"rows": rows, "total": len(rows)})
}

// urlCloseRequest 是批量关闭网址窗口的请求体。
type urlCloseRequest struct {
	Targets []struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	} `json:"targets"`
}

// handleURLClose 批量关闭显示指定网址的浏览器窗口（Chrome / Edge）。
func (s *Server) handleURLClose(w http.ResponseWriter, r *http.Request) {
	var req urlCloseRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	var targets []execActionTarget
	var skipped int
	seen := make(map[string]bool)
	for _, t := range req.Targets {
		if !safeClientID(t.ID) {
			continue
		}
		u := cleanVisitURL(t.URL)
		if u == "" {
			continue
		}
		key := t.ID + "|" + u
		if seen[key] {
			continue
		}
		seen[key] = true
		if !s.students.Online(t.ID) {
			skipped++
			continue
		}
		targets = append(targets, execActionTarget{ClientID: t.ID, Text: u})
	}
	if len(targets) == 0 {
		http.Error(w, `{"error":"所选学生机均离线或未选择网址"}`, http.StatusBadRequest)
		return
	}
	task := s.exec.DispatchAction(ExecShellURL, "close_url", "关闭网址窗口", targets, remoteIP(r), s.students.NameOf)
	log.Printf("[服务端] 批量关闭网址窗口：%d 个（跳过离线 %d 个），来源 %s", len(targets), skipped, remoteIP(r))
	s.store.BumpVersion()
	s.notifyChanged()
	writeJSON(w, map[string]any{
		"ok":      true,
		"task_id": task.ID,
		"targets": len(targets),
		"skipped": skipped,
	})
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
