package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"url-block/internal/rules"
	"url-block/internal/version"
)

// 客户端管控模式（与服务端对应）。
const (
	modeDefault  = "default"   // 跟随全局规则
	modeBlockAll = "block_all" // 全禁
	modeAllowAll = "allow_all" // 全放行
)

const (
	// requestTimeout 是单次请求的硬性上限（含长轮询）。
	// 没有它，半开连接（网络切换后 TCP 未报错）会让同步循环永久阻塞，
	// 表现为"客户端断线后再也不上线"。
	// 服务端长轮询挂起 30s，此处留足余量。
	requestTimeout = 50 * time.Second
	// maxBackoff 是重连退避上限。
	maxBackoff = 30 * time.Second
	// reconnectHint 连续失败到该次数后提示一次（避免日志刷屏）。
	reconnectHint = 3
)

// Poller 从服务端同步规则：长轮询（立即生效）+ 短轮询兜底。
// 长轮询挂住连接等服务端推送，规则变更毫秒级生效；
// 网络异常时按指数退避重连（1/2/4/8/16/30 秒），恢复后自动回到长轮询。
// 同时处理：学生机单独管控模式（block_all/allow_all）、服务端地址迁移跟随。
type Poller struct {
	serverURL atomic.Value // string，服务端地址，可被下发的 server_url 热更新
	store     *rules.Store
	proxy     *Proxy              // 代理实例，用于切换管控模式
	exec      *Executor           // 命令执行器（可为 nil，仅同步规则）
	tracker   *VisitTracker       // 访问网址记录器（可为 nil）
	procMon   *ProcessMonitor     // 进程监控器（可为 nil）
	blacklist *procBlacklist      // 进程黑名单（可为 nil）
	screen    *ScreenMonitor      // 远程桌面图像监测（可为 nil）
	restrict  *RestrictionManager // 机房常用封禁策略（可为 nil）
	input     *InputClient        // 远程桌面控制输入（可为 nil）
	status    *ClientStatus       // 异常状态上报器（可为 nil）
	client    *http.Client
	interval  time.Duration // 短轮询兜底间隔
	clientID  string        // 本机机器 ID
	machineNm string        // 本机计算机名，随轮询上报给服务端
	macs      []string      // 本机网卡 MAC，随轮询上报（服务端据此远程开机）
}

// NewPoller 创建轮询器。serverURL 可被服务端下发的 server_url 覆盖。
func NewPoller(serverURL string, store *rules.Store, interval time.Duration, clientID string, proxy *Proxy, exec *Executor, tracker *VisitTracker, procMon *ProcessMonitor, bl *procBlacklist, screen *ScreenMonitor, restrict *RestrictionManager, input *InputClient, status *ClientStatus) *Poller {
	p := &Poller{
		store:     store,
		proxy:     proxy,
		exec:      exec,
		tracker:   tracker,
		procMon:   procMon,
		blacklist: bl,
		screen:    screen,
		restrict:  restrict,
		input:     input,
		status:    status,
		client:    &http.Client{Transport: newTransport()},
		interval:  interval,
		clientID:  clientID,
		machineNm: machineName(),
		macs:      machineMACs(),
	}
	p.serverURL.Store(serverURL)
	return p
}

// newTransport 构造长轮询友好的连接池参数。
// IdleConnTimeout 要大于服务端长轮询挂起上限，否则长连接刚挂起就被本地池回收。
func newTransport() *http.Transport {
	return &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       2 * time.Minute,
		ResponseHeaderTimeout: requestTimeout,
		ExpectContinueTimeout: 1 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ForceAttemptHTTP2:     false, // 长轮询不需要 HTTP/2 多路复用，关掉避免部分网络设备异常
	}
}

// ServerURL 返回当前使用的服务端地址。
func (p *Poller) ServerURL() string { return p.serverURL.Load().(string) }

