package main

import (
	"fmt"
	"log"
	"net/url"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

// 本文件实现客户端读取 Chrome / Edge 当前窗口网址（Windows UI Automation）：
//   - 每 4 秒扫描一次 Chrome / Edge 的顶层窗口，读取地址栏（Omnibox）的值并记录访问；
//   - 供"关闭网址窗口"动作使用：按网址匹配窗口后发送 WM_CLOSE 关闭。
//
// 说明：纯 Go 标准库直接调用 COM 的 IUIAutomation 接口（无第三方依赖），
// 仅使用自动化读取地址栏文本与枚举窗口，不注入、不修改浏览器。

var (
	ole32DLL    = syscall.NewLazyDLL("ole32.dll")
	oleaut32DLL = syscall.NewLazyDLL("oleaut32.dll")
	user32DLL   = syscall.NewLazyDLL("user32.dll")

	procCoInitializeEx       = ole32DLL.NewProc("CoInitializeEx")
	procCoUninitialize       = ole32DLL.NewProc("CoUninitialize")
	procCoCreateInstance     = ole32DLL.NewProc("CoCreateInstance")
	procSysStringLen         = oleaut32DLL.NewProc("SysStringLen")
	procSysFreeString        = oleaut32DLL.NewProc("SysFreeString")
	procEnumWindows          = user32DLL.NewProc("EnumWindows")
	procGetWindowTextW       = user32DLL.NewProc("GetWindowTextW")
	procIsWindowVisible      = user32DLL.NewProc("IsWindowVisible")
	procGetAncestor          = user32DLL.NewProc("GetAncestor")
	procGetWindowThreadPID   = user32DLL.NewProc("GetWindowThreadProcessId")
	procPostMessageW         = user32DLL.NewProc("PostMessageW")
	procQueryFullProcessName = kernel32DLL.NewProc("QueryFullProcessImageNameW")
)

type comGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidCUIAutomation = comGUID{0xFF48DBA4, 0x60EF, 0x4201, [8]byte{0xAA, 0x87, 0x54, 0x10, 0x3E, 0xEF, 0x59, 0x4E}}
	iidIUIAutomation   = comGUID{0x30CBE57D, 0xD9D0, 0x452A, [8]byte{0xAB, 0x13, 0x7A, 0xC5, 0xAC, 0x48, 0x25, 0xEE}}
)

// 6 个指针大小的 VARIANT 布局（x64 下 24 字节）。
type comVariant struct {
	vt   uint16
	r1   uint16
	r2   uint16
	r3   uint16
	val  uintptr
	val2 uintptr
}

func comCall(p unsafe.Pointer, idx int, args ...uintptr) uintptr {
	vt := *(*unsafe.Pointer)(p)
	fn := *(*uintptr)(unsafe.Add(vt, uintptr(idx)*unsafe.Sizeof(uintptr(0))))
	a := make([]uintptr, 0, len(args)+1)
	a = append(a, uintptr(p))
	a = append(a, args...)
	r, _, _ := syscall.SyscallN(fn, a...)
	return r
}

func bstrString(p uintptr) string {
	if p == 0 {
		return ""
	}
	n, _, _ := procSysStringLen.Call(p)
	if n == 0 {
		return ""
	}
	buf := unsafe.Slice((*uint16)(ptrFromUintptr(p)), n)
	return string(utf16.Decode(buf))
}

// ptrFromUintptr 把 COM 返回的 BSTR 指针（uintptr）还原为 unsafe.Pointer。
func ptrFromUintptr(p uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&p))
}

// browserTab 是扫描到的一个浏览器窗口及其当前网址。
type browserTab struct {
	URL     string
	Browser string // chrome / edge
	HWND    uintptr
	Title   string
}

// uiaSession 持有 IUIAutomation 与"控件类型为 Edit"的条件对象。
// 必须在锁定了 OS 线程的 goroutine 中创建、使用与释放。
type uiaSession struct {
	uia  unsafe.Pointer
	cond unsafe.Pointer
}

func newUIASession() *uiaSession {
	procCoInitializeEx.Call(0, 2) // COINIT_APARTMENTTHREADED
	var uia unsafe.Pointer
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(&clsidCUIAutomation)), 0, 1,
		uintptr(unsafe.Pointer(&iidIUIAutomation)), uintptr(unsafe.Pointer(&uia)))
	if hr != 0 || uia == nil {
		return nil
	}
	var cond unsafe.Pointer
	v := comVariant{vt: 3} // VT_I4
	v.val = 50004          // UIA_EditControlTypeId
	hr = comCall(uia, 23, 30003 /* ControlTypePropertyId */, uintptr(unsafe.Pointer(&v)), uintptr(unsafe.Pointer(&cond)))
	if hr != 0 || cond == nil {
		comCall(uia, 2)
		return nil
	}
	return &uiaSession{uia: uia, cond: cond}
}

