package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math"
	"net/http"
	"net/url"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

// 本文件实现"远程桌面控制"的客户端部分：
//   - 后台长轮询 GET /api/client/input 领取教师下发的鼠标/键盘事件；
//   - 用 SendInput 注入系统（鼠标绝对定位/按键/滚轮、虚拟键按下抬起、Unicode 文字输入）。

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseMove       = 0x0001
	mouseLeftDown   = 0x0002
	mouseLeftUp     = 0x0004
	mouseRightDown  = 0x0008
	mouseRightUp    = 0x0010
	mouseMiddleDown = 0x0020
	mouseMiddleUp   = 0x0040
	mouseWheel      = 0x0800
	mouseAbsolute   = 0x8000

	keyUp      = 0x0002
	keyUnicode = 0x0004
	keyExt     = 0x0001
)

var (
	procSendInput     = user32DLL.NewProc("SendInput")
	procMapVirtualKey = user32DLL.NewProc("MapVirtualKeyW")
)

// winInput 对应 Windows 的 INPUT 结构（x64 下 40 字节：DWORD type + 4 字节对齐 + 32 字节联合体）。
type winInput struct {
	typ uint32
	_   uint32
	u   [4]uintptr
}

// mouseInputData 把鼠标参数写入 winInput 联合体（MOUSEINPUT 32 字节）。
func makeMouseInput(dx, dy int32, data uint32, flags uint32) winInput {
	var in winInput
	in.typ = inputMouse
	// MOUSEINPUT 布局：dx(4) dy(4) mouseData(4) dwFlags(4) time(4) pad(4) dwExtraInfo(8)
	u := unsafe.Slice((*uint32)(unsafe.Pointer(&in.u[0])), 8)
	u[0] = uint32(dx)
	u[1] = uint32(dy)
	u[2] = data
	u[3] = flags
	u[4] = 0
	u[5] = 0
	return in
}

// makeKeyInput 把键盘参数写入 winInput 联合体（KEYBDINPUT 24 字节）。
func makeKeyInput(vk, scan uint16, flags uint32) winInput {
	var in winInput
	in.typ = inputKeyboard
	u := unsafe.Slice((*uint16)(unsafe.Pointer(&in.u[0])), 12)
	u[0] = vk
	u[1] = scan
	u[2] = uint16(flags)
	u[3] = uint16(flags >> 16)
	u[4] = 0
	u[5] = 0
	return in
}

// errInputShort 表示 SendInput 未能插入全部事件（通常被 UIPI 拦截）。
var errInputShort = errors.New("SendInput 未插入事件")

// sendInputs 注入一组输入事件，返回错误表示被系统拦截。
// 当目标前台窗口权限高于本进程（如 regedit、UAC 提示等管理员窗口）时，
// UIPI 会让 SendInput 返回 0 且 GetLastError = ERROR_ACCESS_DENIED(5)，
// 旧实现忽略了返回值，表现为"控制突然没反应"。
func sendInputs(list []winInput) error {
	if len(list) == 0 {
		return nil
	}
	r1, _, e := procSendInput.Call(uintptr(len(list)), uintptr(unsafe.Pointer(&list[0])), unsafe.Sizeof(winInput{}))
	if int(r1) == len(list) {
		return nil
	}
	if errno, ok := e.(syscall.Errno); ok && errno != 0 {
		return errno
	}
	return errInputShort
}

// normCoord 把 0..1 的归一化坐标转为 SendInput 绝对坐标（0..65535，主显示器）。
func normCoord(v float64) int32 {
	if v < 0 {
		v = 0
	}
	if v > 1 {
		v = 1
	}
	return int32(math.Round(v * 65535))
}

// isExtendedKey 判断是否为需要 KEYEVENTF_EXTENDEDKEY 标志的虚拟键。
func isExtendedKey(vk int) bool {
	switch {
	case vk >= 0x21 && vk <= 0x28: // PageUp/PageDown/End/Home/方向键
		return true
	case vk == 0x2D || vk == 0x2E: // Insert/Delete
		return true
	case vk == 0x5B || vk == 0x5C: // 左右 Win
		return true
	case vk == 0x5D: // Context Menu
		return true
	case vk == 0xA3 || vk == 0xA5: // 右 Ctrl / 右 Alt
		return true
	case vk == 0x90: // NumLock
		return true
	case vk == 0x6F: // 数字键盘除号
		return true
	}
	return false
}

// moveMouseAbs 把鼠标移动到归一化坐标 (x,y)。
func moveMouseAbs(x, y float64) error {
	return sendInputs([]winInput{makeMouseInput(normCoord(x), normCoord(y), 0, mouseMove|mouseAbsolute)})
}

// buttonFlags 返回鼠标按键按下/抬起对应的标志。
func buttonFlags(button string, down bool) uint32 {
	switch button {
	case "right":
		if down {
			return mouseRightDown
		}
		return mouseRightUp
	case "middle":
		if down {
			return mouseMiddleDown
		}
		return mouseMiddleUp
	default:
		if down {
			return mouseLeftDown
		}
		return mouseLeftUp
	}
}

// inputEvent 是服务端下发的输入事件（字段与服务端 InputEvent 对应）。
type inputEvent struct {
	Type   string  `json:"t"`
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Button string  `json:"b"`
	Delta  int     `json:"d"`
	VK     int     `json:"vk"`
	Text   string  `json:"text"`
}

