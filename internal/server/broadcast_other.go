//go:build !windows

package server

import "net"

// enableBroadcast 在非 Windows 平台上无需特殊处理：
// BSD/Linux 默认允许向广播地址发送。
func enableBroadcast(conn *net.UDPConn) {}
