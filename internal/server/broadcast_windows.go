package server

import (
	"net"
	"syscall"
)

// enableBroadcast 打开 SO_BROADCAST 选项。
//
// Windows 上向广播地址（255.255.255.255 或网段广播）发送 UDP 时，
// 套接字必须显式设置 SO_BROADCAST，否则会返回 WSAEACCES（拒绝访问）。
func enableBroadcast(conn *net.UDPConn) {
	rc, err := conn.SyscallConn()
	if err != nil {
		return
	}
	_ = rc.Control(func(fd uintptr) {
		_ = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
	})
}
