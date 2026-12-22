package server

import (
	"encoding/base64"
	"io"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 本文件实现"远程桌面图像监测"的服务端部分：
//   - 管理页开始监测某些学生机时调用 POST /api/screen/watch（带刷新间隔，默认 5 秒）；
//   - 服务端记录被监测的机器（TTL 25 秒，管理页每 3 秒续期），
//     在规则载荷里下发 screen_watch / screen_interval，客户端据此开始/停止抓屏；
//   - 客户端把抓到的 JPEG 上传到 POST /api/client/screen?id=...（免鉴权）；
//   - 管理页通过 GET /api/screens?ids=a,b,c 一次性取回多台机器的最新画面（base64 JPEG）。

const (
	// screenWatchTTL 是监测订阅的有效期：管理页每 3 秒续期一次，超时自动停止抓屏。
	screenWatchTTL = 25 * time.Second
	// screenDefaultInterval 是默认刷新间隔（秒）。
	screenDefaultInterval = 5
	// screenMinInterval / screenMaxInterval 是刷新间隔范围（秒）。
	screenMinInterval = 2
	screenMaxInterval = 60
	// screenMaxFrame 是单张截图的大小上限（字节）。
	screenMaxFrame = 2 << 20
)

// screenFrame 是一台学生机最近一帧桌面截图。
type screenFrame struct {
	Data    []byte
	Updated time.Time
	Seq     int64
}

// watchEntry 是一台被监测学生机的订阅状态。
type watchEntry struct {
	exp      time.Time // 订阅到期时间
	realtime bool      // 是否处于远程控制实时模式（取消刷新间隔，连续抓屏上传）
	quality  string    // 画面质量档位：smooth / sd / hd / uhd（默认 hd）
}

// 画面质量档位（与客户端 screen_windows.go 中的预设一一对应）。
const (
	ScreenQualitySmooth = "smooth" // 流畅
	ScreenQualitySD     = "sd"     // 标清
	ScreenQualityHD     = "hd"     // 高清（默认）
	ScreenQualityUHD    = "uhd"    // 超清
)

// cleanScreenQuality 归一化画质档位，非法值回落到默认高清。
func cleanScreenQuality(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case ScreenQualitySmooth:
		return ScreenQualitySmooth
	case ScreenQualitySD:
		return ScreenQualitySD
	case ScreenQualityUHD:
		return ScreenQualityUHD
	}
	return ScreenQualityHD
}

// ScreenRegistry 保存各学生机的最新桌面截图与监测订阅。
type ScreenRegistry struct {
	mu       sync.Mutex
	frames   map[string]*screenFrame
	watch    map[string]*watchEntry   // 机器 ID -> 订阅状态
	status   map[string]*clientStatus // 机器 ID -> 客户端上报的异常状态/权限级别
	interval int                      // 当前监测刷新间隔（秒，非实时模式使用）
	seq      int64
}

// clientStatusTTL 是输入/抓屏异常状态的有效期：客户端异常期间每 3 秒重发一次。
const clientStatusTTL = 15 * time.Second

// clientStatus 是客户端上报的输入/抓屏状态与权限级别。
type clientStatus struct {
	Input    string    // "" 正常；uipi / secure_desktop / denied
	Window   string    // 输入被拦截时的前台窗口描述
	Capture  string    // "" 正常；capture / secure_desktop
	Elevated *bool     // 客户端是否以管理员身份运行
	Updated  time.Time // 最近一次上报时间
}

// NewScreenRegistry 创建屏幕监测注册表。
func NewScreenRegistry() *ScreenRegistry {
	return &ScreenRegistry{
		frames:   make(map[string]*screenFrame),
		watch:    make(map[string]*watchEntry),
		status:   make(map[string]*clientStatus),
		interval: screenDefaultInterval,
	}
}

