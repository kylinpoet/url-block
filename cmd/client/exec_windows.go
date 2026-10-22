package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

// runShellCommand 在本机执行一条命令，返回合并后的输出、退出码与错误信息。
//
// 两种解释器的处理：
//   - powershell：命令文本作为 Unicode 参数传入（引号转义由标准规则处理），
//     并强制 [Console]::OutputEncoding=UTF8，输出即为 UTF-8，中文不乱码。
//   - cmd：命令文本写入临时 .cmd 脚本再执行，规避"命令行参数里的引号被转义"
//     的问题；脚本与输出都按系统 ANSI 代码页（中文 Windows 即 GBK）处理，
//     因此中文命令与中文输出都不乱码。
func runShellCommand(shell, text string, timeout time.Duration) (string, int, string) {
	switch shell {
	case "powershell":
		return runPowerShell(text, timeout)
	case "cmd":
		return runCmd(text, timeout)
	default:
		return "", -1, "不支持的命令解释器: " + shell
	}
}

// runPowerShell 用 powershell.exe 执行命令。
func runPowerShell(text string, timeout time.Duration) (string, int, string) {
	script := "[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; " + text
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive",
		"-ExecutionPolicy", "Bypass", "-Command", script)
	return runAndCollect(cmd, timeout)
}

// runCmd 用 cmd.exe 执行命令：命令文本先写入临时 .cmd 脚本。
//
// 编码策略（Windows 两种代码页并存，容易踩坑）：
//   - 脚本文件按 **OEM 代码页** 写入：cmd 解析批处理文件用的就是 OEM 代码页，
//     中文版 Windows 上 OEM=936(GBK)，中文命令能正确解析；
//   - 输出按 **ANSI 代码页** 解码：cmd 内建命令输出 OEM，而 Unicode 子程序
//     （如 tasklist）输出 ANSI，中文版 Windows 上两者相同，结果一致。
//
// 注意：英文版 Windows 的 OEM=437 无法表示中文，此时 cmd 模式的中文命令会变成问号，
// 这是 cmd 自身的限制，需要中文命令时请改用 PowerShell 模式。
func runCmd(text string, timeout time.Duration) (string, int, string) {
	script := "@echo off\r\n" + text + "\r\n"
	f, err := os.CreateTemp("", "urlblock-*.cmd")
	if err != nil {
		return "", -1, "创建临时脚本失败: " + err.Error()
	}
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.Write(utf8ToOEM(script)); err != nil {
		f.Close()
		return "", -1, "写入临时脚本失败: " + err.Error()
	}
	if err := f.Close(); err != nil {
		return "", -1, "写入临时脚本失败: " + err.Error()
	}
	cmd := exec.Command("cmd", "/c", path)
	return runAndCollect(cmd, timeout)
}

// runAndCollect 执行命令并收集输出。
// acpOutput 为 true 时把输出按系统 ANSI 代码页解码（cmd 场景）。
func runAndCollect(cmd *exec.Cmd, timeout time.Duration) (string, int, string) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: 0x00000010, // CREATE_NEW_CONSOLE（配合 HideWindow 不显示窗口）
	}
	if err := cmd.Start(); err != nil {
		// 回退：某些环境（无桌面会话）不允许新建控制台，改为无窗口方式再试一次
		retry := exec.Command(cmd.Path, cmd.Args[1:]...)
		retry.Stdout = &buf
		retry.Stderr = &buf
		retry.SysProcAttr = &syscall.SysProcAttr{
			HideWindow:    true,
			CreationFlags: 0x08000000, // CREATE_NO_WINDOW
		}
		if err2 := retry.Start(); err2 != nil {
			return "", -1, "启动命令失败: " + err.Error()
		}
		cmd = retry
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		out := buf.Bytes()
		text := decodeExecOutput(out)
		if err == nil {
			return trimExecOutput(text), 0, ""
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return trimExecOutput(text), ee.ExitCode(), ""
		}
		return trimExecOutput(text), -1, err.Error()
	case <-ctx.Done():
		// 超时：结束整个进程树，避免子进程残留（taskkill /T）
		if cmd.Process != nil {
			taskkillTree(cmd.Process.Pid)
		}
		<-done
		out := buf.Bytes()
		text := decodeExecOutput(out)
		return trimExecOutput(text), -1, "命令执行超时（" + timeout.String() + "），已强制结束"
	}
}

// decodeExecOutput 解析子进程输出字节。
//
// Windows 下各程序使用的代码页并不统一：cmd 内建命令按 OEM 代码页输出，
// Unicode 子程序（如 tasklist）按 ANSI 代码页输出，PowerShell 在
// [Console]::OutputEncoding 生效时按 UTF-8 输出。这里按启发式处理：
//   - 合法 UTF-8：按 UTF-8 解码（GBK 汉字序列几乎不可能同时是合法 UTF-8）；
//   - 否则：按系统 ANSI 代码页解码（中文 Windows 即 GBK/CP936）。
func decodeExecOutput(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	if utf8.Valid(b) {
		return string(b)
	}
	return acpToUTF8(b)
}

// trimExecOutput 截断过长输出。
func trimExecOutput(s string) string {
	if len(s) <= execMaxOutput {
		return s
	}
	return s[:execMaxOutput] + "\n…（输出过长已截断）"
}

// utf8ToOEM 把 UTF-8 文本转为系统 OEM 代码页字节（中文 Windows 即 GBK/CP936）。
// 用于写临时 .cmd 脚本：cmd 解析批处理文件用的正是 OEM 代码页。
func utf8ToOEM(s string) []byte {
	return wideToMultiByte(cpOEMCP, s)
}

// utf8ToACP 把 UTF-8 文本转为系统 ANSI 代码页字节（中文 Windows 即 GBK/CP936）。
func utf8ToACP(s string) []byte {
	return wideToMultiByte(cpANSI, s)
}

// wideToMultiByte 调用 kernel32 的 WideCharToMultiByte 做代码页转换。
func wideToMultiByte(codepage uintptr, s string) []byte {
	src := utf16.Encode([]rune(s))
	if len(src) == 0 {
		return nil
	}
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := kernel32.NewProc("WideCharToMultiByte")
	dst := make([]byte, len(src)*2+8)
	r, _, _ := proc.Call(
		codepage,
		0,
		uintptr(unsafe.Pointer(&src[0])), uintptr(len(src)),
		uintptr(unsafe.Pointer(&dst[0])), uintptr(len(dst)),
		0, 0)
	if r == 0 {
		return []byte(s)
	}
	return dst[:r]
}

// acpToUTF8 把系统 ANSI 代码页字节转为 UTF-8 文本（cmd 输出解码）。
func acpToUTF8(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := kernel32.NewProc("MultiByteToWideChar")
	dst := make([]uint16, len(b)*2+4)
	r, _, _ := proc.Call(
		uintptr(cpANSI),
		0,
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)),
		uintptr(unsafe.Pointer(&dst[0])), uintptr(len(dst)),
		0, 0)
	if r == 0 {
		return string(b)
	}
	return string(utf16.Decode(dst[:r]))
}

// Windows 代码页常量。
const (
	// cpANSI 是"当前 ANSI 代码页"（CP_ACP），如 936=GBK、1252=西欧。
	cpANSI = 0
	// cpOEMCP 是"当前 OEM 代码页"（CP_OEMCP），cmd 解析批处理用的就是它。
	cpOEMCP = 1
)
