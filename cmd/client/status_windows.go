package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// 本文件实现"客户端运行状态上报"：
//   - 采集远程控制输入被系统拦截的原因（UIPI / UAC 安全桌面）、抓屏失败原因；
//   - 上报当前客户端是否以管理员身份运行；
//   - 状态变化或异常持续期间定期 POST /api/client/status 给服务端，管理页据此提示。

const (
	tokenQuery                     = 0x0008
	tokenElevation                 = 20
	processQueryLimitedInformation = 0x1000
	desktopReadObjects             = 0x0001
	uoiName                        = 2
	errorAccessDenied              = 5
)

var (
	procOpenProcessToken          = advapi32DLL.NewProc("OpenProcessToken")
	procGetTokenInformation       = advapi32DLL.NewProc("GetTokenInformation")
	procGetForegroundWindow       = user32DLL.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId  = user32DLL.NewProc("GetWindowThreadProcessId")
	procOpenInputDesktop          = user32DLL.NewProc("OpenInputDesktop")
	procGetUserObjectInformationW = user32DLL.NewProc("GetUserObjectInformationW")
	procCloseDesktop              = user32DLL.NewProc("CloseDesktop")
	procQueryFullProcessImageName = kernel32DLL.NewProc("QueryFullProcessImageNameW")
)

// isElevated 判断当前进程是否以管理员权限（高完整性级别）运行。
func isElevated() bool {
	var tok uintptr
	r, _, _ := procOpenProcessToken.Call(^uintptr(0), tokenQuery, uintptr(unsafe.Pointer(&tok)))
	if r == 0 {
		return false
	}
	defer procCloseHandle.Call(tok)
	var elev uint32
	var n uint32
	r, _, _ = procGetTokenInformation.Call(tok, tokenElevation,
		uintptr(unsafe.Pointer(&elev)), unsafe.Sizeof(elev), uintptr(unsafe.Pointer(&n)))
	return r != 0 && elev != 0
}

// activeDesktopName 返回当前输入桌面名称（正常为 Default，锁屏/UAC 时为 Winlogon）。
// ok=false 表示打不开输入桌面（多因处于安全桌面或锁屏）。
func activeDesktopName() (name string, ok bool) {
	h, _, _ := procOpenInputDesktop.Call(0, 0, desktopReadObjects)
	if h == 0 {
		return "", false
	}
	defer procCloseDesktop.Call(h)
	buf := make([]uint16, 128)
	var need uint32
	r, _, _ := procGetUserObjectInformationW.Call(h, uoiName,
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))*2, uintptr(unsafe.Pointer(&need)))
	if r == 0 {
		return "", true
	}
	return syscall.UTF16ToString(buf), true
}

// secureDesktopActive 判断当前是否处于锁屏或 UAC 安全桌面。
// 此时任何普通进程都无法抓屏、无法注入输入（即便是管理员进程也不行）。
func secureDesktopActive() bool {
	name, ok := activeDesktopName()
	if !ok {
		return true
	}
	return !strings.EqualFold(name, "Default")
}

// captureFailReason 归类抓屏失败原因，供管理页提示。
func captureFailReason() string {
	if secureDesktopActive() {
		return "secure_desktop"
	}
	return "capture"
}

// processImageName 返回指定 PID 的进程映像文件名（如 regedit.exe），取不到返回空串。
func processImageName(pid uint32) string {
	if pid == 0 {
		return ""
	}
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer procCloseHandle.Call(h)
	buf := make([]uint16, 512)
	n := uint32(len(buf))
	r, _, _ := procQueryFullProcessImageName.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if r == 0 || n == 0 {
		return ""
	}
	return filepath.Base(syscall.UTF16ToString(buf[:n]))
}

// foregroundWindowDesc 描述当前前台窗口："标题（进程名）"，用于排查输入被谁拦截。
func foregroundWindowDesc() string {
	hwnd, _, _ := procGetForegroundWindow.Call()
	if hwnd == 0 {
		return ""
	}
	title := ""
	buf := make([]uint16, 256)
	if n, _, _ := procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf))); n > 0 {
		title = syscall.UTF16ToString(buf[:n])
	}
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	proc := processImageName(pid)
	switch {
	case title != "" && proc != "":
		return truncateRunes(title, 24) + "（" + proc + "）"
	case title != "":
		return truncateRunes(title, 36)
	default:
		return proc
	}
}