// Run 同步循环直到进程退出（阻塞，建议放 goroutine）。
func (p *Poller) Run() {
	// 启动立即拉一次，尽早拿到规则
	_, _ = p.pollOnce(false)
	fail := 0
	connected := false // 上一次请求是否成功，用于记录"连上/断开"状态变化
	for {
		waited, err := p.pollOnce(true)
		switch {
		case err != nil:
			// 失败：指数退避重连，避免固定间隔造成的"要么太慢要么太频繁"
			fail++
			if connected {
				connected = false
				log.Printf("[客户端] 与服务端 %s 连接已断开", p.ServerURL())
			}
			d := backoff(fail)
			if fail == reconnectHint {
				log.Printf("[客户端] 与服务端 %s 失去联系，将每 %v 自动重试；期间沿用本地规则", p.ServerURL(), d)
			} else {
				log.Printf("[客户端] 同步失败（第 %d 次）: %v，%v 后重试", fail, err, d)
			}
			time.Sleep(d)
		case waited:
			fail = 0 // 长轮询正常返回，立即重新挂起
			if !connected {
				connected = true
				log.Printf("[客户端] 已连接服务端 %s，长轮询正常（规则 v%d）", p.ServerURL(), p.store.Version())
			}
		default:
			// 服务端不支持长轮询（秒回 304）：短轮询兜底
			fail++
			if !connected {
				connected = true
				log.Printf("[客户端] 已连接服务端 %s（服务端不支持长轮询，改为短轮询）", p.ServerURL())
			}
			time.Sleep(p.interval)
		}
	}
}

// backoff 返回第 n 次连续失败后的等待时长（1s 起，翻倍，封顶 maxBackoff）。
func backoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	d := time.Second
	for i := 1; i < n && d < maxBackoff; i++ {
		d *= 2
	}
	if d > maxBackoff {
		d = maxBackoff
	}
	return d
}

