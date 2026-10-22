package main

import (
	"fmt"
	"os/exec"
	"syscall"
)

const internetSettingsKey = `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`

// setSystemProxy 把 Windows 系统代理设置为 proxyAddr（如 127.0.0.1:8080），
// 并通过 InternetSetOption 通知系统立即生效（浏览器无需重启）。
// 学生机无需手动配置代理，客户端启动即自动接管。
func setSystemProxy(proxyAddr string) error {
	run := func(name, value, typ string) error {
		cmd := exec.Command("reg", "add", internetSettingsKey,
			"/v", name, "/t", typ, "/d", value, "/f")
		hideWindow(cmd) // 隐藏 reg.exe 窗口
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("reg add %s: %v: %s", name, err, out)
		}
		return nil
	}
	if err := run("ProxyEnable", "1", "REG_DWORD"); err != nil {
		return err
	}
	if err := run("ProxyServer", proxyAddr, "REG_SZ"); err != nil {
		return err
	}
	// 本机地址不走代理，避免客户端自身轮询流量回环
	if err := run("ProxyOverride", "localhost;127.0.0.1;<local>", "REG_SZ"); err != nil {
		return err
	}
	refreshWininet()
	return nil
}

// disableSystemProxy 关闭系统代理（保留/清理用，如需临时放开管控）。
func disableSystemProxy() error {
	cmd := exec.Command("reg", "add", internetSettingsKey,
		"/v", "ProxyEnable", "/t", "REG_DWORD", "/d", "0", "/f")
	hideWindow(cmd)
	err := cmd.Run()
	refreshWininet()
	return err
}

// refreshWininet 调用 wininet.InternetSetOption 广播代理设置变更，
// 让运行中的浏览器/应用立即感知，不必注销重启。
const (
	internetOptionSettingsChanged = 39
	internetOptionRefresh         = 37
)

func refreshWininet() {
	wininet := syscall.NewLazyDLL("wininet.dll")
	proc := wininet.NewProc("InternetSetOptionW")
	proc.Call(0, internetOptionSettingsChanged, 0, 0)
	proc.Call(0, internetOptionRefresh, 0, 0)
}