// classifyInputBlock 在 SendInput 被拒绝时判定原因：
// 安全桌面/锁屏 → secure_desktop；否则为 UIPI（前台窗口权限更高，如 regedit）。
func classifyInputBlock() (reason, window string) {
	window = foregroundWindowDesc()
	if secureDesktopActive() {
		return "secure_desktop", window
	}
	return "uipi", window
}

func truncateRunes(s string, max int) string {
	rs := []rune(s)
	if len(rs) <= max {
		return s
	}
	return string(rs[:max]) + "…"
}

// ---- 状态上报器 ----

// ClientStatus 汇总客户端当前异常状态，变化时上报服务端，管理页据此提示原因。
type ClientStatus struct {
	serverURL atomic.Value // string
	clientID  string
	client    *http.Client
	elevated  bool

	mu      sync.Mutex
	input   string // "" 正常；uipi / secure_desktop
	window  string // 输入被拦截时的前台窗口描述
	capture string // "" 正常；capture / secure_desktop
	dirty   bool
	gen     int
	sentAt  time.Time
}

// NewClientStatus 创建状态上报器（启动后由 Run 上报首条状态）。
func NewClientStatus(serverURL, clientID string) *ClientStatus {
	s := &ClientStatus{
		clientID: clientID,
		client:   &http.Client{Timeout: 5 * time.Second},
		elevated: isElevated(),
		dirty:    true,
	}
	s.serverURL.Store(serverURL)
	return s
}

// Elevated 返回客户端是否以管理员身份运行。
func (s *ClientStatus) Elevated() bool { return s != nil && s.elevated }

// SetServerURL 服务端地址变更时同步（下次心跳发往新地址）。
func (s *ClientStatus) SetServerURL(u string) {
	if s == nil || u == "" {
		return
	}
	s.serverURL.Store(u)
	s.mu.Lock()
	s.dirty = true
	s.gen++
	s.mu.Unlock()
}

// SetInput 更新远程输入状态：reason 为 "" 表示恢复正常。
func (s *ClientStatus) SetInput(reason, window string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.input == reason && s.window == window {
		return
	}
	s.input, s.window = reason, window
	s.dirty = true
	s.gen++
}

// SetCapture 更新抓屏状态：reason 为 "" 表示恢复正常。
func (s *ClientStatus) SetCapture(reason string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.capture == reason {
		return
	}
	s.capture = reason
	s.dirty = true
	s.gen++
}

// Run 周期上报状态（阻塞，建议放 goroutine）：
// 状态变化立即上报；异常持续期间每 3 秒重发一次，服务端据此维持提示。
func (s *ClientStatus) Run() {
	if s == nil {
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		s.mu.Lock()
		abnormal := s.input != "" || s.capture != ""
		need := s.dirty || (abnormal && time.Since(s.sentAt) >= 3*time.Second)
		input, window, capture, gen := s.input, s.window, s.capture, s.gen
		s.mu.Unlock()
		if !need {
			continue
		}
		if err := s.post(input, window, capture); err != nil {
			continue // 下一拍重试
		}
		s.mu.Lock()
		if s.gen == gen {
			s.dirty = false
		}
		s.sentAt = time.Now()
		s.mu.Unlock()
	}
}

// post 把状态上报服务端；失败返回错误由 Run 下拍重试。
func (s *ClientStatus) post(input, window, capture string) error {
	base, _ := s.serverURL.Load().(string)
	if base == "" {
		return errors.New("服务端地址为空")
	}
	body, _ := json.Marshal(map[string]any{
		"id":       s.clientID,
		"input":    input,
		"window":   window,
		"capture":  capture,
		"elevated": s.elevated,
	})
	resp, err := s.client.Post(base+"/api/client/status", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New(resp.Status)
	}
	return nil
}