// SetWatch 续期/新增被监测的机器，并设置刷新间隔（秒）。
// 已有订阅的实时标志与画质保持不变（管理页心跳续期不会打断远程控制）。
func (r *ScreenRegistry) SetWatch(ids []string, interval int) int {
	if interval < screenMinInterval || interval > screenMaxInterval {
		interval = screenDefaultInterval
	}
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.interval = interval
	exp := now.Add(screenWatchTTL)
	for _, id := range ids {
		if !safeClientID(id) {
			continue
		}
		if e, ok := r.watch[id]; ok && now.Before(e.exp) {
			e.exp = exp
			continue
		}
		r.watch[id] = &watchEntry{exp: exp, quality: ScreenQualityHD}
		delete(r.status, id) // 新一轮监测：清掉上一轮遗留的异常提示
	}
	return len(r.watch)
}

// StopWatch 取消监测；ids 为空表示停止全部。
func (r *ScreenRegistry) StopWatch(ids []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(ids) == 0 {
		r.watch = make(map[string]*watchEntry)
		return
	}
	for _, id := range ids {
		delete(r.watch, id)
	}
}

// Expire 清理过期的监测订阅，返回是否有机器被移除。
func (r *ScreenRegistry) Expire() bool {
	now := time.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	for id, e := range r.watch {
		if now.After(e.exp) {
			delete(r.watch, id)
			changed = true
		}
	}
	return changed
}

// WatchState 返回某台机器当前是否被监测、刷新间隔（秒）、是否实时模式及画质档位。
func (r *ScreenRegistry) WatchState(id string) (watching bool, interval int, realtime bool, quality string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.watch[id]
	if !ok || time.Now().After(e.exp) {
		return false, r.interval, false, ScreenQualityHD
	}
	return true, r.interval, e.realtime, e.quality
}

// SetControl 切换某台学生机的远程控制实时模式并设置画质。
// 返回 false 表示该机当前未被监测（不能开启实时控制）。
func (r *ScreenRegistry) SetControl(id string, active bool, quality string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.watch[id]
	if !ok || time.Now().After(e.exp) {
		return false
	}
	// 控制会话开关时清掉上一轮遗留的输入/抓屏异常提示（权限级别保留）
	if st, ok := r.status[id]; ok {
		st.Input, st.Window, st.Capture = "", "", ""
	}
	if !active {
		e.realtime = false
		e.quality = ScreenQualityHD
		return true
	}
	e.realtime = true
	e.quality = cleanScreenQuality(quality)
	return true
}

// SetClientStatus 保存客户端上报的输入/抓屏状态与权限级别（免鉴权接口调用）。
func (r *ScreenRegistry) SetClientStatus(id, input, window, capture string, elevated *bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.status[id]
	if !ok {
		st = &clientStatus{}
		r.status[id] = st
	}
	st.Input, st.Window, st.Capture = input, window, capture
	if elevated != nil {
		st.Elevated = elevated
	}
	st.Updated = time.Now()
}

// attachStatusLocked 把客户端状态附到返回项（调用方已持锁）。
// 权限级别保留最近一次上报值；输入/抓屏异常超过 clientStatusTTL 未续报则视为已恢复。
func (r *ScreenRegistry) attachStatusLocked(item *ScreenItem, id string, now time.Time) {
	st, ok := r.status[id]
	if !ok {
		return
	}
	item.ClientElevated = st.Elevated
	if now.Sub(st.Updated) <= clientStatusTTL {
		item.InputError = st.Input
		item.InputWindow = st.Window
		item.CaptureError = st.Capture
	}
}

