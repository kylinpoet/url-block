package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"log"
	"net/http"
	"net/url"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// 本文件实现"远程桌面图像监测"的客户端部分：
//   - 用 GDI 直接抓屏：CreateDIBSection 一次分配像素缓冲，BitBlt 直接写入（免去 GetDIBits 二次拷贝）；
//   - 抓屏结果在内存里完成 BGRA→RGBA、2× 均值降采样（或最近邻缩放）后编码为 JPEG（质量 50）；
//   - 复用 DC / DIB / 像素缓冲 / JPEG 缓冲，单帧耗时约 15~35ms；
//   - 仅当管理页正在监测本机时才抓屏上传（screen_watch），默认每 5 秒一帧，可被服务端热更新。

const (
	screenMaxWidth = 1280 // 默认画面最大宽度（高清档位）
	screenJPEGQual = 60   // 默认 JPEG 质量（高清档位）
	srcCopy        = 0x00CC0020
	dibRGBColors   = 0
	screenSMWidth  = 0
	screenSMHeight = 1
)

// screenQualityPreset 是画质档位对应的抓屏参数（宽度上限与 JPEG 质量）。
type screenQualityPreset struct {
	Width   int
	Quality int
}

// screenQualityPresets 与 README / 管理页的档位名称一一对应，默认高清（hd）。
// 高清 1280 宽 / Q60（1080p 屏幕约为原画面的 2/3 分辨率），超清为原分辨率 1920 宽 / Q72。
var screenQualityPresets = map[string]screenQualityPreset{
	"smooth": {Width: 640, Quality: 35},  // 流畅：小画面、低质量，带宽最低
	"sd":     {Width: 960, Quality: 45},  // 标清
	"hd":     {Width: 1280, Quality: 60}, // 高清（默认，远程控制推荐）
	"uhd":    {Width: 1920, Quality: 72}, // 超清：原分辨率，文字最清晰，带宽最高
}

// qualityPreset 返回画质档位参数，未知档位按高清处理。
func qualityPreset(name string) screenQualityPreset {
	if p, ok := screenQualityPresets[name]; ok {
		return p
	}
	return screenQualityPresets["hd"]
}

var (
	gdi32DLL               = syscall.NewLazyDLL("gdi32.dll")
	procGetDC              = user32DLL.NewProc("GetDC")
	procReleaseDC          = user32DLL.NewProc("ReleaseDC")
	procGetSystemMetrics   = user32DLL.NewProc("GetSystemMetrics")
	procCreateCompatibleDC = gdi32DLL.NewProc("CreateCompatibleDC")
	procDeleteDC           = gdi32DLL.NewProc("DeleteDC")
	procCreateDIBSection   = gdi32DLL.NewProc("CreateDIBSection")
	procSelectObject       = gdi32DLL.NewProc("SelectObject")
	procDeleteObject       = gdi32DLL.NewProc("DeleteObject")
	procBitBlt             = gdi32DLL.NewProc("BitBlt")
)

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [3]uint32
}

// screenCapturer 持有抓屏用的 GDI 资源与可复用缓冲。
type screenCapturer struct {
	hdcScreen uintptr
	hdcMem    uintptr
	hbm       uintptr
	oldObj    uintptr
	bits      unsafe.Pointer
	w, h      int
	rgba      []byte
	jpg       bytes.Buffer
}