// pollOnce 执行一次拉取。wait=true 时请求长轮询。
// 返回 (是否发生了长轮询等待, 错误)；err 非 nil 表示本轮失败、需要退避重试。
func (p *Poller) pollOnce(wait bool) (bool, error) {
	localVer := p.store.Version()
	// id 标识本机，name 上报计算机名（教师端列表展示，便于识别机器），
	// mac 上报网卡 MAC（服务端据此发送 Wake-on-LAN 魔术包实现远程开机）
	u := p.ServerURL() + "/api/rules?version=" + itoa64(localVer) +
		"&id=" + url.QueryEscape(p.clientID) +
		"&name=" + url.QueryEscape(p.machineNm) +
		"&cv=" + url.QueryEscape(version.Version)
	if len(p.macs) > 0 {
		u += "&mac=" + url.QueryEscape(strings.Join(p.macs, ","))
	}
	if wait {
		// 始终尝试长轮询：服务端版本一致时挂住连接，规则/模式/地址
		// 任一变更立即返回；挂起期间服务端会周期性回写保活，链路不会被掐断。
		u += "&wait=1"
	}

	ctx, cancel := context.WithTimeout(context.Background(), requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, err
	}
	start := time.Now()
	resp, err := p.client.Do(req)
	if err != nil {
		// 半开连接等 TCP 层异常都会落到这里；统一视为本轮失败并退避重连。
		return false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		// 304 且耗时较长 = 长轮询正常超时，立即下一轮；秒回 = 服务端不支持 wait，退回短轮询
		if wait {
			return time.Since(start) > 5*time.Second, nil
		}
		return false, nil
	}
	if resp.StatusCode != http.StatusOK {
		// 4xx/5xx 视为失败，走退避重试（鉴权类错误靠重试无法自愈，但 30 秒一次可接受）
		return false, errors.New(resp.Status)
	}

	var payload struct {
		Version           int64         `json:"version"`
		Rules             []string      `json:"rules"`
		RuleMode          string        `json:"rule_mode"`
		Mode              string        `json:"mode"`
		ServerURL         string        `json:"server_url"`
		Commands          []execCommand `json:"commands"`
		ProcessBlacklist  []string      `json:"process_blacklist"`
		ProcessMode       string        `json:"process_mode"`
		ProcessSystem     []string      `json:"process_system_list"`
		ClientLatest      *clientLatest `json:"client_latest"`
		ScreenWatch       bool          `json:"screen_watch"`
		ScreenInterval    int           `json:"screen_interval"`
		ScreenRealtime    bool          `json:"screen_realtime"`
		ScreenQuality     string        `json:"screen_quality"`
		Restrictions      []string      `json:"restrictions"`
		URLIgnoreKeywords []string      `json:"url_ignore_keywords"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return false, err
	}

	// 服务端地址迁移：持久化并切换（本轮请求结束后生效）
	if payload.ServerURL != "" && payload.ServerURL != p.ServerURL() {
		if err := saveServerURL(payload.ServerURL); err != nil {
			log.Printf("[客户端] 保存新服务端地址失败: %v", err)
		}
		log.Printf("[客户端] 服务端地址变更为 %s，后续同步切换", payload.ServerURL)
		p.serverURL.Store(payload.ServerURL)
		if p.exec != nil {
			p.exec.SetServerURL(payload.ServerURL)
		}
		if p.tracker != nil {
			p.tracker.SetServerURL(payload.ServerURL)
		}
		if p.procMon != nil {
			p.procMon.SetServerURL(payload.ServerURL)
		}
		if p.screen != nil {
			p.screen.SetServerURL(payload.ServerURL)
		}
		if p.input != nil {
			p.input.SetServerURL(payload.ServerURL)
		}
		if p.status != nil {
			p.status.SetServerURL(payload.ServerURL)
		}
	}

	// 不监控网址关键字：随载荷热更新，命中关键字的页面网址不记录/立即清除
	if p.tracker != nil {
		p.tracker.SetIgnoreKeywords(payload.URLIgnoreKeywords)
	}

	// 进程名单（黑名单 / 白名单 + 系统进程列表）：随载荷热更新，客户端 2 秒内生效
	if p.blacklist != nil {
		p.blacklist.Set(payload.ProcessBlacklist, payload.ProcessMode, payload.ProcessSystem)
	}

	// 客户端自动升级：服务端版本较新时下载并热替换
	if payload.ClientLatest != nil {
		checkForUpgrade(payload.ClientLatest, p.ServerURL())
	}

	// 远程桌面图像监测：管理页正在查看本机时开始抓屏，离开后自动停止
	if p.screen != nil {
		p.screen.SetWatch(payload.ScreenWatch, payload.ScreenInterval, payload.ScreenRealtime, payload.ScreenQuality)
	}

	// 机房常用封禁：注册表 / 防火墙策略随载荷热更新
	if p.restrict != nil && payload.Restrictions != nil {
		p.restrict.Set(payload.Restrictions)
	}

	// 教师下发的远程命令：交给执行器串行执行，不阻塞轮询
	if len(payload.Commands) > 0 && p.exec != nil {
		p.exec.Enqueue(payload.Commands)
	}

	// 学生机单独管控模式
	if payload.Mode != "" {
		switch payload.Mode {
		case modeBlockAll:
			p.proxy.SetMode(modeBlockAll)
		case modeAllowAll:
			p.proxy.SetMode(modeAllowAll)
		default:
			p.proxy.SetMode(modeDefault)
		}
	}

	newRules := make([]rules.Rule, 0, len(payload.Rules))
	for _, line := range payload.Rules {
		newRules = append(newRules, rules.NewRule(line))
	}
	// 开放模式（全部放行）：客户端清空两份名单，任何网址都不拦截。
	if payload.RuleMode == "open" {
		newRules = nil
	}
	p.store.Replace(newRules, payload.RuleMode, payload.Version)
	if payload.Version != localVer {
		log.Printf("[客户端] 规则已更新至 v%d，共 %d 条，名单模式 %s，管控模式 %s", payload.Version, len(newRules), payload.RuleMode, payload.Mode)
	}
	// 长轮询收到响应后立即重新发起，继续等待下一次变更（保持实时性）
	return wait, nil
}

// serverURLFile 保存服务端地址（可执行文件同目录 server.url），
// 客户端重启时优先使用，实现"服务端下发地址"的持久化。
func serverURLFile() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(exe), "server.url"), nil
}

// saveServerURL 把下发的服务端地址写入 server.url。
func saveServerURL(u string) error {
	f, err := serverURLFile()
	if err != nil {
		return err
	}
	return os.WriteFile(f, []byte(u), 0644)
}

// loadSavedServerURL 读取之前持久化的服务端地址；无则返回空串。
func loadSavedServerURL() string {
	f, err := serverURLFile()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(f)
	if err != nil {
		return ""
	}
	s := trimSpaceBytes(data)
	if len(s) >= 8 && (s[0] == 'h') { // 简单校验 http 开头
		return string(s)
	}
	return ""
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [21]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
