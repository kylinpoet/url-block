// Package main 实现学生客户端：本地 HTTP(S) 代理拦截 + 规则轮询 + 自守护。
package main

import (
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"url-block/internal/rules"
)

var _ = rules.Rule{} // 保持包引用

// Proxy 是本地拦截代理。
// 说明：代理只负责拦截/转发，不再把经过代理的请求当作"访问网址"上报——
// 系统代理会收到各类软件（含浏览器后台进程、系统更新等）的后台请求，
// 这些不是学生打开的页面；网页访问监控只由浏览器窗口地址栏扫描采集。
type Proxy struct {
	store *rules.Store // 客户端本地规则表（由轮询器热更新）
	mode  atomic.Value // string：default / block_all / allow_all
}

// NewProxy 创建代理。
func NewProxy(store *rules.Store) *Proxy {
	p := &Proxy{store: store}
	p.mode.Store(modeDefault)
	return p
}

// SetMode 切换管控模式（由轮询器根据服务端下发指令调用）。
// block_all：全禁；allow_all：全放行；default：跟随全局规则。
func (p *Proxy) SetMode(m string) {
	old := p.mode.Load().(string)
	if old != m {
		log.Printf("[客户端] 管控模式切换：%s -> %s", old, m)
		p.mode.Store(m)
	}
}

// blocked 判断 host+path 是否应被拦截（考虑模式覆盖与名单模式）。
// block_all 全禁；allow_all 全放行；default 按全局名单（黑名单 / 白名单模式）。
func (p *Proxy) blocked(host, path string) bool {
	switch p.mode.Load().(string) {
	case modeBlockAll:
		return true
	case modeAllowAll:
		return false
	}
	return p.store.Blocked(host, path)
}

// ListenAndServe 在 addr（如 127.0.0.1:8080）启动代理服务（阻塞）。
func (p *Proxy) ListenAndServe(addr string) error {
	srv := &http.Server{
		Addr:    addr,
		Handler: http.HandlerFunc(p.serveHTTP),
		// 隧道转发耗时可能较长，超时放宽
		ReadHeaderTimeout: 15 * time.Second,
	}
	log.Printf("[客户端] 本地代理监听 %s", addr)
	return srv.ListenAndServe()
}

// ListenAndServeWithRetry 启动代理；若端口被刚结束的旧实例短暂占用，
// 则等待 wait 后重试，最多 attempts 次。其它错误直接返回。
func (p *Proxy) ListenAndServeWithRetry(addr string, attempts int, wait time.Duration) error {
	var err error
	for i := 0; i < attempts; i++ {
		if err = p.ListenAndServe(addr); err == nil {
			return nil
		}
		if !isAddrInUse(err) {
			return err
		}
		log.Printf("[客户端] 代理端口 %s 仍被占用，%v 后重试（%d/%d）", addr, wait, i+1, attempts)
		time.Sleep(wait)
	}
	return err
}

// isAddrInUse 判断错误是否为"端口被占用"。
func isAddrInUse(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "address already in use") ||
		strings.Contains(s, "only one usage of each socket address") ||
		strings.Contains(s, "每个套接字地址只能使用一次")
}

// serveHTTP 是代理总入口，区分普通 HTTP 请求与 HTTPS CONNECT 隧道。
func (p *Proxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleHTTP(w, r)
}

// checkBlocked 兼容保留：判断请求目标是否命中封禁规则。
// 返回命中与否；host 已去端口、小写。
func (p *Proxy) checkBlocked(host, path string) bool {
	host = normalizeHostPort(host)
	return p.blocked(host, path)
}