func (s *uiaSession) close() {
	if s == nil {
		return
	}
	if s.cond != nil {
		comCall(s.cond, 2)
	}
	if s.uia != nil {
		comCall(s.uia, 2)
	}
	procCoUninitialize.Call()
}

type browserWindow struct {
	hwnd    uintptr
	image   string
	title   string
	browser string
}

// enumBrowserWindows 枚举所有可见的 Chrome / Edge 顶层窗口。
func enumBrowserWindows() []browserWindow {
	var out []browserWindow
	cb := syscall.NewCallback(func(hwnd uintptr, _ uintptr) uintptr {
		vis, _, _ := procIsWindowVisible.Call(hwnd)
		if vis == 0 {
			return 1
		}
		root, _, _ := procGetAncestor.Call(hwnd, 2) // GA_ROOT
		if root != hwnd {
			return 1
		}
		var pid uint32
		procGetWindowThreadPID.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
		if pid == 0 {
			return 1
		}
		h, _, _ := procOpenProcess.Call(0x1000 /* PROCESS_QUERY_LIMITED_INFORMATION */, 0, uintptr(pid))
		if h == 0 {
			return 1
		}
		buf := make([]uint16, 520)
		sz := uint32(len(buf))
		ok, _, _ := procQueryFullProcessName.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&sz)))
		procCloseHandle.Call(h)
		if ok == 0 {
			return 1
		}
		image := strings.ToLower(string(utf16.Decode(buf[:sz])))
		browser := ""
		switch {
		case strings.HasSuffix(image, "\\chrome.exe"):
			browser = "chrome"
		case strings.HasSuffix(image, "\\msedge.exe"):
			browser = "edge"
		default:
			return 1
		}
		t := make([]uint16, 256)
		procGetWindowTextW.Call(hwnd, uintptr(unsafe.Pointer(&t[0])), 256)
		title := utf16ToString(t)
		if strings.TrimSpace(title) == "" {
			return 1
		}
		out = append(out, browserWindow{hwnd: hwnd, image: image, title: title, browser: browser})
		return 1
	})
	procEnumWindows.Call(cb, 0)
	return out
}

// isOmnibox 判断一个 Edit 控件是否为浏览器地址栏。
func isOmnibox(automationID, name string) bool {
	if automationID == "view_1012" {
		return true
	}
	low := strings.ToLower(name)
	return strings.Contains(low, "address and search bar") || strings.Contains(name, "地址和搜索栏") ||
		strings.Contains(low, "address bar") || strings.Contains(name, "地址栏")
}

// scan 扫描当前所有 Chrome / Edge 窗口的地址栏网址。
func (s *uiaSession) scan() []browserTab {
	if s == nil {
		return nil
	}
	wins := enumBrowserWindows()
	var out []browserTab
	for i, w := range wins {
		if i >= 16 {
			break
		}
		var el unsafe.Pointer
		hr := comCall(s.uia, 6 /* ElementFromHandle */, w.hwnd, uintptr(unsafe.Pointer(&el)))
		if hr != 0 || el == nil {
			continue
		}
		var arr unsafe.Pointer
		hr = comCall(el, 6 /* FindAll */, 4 /* Descendants */, uintptr(s.cond), uintptr(unsafe.Pointer(&arr)))
		if hr != 0 || arr == nil {
			comCall(el, 2)
			continue
		}
		var n int32
		comCall(arr, 3, uintptr(unsafe.Pointer(&n)))
		for j := 0; j < int(n); j++ {
			var e unsafe.Pointer
			comCall(arr, 4, uintptr(j), uintptr(unsafe.Pointer(&e)))
			if e == nil {
				continue
			}
			var aidPtr, namePtr uintptr
			comCall(e, 29 /* CurrentAutomationId */, uintptr(unsafe.Pointer(&aidPtr)))
			comCall(e, 23 /* CurrentName */, uintptr(unsafe.Pointer(&namePtr)))
			aid, name := bstrString(aidPtr), bstrString(namePtr)
			if aidPtr != 0 {
				procSysFreeString.Call(aidPtr)
			}
			if namePtr != 0 {
				procSysFreeString.Call(namePtr)
			}
			if !isOmnibox(aid, name) {
				comCall(e, 2)
				continue
			}
			var val comVariant
			comCall(e, 10 /* GetCurrentPropertyValue */, 30045 /* ValueValuePropertyId */, uintptr(unsafe.Pointer(&val)))
			raw := ""
			if val.vt == 8 { // VT_BSTR
				raw = bstrString(val.val)
				if val.val != 0 {
					procSysFreeString.Call(val.val)
				}
			}
			comCall(e, 2)
			if u := normalizeBrowserURL(raw); u != "" {
				out = append(out, browserTab{URL: u, Browser: w.browser, HWND: w.hwnd, Title: w.title})
				break // 一个窗口只取地址栏
			}
		}
		comCall(arr, 2)
		comCall(el, 2)
	}
	return out
}