// Put 保存一帧截图（校验 JPEG 头），返回帧序号。
func (r *ScreenRegistry) Put(id string, data []byte) int64 {
	if len(data) < 4 || len(data) > screenMaxFrame || data[0] != 0xFF || data[1] != 0xD8 {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	cp := make([]byte, len(data))
	copy(cp, data)
	r.frames[id] = &screenFrame{Data: cp, Updated: time.Now(), Seq: r.seq}
	return r.seq
}

// DropHost 删除某台学生机的截图（学生机被删除记录时调用）。
func (r *ScreenRegistry) DropHost(id string) {
	r.mu.Lock()
	delete(r.frames, id)
	delete(r.watch, id)
	delete(r.status, id)
	r.mu.Unlock()
}

// ScreenItem 是返回给管理页的一台学生机画面。
type ScreenItem struct {
	ID       string `json:"id"`
	Seq      int64  `json:"seq"`
	Updated  string `json:"updated,omitempty"`
	Size     int    `json:"size"`
	Image    string `json:"image,omitempty"` // base64 JPEG
	Watching bool   `json:"watching"`
	// 客户端上报的状态：远程控制输入/抓屏被系统拦截的原因，以及客户端是否管理员运行。
	InputError     string `json:"input_error,omitempty"`     // uipi / secure_desktop / denied
	InputWindow    string `json:"input_window,omitempty"`    // 输入被拦截时的前台窗口
	CaptureError   string `json:"capture_error,omitempty"`   // capture / secure_desktop
	ClientElevated *bool  `json:"client_elevated,omitempty"` // 客户端是否以管理员身份运行
}

// Get 取指定机器的最新画面（只返回有画面的机器）。
func (r *ScreenRegistry) Get(ids []string) []ScreenItem {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	out := make([]ScreenItem, 0, len(ids))
	for _, id := range ids {
		if !safeClientID(id) {
			continue
		}
		e, ok := r.watch[id]
		watching := ok && now.Before(e.exp)
		f, hasFrame := r.frames[id]
		if !hasFrame {
			item := ScreenItem{ID: id, Watching: watching}
			r.attachStatusLocked(&item, id, now)
			out = append(out, item)
			continue
		}
		item := ScreenItem{
			ID:       id,
			Seq:      f.Seq,
			Size:     len(f.Data),
			Image:    base64.StdEncoding.EncodeToString(f.Data),
			Watching: watching,
		}
		if !f.Updated.IsZero() {
			item.Updated = f.Updated.Format(time.RFC3339)
		}
		r.attachStatusLocked(&item, id, now)
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// ---- 客户端状态上报（远程控制输入被拦截 / 抓屏失败 / 权限级别） ----

// clientStatusRequest 是学生端上报的状态结构。
type clientStatusRequest struct {
	ID       string `json:"id"`
	Input    string `json:"input"`    // "" / uipi / secure_desktop / denied
	Window   string `json:"window"`   // 输入被拦截时的前台窗口描述
	Capture  string `json:"capture"`  // "" / capture / secure_desktop
	Elevated *bool  `json:"elevated"` // 客户端是否以管理员身份运行
}

// cleanInputReason 只接受约定的输入拦截原因，其余视为正常。
func cleanInputReason(s string) string {
	switch s {
	case "uipi", "secure_desktop", "denied":
		return s
	}
	return ""
}

// cleanCaptureReason 只接受约定的抓屏失败原因，其余视为正常。
func cleanCaptureReason(s string) string {
	switch s {
	case "capture", "secure_desktop":
		return s
	}
	return ""
}

// cleanWindowDesc 清洗窗口描述（去控制字符、限长 80 字符）。
func cleanWindowDesc(s string) string {
	rs := []rune(s)
	out := make([]rune, 0, len(rs))
	for _, c := range rs {
		if c < 0x20 || c == 0x7f {
			continue
		}
		out = append(out, c)
		if len(out) >= 80 {
			break
		}
	}
	return strings.TrimSpace(string(out))
}

// handleClientStatus 接收学生端上报的运行状态（免鉴权，学生端无管理密码）。
func (s *Server) handleClientStatus(w http.ResponseWriter, r *http.Request) {
	var req clientStatusRequest
	if err := decodeJSONBody(r, &req); err != nil || !safeClientID(req.ID) {
		http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
		return
	}
	s.screens.SetClientStatus(req.ID, cleanInputReason(req.Input), cleanWindowDesc(req.Window),
		cleanCaptureReason(req.Capture), req.Elevated)
	writeJSON(w, map[string]any{"ok": true})
}

// ---- HTTP 接口 ----

// handleClientScreen 接收学生端上传的桌面截图（免鉴权，学生端无管理密码）。
func (s *Server) handleClientScreen(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if !safeClientID(id) {
		http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, screenMaxFrame+1))
	if err != nil {
		http.Error(w, `{"error":"读取截图失败"}`, http.StatusBadRequest)
		return
	}
	if len(body) > screenMaxFrame {
		http.Error(w, `{"error":"截图过大"}`, http.StatusRequestEntityTooLarge)
		return
	}
	seq := s.screens.Put(id, body)
	if seq == 0 {
		http.Error(w, `{"error":"截图格式无效（需要 JPEG）"}`, http.StatusBadRequest)
		return
	}
	watching, interval, realtime, quality := s.screens.WatchState(id)
	writeJSON(w, map[string]any{
		"ok": true, "seq": seq, "watch": watching, "interval": interval,
		"realtime": realtime, "quality": quality,
	})
}

// controlSessionRequest 是远程控制会话（实时模式 + 画质）的请求体。
type controlSessionRequest struct {
	ID       string `json:"id"`
	Active   bool   `json:"active"`
	Quality  string `json:"quality"`
}

// handleControlSession 开启/关闭某台学生机的远程控制实时模式并设置画面质量。
// 开启实时模式后客户端取消刷新间隔连续抓屏上传，画面接近实时（约 10~15 帧/秒）。
func (s *Server) handleControlSession(w http.ResponseWriter, r *http.Request) {
	var req controlSessionRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if !safeClientID(req.ID) {
		http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
		return
	}
	if !s.screens.SetControl(req.ID, req.Active, req.Quality) {
		http.Error(w, `{"error":"该学生机未处于监测状态，请先开始屏幕监测"}`, http.StatusConflict)
		return
	}
	q := cleanScreenQuality(req.Quality)
	if !req.Active {
		q = ScreenQualityHD
	}
	// 唤醒长轮询，让客户端立即切换到实时模式 / 新画质
	s.notifyChanged()
	writeJSON(w, map[string]any{"ok": true, "realtime": req.Active, "quality": q})
}

// screenWatchRequest 是开始/续期/停止监测的请求体。
type screenWatchRequest struct {
	IDs      []string `json:"ids"`
	Interval int      `json:"interval"`
	Stop     bool     `json:"stop"`
}

// handleScreenWatch 管理页开始监测、续期或停止监测（需鉴权）。
func (s *Server) handleScreenWatch(w http.ResponseWriter, r *http.Request) {
	var req screenWatchRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	var ids []string
	seen := make(map[string]bool)
	for _, id := range req.IDs {
		if safeClientID(id) && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if req.Stop {
		s.screens.StopWatch(ids)
		s.notifyChanged()
		writeJSON(w, map[string]any{"ok": true, "watching": 0})
		return
	}
	if len(ids) == 0 {
		http.Error(w, `{"error":"未选择要监测的学生机"}`, http.StatusBadRequest)
		return
	}
	interval := req.Interval
	if interval < screenMinInterval || interval > screenMaxInterval {
		interval = screenDefaultInterval
	}
	n := s.screens.SetWatch(ids, interval)
	// 唤醒长轮询，让被监测的学生机立即收到 screen_watch=true 开始抓屏
	s.notifyChanged()
	writeJSON(w, map[string]any{"ok": true, "watching": n, "interval": interval})
}

// handleScreens 返回指定学生机的最新画面（需鉴权）。
func (s *Server) handleScreens(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("ids")
	if raw == "" {
		writeJSON(w, map[string]any{"items": []ScreenItem{}})
		return
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 64 {
		parts = parts[:64]
	}
	ids := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			ids = append(ids, p)
		}
	}
	writeJSON(w, map[string]any{"items": s.screens.Get(ids)})
}

// screenJanitor 周期清理过期的监测订阅，并在有机器退出监测时唤醒长轮询，
// 让对应客户端立即收到 screen_watch=false 停止抓屏。
func (s *Server) screenJanitor() {
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		if s.screens.Expire() {
			s.notifyChanged()
		}
	}
}

// screenIntervalSeconds 把秒数格式化为整数文本（供日志/调试使用）。
func screenIntervalSeconds(sec int) string {
	if sec <= 0 {
		sec = screenDefaultInterval
	}
	return strconv.Itoa(sec)
}

var _ = log.Printf