// newScreenCapturer 初始化抓屏资源（主显示器）。
func newScreenCapturer() (*screenCapturer, error) {
	hdcScreen, _, _ := procGetDC.Call(0)
	if hdcScreen == 0 {
		return nil, fmt.Errorf("GetDC 失败")
	}
	c := &screenCapturer{hdcScreen: hdcScreen}
	if err := c.initBitmap(); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// initBitmap 按当前主屏分辨率创建内存 DC 与 32 位顶朝下 DIB。
func (c *screenCapturer) initBitmap() error {
	w, _, _ := procGetSystemMetrics.Call(screenSMWidth)
	h, _, _ := procGetSystemMetrics.Call(screenSMHeight)
	if int(w) <= 0 || int(h) <= 0 {
		return fmt.Errorf("无法获取屏幕分辨率")
	}
	hdcMem, _, _ := procCreateCompatibleDC.Call(c.hdcScreen)
	if hdcMem == 0 {
		return fmt.Errorf("CreateCompatibleDC 失败")
	}
	bi := bitmapInfo{Header: bitmapInfoHeader{
		Size:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		Width:       int32(w),
		Height:      -int32(h), // 负数 = 顶朝下，像素行序与屏幕一致
		Planes:      1,
		BitCount:    32,
		Compression: 0, // BI_RGB
	}}
	var bits unsafe.Pointer
	hbm, _, _ := procCreateDIBSection.Call(c.hdcScreen, uintptr(unsafe.Pointer(&bi)), dibRGBColors,
		uintptr(unsafe.Pointer(&bits)), 0, 0)
	if hbm == 0 || bits == nil {
		procDeleteDC.Call(hdcMem)
		return fmt.Errorf("CreateDIBSection 失败")
	}
	old, _, _ := procSelectObject.Call(hdcMem, hbm)
	c.hdcMem, c.hbm, c.oldObj, c.bits = hdcMem, hbm, old, bits
	c.w, c.h = int(w), int(h)
	return nil
}

// Close 释放 GDI 资源。
func (c *screenCapturer) Close() {
	if c == nil {
		return
	}
	if c.hdcMem != 0 && c.hbm != 0 {
		procSelectObject.Call(c.hdcMem, c.oldObj)
	}
	if c.hbm != 0 {
		procDeleteObject.Call(c.hbm)
	}
	if c.hdcMem != 0 {
		procDeleteDC.Call(c.hdcMem)
	}
	if c.hdcScreen != 0 {
		procReleaseDC.Call(0, c.hdcScreen)
	}
	c.hdcScreen, c.hdcMem, c.hbm, c.bits = 0, 0, 0, nil
}

// captureJPEG 抓取当前屏幕并返回 JPEG 字节。
func (c *screenCapturer) captureJPEG(maxWidth, quality int) ([]byte, error) {
	// 分辨率变化（切换显示模式/投屏）时重建位图
	w, _, _ := procGetSystemMetrics.Call(screenSMWidth)
	h, _, _ := procGetSystemMetrics.Call(screenSMHeight)
	if int(w) != c.w || int(h) != c.h {
		c.Close()
		hdcScreen, _, _ := procGetDC.Call(0)
		if hdcScreen == 0 {
			return nil, fmt.Errorf("GetDC 失败")
		}
		c.hdcScreen = hdcScreen
		if err := c.initBitmap(); err != nil {
			return nil, err
		}
	}
	ok, _, _ := procBitBlt.Call(c.hdcMem, 0, 0, uintptr(c.w), uintptr(c.h), c.hdcScreen, 0, 0, srcCopy)
	if ok == 0 {
		return nil, fmt.Errorf("BitBlt 失败（可能处于锁屏或安全桌面）")
	}

	src := unsafe.Slice((*byte)(c.bits), c.w*c.h*4) // BGRA，顶朝下
	tw, th := scaledSize(c.w, c.h, maxWidth)
	need := tw * th * 4
	if len(c.rgba) < need {
		c.rgba = make([]byte, need)
	}
	dst := c.rgba[:need]

	if tw == c.w && th == c.h {
		// 原尺寸：直接 BGRA→RGBA
		n := c.w * c.h
		for i := 0; i < n; i++ {
			j := i * 4
			dst[j] = src[j+2]
			dst[j+1] = src[j+1]
			dst[j+2] = src[j]
			dst[j+3] = 255
		}
	} else {
		// 按画质档位的目标宽度做面积平均降采样（旧实现固定按 2×2 缩小，
		// 导致四档画质在 1080p 屏幕上分辨率完全相同，切换看上去没效果）
		downsampleBGRA(dst, src, c.w, c.h, tw, th)
	}

	img := &image.RGBA{Pix: dst, Stride: tw * 4, Rect: image.Rect(0, 0, tw, th)}
	c.jpg.Reset()
	if err := jpeg.Encode(&c.jpg, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	out := make([]byte, c.jpg.Len())
	copy(out, c.jpg.Bytes())
	return out, nil
}

// scaledSize 按最大宽度计算降采样后的目标尺寸（等比缩放，宽度不超过 maxWidth）。
func scaledSize(w, h, maxWidth int) (int, int) {
	if maxWidth <= 0 || w <= maxWidth {
		return w, h
	}
	tw := maxWidth
	th := h * maxWidth / w
	if th < 1 {
		th = 1
	}
	return tw, th
}

// downsampleBGRA 把 w×h 的 BGRA 源图按面积平均缩放到 tw×th 的 RGBA 目标图。
// 目标像素 (x,y) 取源图上对应矩形区域内所有像素的 RGB 平均值，
// 支持任意缩放比例（如 1920→1024、1920→800、1920→640）。
func downsampleBGRA(dst, src []byte, w, h, tw, th int) {
	x0s := make([]int, tw)
	x1s := make([]int, tw)
	for x := 0; x < tw; x++ {
		a := x * w / tw
		b := (x + 1) * w / tw
		if b <= a {
			b = a + 1
		}
		if b > w {
			b = w
		}
		x0s[x], x1s[x] = a, b
	}
	for y := 0; y < th; y++ {
		sy0 := y * h / th
		sy1 := (y + 1) * h / th
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > h {
			sy1 = h
		}
		do := y * tw * 4
		for x := 0; x < tw; x++ {
			var r, g, b, n uint32
			for sy := sy0; sy < sy1; sy++ {
				row := sy * w * 4
				for sx := x0s[x]; sx < x1s[x]; sx++ {
					s := row + sx*4
					r += uint32(src[s+2])
					g += uint32(src[s+1])
					b += uint32(src[s])
					n++
				}
			}
			d := do + x*4
			if n > 0 {
				dst[d] = byte((r + n/2) / n)
				dst[d+1] = byte((g + n/2) / n)
				dst[d+2] = byte((b + n/2) / n)
			}
			dst[d+3] = 255
		}
	}
}

// ScreenMonitor 按服务端下发的订阅状态抓屏并上传。
// 普通监测：按刷新间隔（默认 5 秒）抓一帧；远程控制实时模式：取消间隔连续抓屏上传（约 10~15 帧/秒）。
type ScreenMonitor struct {
	serverURL atomic.Value // string
	clientID  string
	client    *http.Client
	watch     atomic.Bool
	realtime  atomic.Bool
	interval  atomic.Int64 // 刷新间隔（秒，非实时模式）
	quality   atomic.Value // string：画质档位 smooth/sd/hd/uhd
	paramKey  atomic.Value // string：最近一次生效的"画质|实时"组合（变化时记日志）
	status    *ClientStatus
	lastErr   time.Time
	lastLog   string
}

// NewScreenMonitor 创建屏幕监测器。
func NewScreenMonitor(serverURL, clientID string) *ScreenMonitor {
	m := &ScreenMonitor{
		clientID: clientID,
		client:   &http.Client{Timeout: 15 * time.Second},
	}
	m.serverURL.Store(serverURL)
	m.interval.Store(screenDefaultIntervalSeconds)
	m.quality.Store("hd")
	return m
}

// SetStatus 关联客户端状态上报器（可为 nil）。
func (m *ScreenMonitor) SetStatus(s *ClientStatus) { m.status = s }

const screenDefaultIntervalSeconds = 5

// SetServerURL 更新服务端地址。
func (m *ScreenMonitor) SetServerURL(u string) {
	if u != "" {
		m.serverURL.Store(u)
	}
}

// SetWatch 由轮询器根据服务端载荷调用：开关监测、更新刷新间隔、实时模式与画质。
func (m *ScreenMonitor) SetWatch(on bool, interval int, realtime bool, quality string) {
	if interval < 2 || interval > 60 {
		interval = screenDefaultIntervalSeconds
	}
	if _, ok := screenQualityPresets[quality]; !ok {
		quality = "hd"
	}
	m.interval.Store(int64(interval))
	m.realtime.Store(on && realtime)
	m.quality.Store(quality)
	old := m.watch.Swap(on)
	if old != on {
		if on {
			mode := fmt.Sprintf("每 %d 秒一帧", interval)
			if realtime {
				mode = "实时模式"
			}
			log.Printf("[客户端] 管理端开始监测本机屏幕（%s，画质 %s）", mode, quality)
		} else {
			log.Printf("[客户端] 管理端已停止监测本机屏幕")
		}
	}
	m.noteParams()
}

// applyServerState 根据上传接口返回的状态同步实时/画质/间隔（兜底，比载荷更快生效）。
func (m *ScreenMonitor) applyServerState(watch, realtime bool, interval int, quality string) {
	if !watch {
		if m.watch.Swap(false) {
			log.Printf("[客户端] 管理端已停止监测本机屏幕")
		}
		return
	}
	if interval >= 2 && interval <= 60 {
		m.interval.Store(int64(interval))
	}
	m.realtime.Store(realtime)
	if _, ok := screenQualityPresets[quality]; ok {
		m.quality.Store(quality)
	}
	m.noteParams()
}

// noteParams 在画质/实时模式变化时写一条日志，便于确认管理页切换已生效。
func (m *ScreenMonitor) noteParams() {
	q, _ := m.quality.Load().(string)
	rt := m.realtime.Load()
	key := fmt.Sprintf("%s|%v", q, rt)
	if old, _ := m.paramKey.Load().(string); old == key {
		return
	}
	m.paramKey.Store(key)
	if !m.watch.Load() {
		return
	}
	p := qualityPreset(q)
	mode := "普通监测"
	if rt {
		mode = "实时模式"
	}
	log.Printf("[客户端] 画面参数生效：%s，画质 %s（宽 %d，JPEG %d）", mode, q, p.Width, p.Quality)
}

// Run 抓屏上传循环（阻塞，建议放 goroutine）。
func (m *ScreenMonitor) Run() {
	var cap *screenCapturer
	defer func() {
		if cap != nil {
			cap.Close()
		}
	}()
	var last time.Time
	for {
		if !m.watch.Load() {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		rt := m.realtime.Load()
		iv := int(m.interval.Load())
		if iv < 2 {
			iv = screenDefaultIntervalSeconds
		}
		// 实时模式：两帧之间只留最小间隔（约 15 帧/秒上限），不再等待刷新间隔
		minGap := time.Duration(iv) * time.Second
		poll := 150 * time.Millisecond
		if rt {
			minGap = 60 * time.Millisecond
			poll = 40 * time.Millisecond
		}
		if !last.IsZero() && time.Since(last) < minGap {
			time.Sleep(poll)
			continue
		}
		last = time.Now()
		if cap == nil {
			c, err := newScreenCapturer()
			if err != nil {
				m.logErr("init", "初始化抓屏失败: %v", err)
				time.Sleep(time.Second)
				continue
			}
			cap = c
		}
		qname, _ := m.quality.Load().(string)
		preset := qualityPreset(qname)
		data, err := cap.captureJPEG(preset.Width, preset.Quality)
		if err != nil {
			m.logErr("capture", "抓屏失败: %v", err)
			if m.status != nil {
				m.status.SetCapture(captureFailReason())
			}
			time.Sleep(time.Second)
			continue
		}
		if m.status != nil {
			m.status.SetCapture("")
		}
		if !m.upload(data) {
			time.Sleep(500 * time.Millisecond)
		}
	}
}

// upload 上传一帧截图；服务端返回 watch=false 时停止抓屏，并同步实时/画质状态。
func (m *ScreenMonitor) upload(data []byte) bool {
	base, _ := m.serverURL.Load().(string)
	if base == "" {
		return true
	}
	u := base + "/api/client/screen?id=" + url.QueryEscape(m.clientID)
	resp, err := m.client.Post(u, "image/jpeg", bytes.NewReader(data))
	if err != nil {
		m.logErr("upload", "上传截图失败: %v", err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		m.logErr("upload", "上传截图返回 HTTP %d", resp.StatusCode)
		return false
	}
	var res struct {
		Watch    bool   `json:"watch"`
		Realtime bool   `json:"realtime"`
		Interval int    `json:"interval"`
		Quality  string `json:"quality"`
	}
	if json.NewDecoder(resp.Body).Decode(&res) == nil {
		m.applyServerState(res.Watch, res.Realtime, res.Interval, res.Quality)
	}
	return true
}

// logErr 限制同一类错误日志的频率（30 秒一条），避免断网时刷屏。
func (m *ScreenMonitor) logErr(kind, format string, args ...any) {
	if m.lastLog == kind && time.Since(m.lastErr) < 30*time.Second {
		return
	}
	m.lastLog = kind
	m.lastErr = time.Now()
	log.Printf("[客户端] 屏幕监测："+format, args...)
}