// normalizeBrowserURL 归一化地址栏文本：过滤内部页面，缺少协议时按 https 补全。
func normalizeBrowserURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	low := strings.ToLower(raw)
	for _, p := range []string{"chrome://", "edge://", "about:", "chrome-extension://", "extension://", "devtools://",
		"view-source:", "file://", "javascript:", "data:", "chrome-search://", "edge-extension://"} {
		if strings.HasPrefix(low, p) {
			return ""
		}
	}
	if !strings.Contains(raw, "://") {
		// 地址栏里可能是内网域名/主机（含点）或 IP，才按网址处理
		host := raw
		if i := strings.IndexAny(host, "/?#"); i >= 0 {
			host = host[:i]
		}
		if !strings.Contains(host, ".") && !strings.Contains(host, ":") {
			return ""
		}
		raw = "https://" + raw
	}
	return normalizeVisitURL(raw)
}

// runBrowserScanLoop 周期扫描 Chrome / Edge 地址栏并写入访问记录（阻塞，建议放 goroutine）。
// 只有窗口地址栏发生变化（新开页面 / 跳转）才记一次访问（累加次数），避免停留同一页面时每轮扫描重复累加；
// 地址栏未变化时仍刷新该记录的"最近访问时间"，保证管理页的「最近访问」反映学生此刻正在看的页面。
func runBrowserScanLoop(tracker *VisitTracker) {
	if tracker == nil {
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	sess := newUIASession()
	if sess == nil {
		log.Printf("[客户端] 无法初始化浏览器地址栏读取（UI Automation），网页访问监控不可用")
		return
	}
	defer sess.close()
	logVisitOnce()
	prev := make(map[uintptr]string)
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()
	for {
		cur := make(map[uintptr]string)
		for _, t := range sess.scan() {
			cur[t.HWND] = t.URL
			if prev[t.HWND] == t.URL {
				tracker.Touch(t.URL, t.Browser)
			} else {
				tracker.Add(t.URL, t.Browser)
			}
		}
		prev = cur
		<-ticker.C
	}
}

// urlMatches 判断浏览器当前网址是否匹配目标网址（忽略协议大小写与末尾斜杠，支持前缀匹配）。
func urlMatches(current, target string) bool {
	c := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(current), "/"))
	t := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(target), "/"))
	if c == "" || t == "" {
		return false
	}
	if c == t {
		return true
	}
	if strings.HasPrefix(c, t+"/") || strings.HasPrefix(c, t+"?") || strings.HasPrefix(c, t+"#") {
		return true
	}
	// 目标只给了域名（没有路径）时，匹配同域名下的任意页面
	cu, err1 := url.Parse(c)
	tu, err2 := url.Parse(t)
	if err1 == nil && err2 == nil && tu.Host != "" && cu.Host == tu.Host {
		if tu.Path == "" || tu.Path == "/" {
			return true
		}
		if strings.HasPrefix(cu.Path, strings.TrimSuffix(tu.Path, "/")) {
			return true
		}
	}
	return false
}

// closeURLWindows 关闭正在显示目标网址的 Chrome / Edge 窗口（服务端"关闭网址窗口"动作用）。
func closeURLWindows(target string) (string, int, string) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", -1, "未指定网址"
	}
	if !strings.Contains(target, "://") {
		target = "https://" + target
	}
	// 在独立线程上调用 COM（调用方协程可能已绑定其它线程状态）
	done := make(chan struct{})
	var (
		closedChrome, closedEdge int
		found                    int
	)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(done)
		sess := newUIASession()
		if sess == nil {
			return
		}
		defer sess.close()
		seen := make(map[uintptr]bool)
		for _, t := range sess.scan() {
			if seen[t.HWND] || !urlMatches(t.URL, target) {
				continue
			}
			seen[t.HWND] = true
			found++
			procPostMessageW.Call(t.HWND, 0x0010 /* WM_CLOSE */, 0, 0)
			if t.Browser == "edge" {
				closedEdge++
			} else {
				closedChrome++
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(12 * time.Second):
		return "", -1, "读取浏览器窗口超时"
	}
	if found == 0 {
		return fmt.Sprintf("未找到正在显示 %s 的 Chrome / Edge 窗口", target), 0, ""
	}
	return fmt.Sprintf("已关闭 %d 个窗口（Chrome %d、Edge %d）：%s", found, closedChrome, closedEdge, target), 0, ""
}