// applyInputEvent 把一条事件注入系统；返回错误表示被系统拦截（UIPI / 安全桌面）。
func applyInputEvent(ev inputEvent) error {
	switch ev.Type {
	case "move":
		return moveMouseAbs(ev.X, ev.Y)
	case "down", "up":
		down := ev.Type == "down"
		// 先移动到目标位置再按键，保证点击落在截图对应像素上
		flags := mouseMove | mouseAbsolute | buttonFlags(ev.Button, down)
		return sendInputs([]winInput{makeMouseInput(normCoord(ev.X), normCoord(ev.Y), 0, flags)})
	case "wheel":
		if ev.Delta == 0 {
			return nil
		}
		data := uint32(int32(ev.Delta * 120))
		return sendInputs([]winInput{makeMouseInput(0, 0, data, mouseWheel)})
	case "keydown", "keyup":
		if ev.VK <= 0 || ev.VK > 255 {
			return nil
		}
		vk := uint16(ev.VK)
		scan, _, _ := procMapVirtualKey.Call(uintptr(vk), 0)
		flags := uint32(0)
		if isExtendedKey(ev.VK) {
			flags |= keyExt
		}
		if ev.Type == "keyup" {
			flags |= keyUp
		}
		return sendInputs([]winInput{makeKeyInput(vk, uint16(scan), flags)})
	case "text":
		// 按 UTF-16 码元逐个输入（支持中文等 Unicode 字符）
		units := utf16.Encode([]rune(ev.Text))
		for _, u := range units {
			if err := sendInputs([]winInput{
				makeKeyInput(0, u, keyUnicode),
				makeKeyInput(0, u, keyUnicode|keyUp),
			}); err != nil {
				return err
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	return nil
}

// InputClient 负责长轮询领取并执行远程控制输入事件。
type InputClient struct {
	serverURL atomic.Value // string
	clientID  string
	client    *http.Client
	status    *ClientStatus

	// 以下字段仅在 Run 单协程内读写，用于限制拦截日志频率。
	lastBlockReason string
	lastBlockLog    time.Time
}

// SetStatus 关联客户端状态上报器（可为 nil）。
func (c *InputClient) SetStatus(s *ClientStatus) { c.status = s }

// NewInputClient 创建输入客户端。
func NewInputClient(serverURL, clientID string) *InputClient {
	c := &InputClient{
		clientID: clientID,
		client: &http.Client{
			Transport: &http.Transport{
				MaxIdleConns:        2,
				MaxIdleConnsPerHost: 1,
				IdleConnTimeout:     2 * time.Minute,
			},
		},
	}
	c.serverURL.Store(serverURL)
	return c
}

// SetServerURL 更新服务端地址（服务端迁移时跟随）。
func (c *InputClient) SetServerURL(u string) {
	if u != "" {
		c.serverURL.Store(u)
	}
}

// Run 长轮询循环（阻塞，建议放 goroutine）。
func (c *InputClient) Run() {
	for {
		base, _ := c.serverURL.Load().(string)
		if base == "" {
			time.Sleep(time.Second)
			continue
		}
		u := base + "/api/client/input?id=" + url.QueryEscape(c.clientID) + "&wait=1"
		ctx, cancel := context.WithTimeout(context.Background(), inputPollTimeout)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			cancel()
			time.Sleep(time.Second)
			continue
		}
		resp, err := c.client.Do(req)
		if err != nil {
			cancel()
			time.Sleep(time.Second)
			continue
		}
		var payload struct {
			Events []inputEvent `json:"events"`
		}
		decErr := json.NewDecoder(resp.Body).Decode(&payload)
		status := resp.StatusCode
		resp.Body.Close()
		cancel()
		if decErr != nil || status != http.StatusOK {
			time.Sleep(2 * time.Second)
			continue
		}
		var blockErr error
		for _, ev := range payload.Events {
			if err := applyInputEvent(ev); err != nil {
				blockErr = err
			}
		}
		if len(payload.Events) > 0 {
			if blockErr != nil {
				// 被 UIPI / 安全桌面拦截：上报原因并写日志（同一原因 10 秒一条）
				reason, window := classifyInputBlock()
				c.logBlocked(blockErr, reason, window)
				if c.status != nil {
					c.status.SetInput(reason, window)
				}
			} else if c.status != nil {
				c.status.SetInput("", "")
			}
		}
	}
}

// logBlocked 记录输入被系统拦截的原因（同一原因 10 秒最多一条）。
func (c *InputClient) logBlocked(err error, reason, window string) {
	if reason == c.lastBlockReason && time.Since(c.lastBlockLog) < 10*time.Second {
		return
	}
	c.lastBlockReason, c.lastBlockLog = reason, time.Now()
	win := ""
	if window != "" {
		win = "「" + window + "」"
	}
	if reason == "secure_desktop" {
		log.Printf("[客户端] 远程输入未生效：学生机当前处于锁屏 / UAC 安全桌面%s（%v）", win, err)
		return
	}
	hint := "请让学生机以管理员身份运行客户端"
	if c.status != nil && c.status.Elevated() {
		hint = "客户端已是管理员，通常是 UAC 安全桌面拦截（需关闭 UAC 或关闭安全桌面）"
	}
	log.Printf("[客户端] 远程输入被 Windows 拦截：前台窗口%s权限高于客户端（%v）；%s", win, err, hint)
}

// inputPollTimeout 是输入长轮询单次请求的硬超时（服务端挂起 20 秒，留足余量）。
const inputPollTimeout = 35 * time.Second