// handleHTTP 处理普通 HTTP 明文代理请求（可看到完整 URL，支持路径级拦截）。
func (p *Proxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	u, err := url.Parse(r.URL.String())
	host := r.Host
	path := "/"
	if err == nil {
		host = u.Hostname()
		path = u.Path
		if path == "" {
			path = "/"
		}
	}

	if p.checkBlocked(host, path) {
		log.Printf("[拦截] HTTP %s%s 来自 %s", host, path, r.RemoteAddr)
		writeBlockPage(w, host)
		return
	}

	// 改写为正向代理转发：去掉代理特有头，直连目标
	tr := &http.Transport{}
	outReq, err := http.NewRequest(r.Method, r.URL.String(), r.Body)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	copyHeaders(outReq.Header, r.Header)
	outReq.Header.Del("Proxy-Connection")
	outReq.Header.Del("Proxy-Authorization")

	resp, err := tr.RoundTrip(outReq)
	if err != nil {
		http.Error(w, "上游连接失败: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

// handleConnect 处理 HTTPS CONNECT 隧道：在建立隧道前按域名拦截，
// 隧道建立后仅做字节转发（无法也无需查看加密内容）。
func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	host := normalizeHostPort(r.Host) // CONNECT 的 Host 即目标 "域名:443"
	if p.checkBlocked(host, "/") {
		log.Printf("[拦截] HTTPS %s 来自 %s", host, r.RemoteAddr)
		// 劫持连接返回拦截提示页（浏览器地址栏仍显示原网址）
		hj, ok := w.(http.Hijacker)
		if !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		conn, _, err := hj.Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = conn.Write([]byte(blockPageHTTPResponse(host)))
		return
	}

	// 未命中：建立到目标的 TCP 隧道
	target, err := net.DialTimeout("tcp", r.Host, 10*time.Second)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		target.Close()
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		target.Close()
		return
	}
	// 告知浏览器隧道建立成功
	_, _ = conn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))

	// 双向字节转发
	go transfer(target, conn)
	go transfer(conn, target)
}

// transfer 双向拷贝，一端关闭时结束。
func transfer(dst, src net.Conn) {
	defer dst.Close()
	defer src.Close()
	_, _ = io.Copy(dst, src)
}

// ---- 工具函数 ----

// normalizeHostPort 去除 host:port 中的端口并转小写。
func normalizeHostPort(hostport string) string {
	hostport = strings.TrimSpace(strings.ToLower(hostport))
	if i := strings.LastIndex(hostport, ":"); i > 0 {
		// IPv6 情况简化处理：机房场景以域名/IPv4 为主
		if !strings.Contains(hostport[i:], "]") {
			hostport = hostport[:i]
		}
	}
	return hostport
}

func copyHeaders(dst, src http.Header) {
	for k, vs := range src {
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

// writeBlockPage 以 HTTP 响应返回拦截提示页（HTTP 明文请求用）。
func writeBlockPage(w http.ResponseWriter, host string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(blockPageHTML(host)))
}

// blockPageHTTPResponse 构造原始 HTTP 响应文本（CONNECT 劫持用，
// 此时隧道未建立，需手写带状态行的完整响应）。
func blockPageHTTPResponse(host string) string {
	body := blockPageHTML(host)
	return "HTTP/1.1 403 Forbidden\r\n" +
		"Content-Type: text/html; charset=utf-8\r\n" +
		"Connection: close\r\n" +
		"Content-Length: " + itoa(len(body)) + "\r\n\r\n" +
		body
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

// blockPageHTML 学生看到的拦截提示页。
func blockPageHTML(host string) string {
	return `<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="UTF-8">
<title>访问受限</title>
<style>
body { font-family: system-ui, "Microsoft YaHei", sans-serif; background:#F5F7FA;
  display:flex; align-items:center; justify-content:center; min-height:100vh; margin:0; }
.box { background:#fff; border:1px solid #E5E7EB; border-radius:12px;
  padding:48px 64px; text-align:center; box-shadow:0 4px 16px rgba(0,0,0,.06); }
.icon { font-size:48px; }
h1 { font-size:20px; color:#1F2937; margin:16px 0 8px; }
p { font-size:14px; color:#6B7280; margin:4px 0; }
.host { color:#DC2626; font-weight:600; }
</style>
</head>
<body>
<div class="box">
  <div class="icon">&#128679;</div>
  <h1>该网址已被管控系统拦截</h1>
  <p>站点 <span class="host">` + htmlEscape(host) + `</span> 不在允许访问范围内</p>
  <p>如有疑问请咨询任课教师</p>
</div>
</body>
</html>`
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;")
	return r.Replace(s)
}
