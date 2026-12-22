package main

import (
	"net"
	"strings"
)

// machineMACs 返回本机网卡的 MAC 地址列表，随轮询上报给服务端，
// 供服务端"远程开机"发送 Wake-on-LAN 魔术包使用。
//
// 取舍说明：
//   - 只取已启用（Up）的物理网卡，回环与虚拟网卡（VMware/VirtualBox/Hyper-V 等）跳过；
//   - 有 IPv4 地址的网卡优先（机房里实际走网的那块）；
//   - 最多返回 3 个，服务端会用第一个作为该机的 MAC。
func machineMACs() []string {
	out := physicalMACs()
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

// physicalMACs 返回本机全部已启用的物理网卡 MAC（小写，有 IPv4 的排前）。
// 与 machineMACs 的区别是不截断：机器指纹需要完整集合，避免插拔网卡时
// 被截断掉的旧 MAC 造成指纹漂移。返回值按稳定顺序排列（有 IPv4 的在前）。
func physicalMACs() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var primary, secondary []string
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		if ifi.Flags&net.FlagUp == 0 {
			continue
		}
		hw := ifi.HardwareAddr
		if len(hw) != 6 || isZeroMAC(hw) {
			continue
		}
		if isVirtualNIC(ifi.Name) {
			continue
		}
		mac := strings.ToLower(hw.String())
		if hasIPv4(ifi) {
			primary = append(primary, mac)
		} else {
			secondary = append(secondary, mac)
		}
	}
	return append(primary, secondary...)
}

// isZeroMAC 判断 MAC 是否全为 0（部分虚拟网卡会返回全 0）。
func isZeroMAC(hw net.HardwareAddr) bool {
	for _, b := range hw {
		if b != 0 {
			return false
		}
	}
	return true
}

// hasIPv4 判断该网卡是否配置了 IPv4 地址（排除 169.254 链路本地地址）。
func hasIPv4(ifi net.Interface) bool {
	addrs, err := ifi.Addrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip := ipnet.IP.To4()
		if ip == nil {
			continue
		}
		if ip[0] == 169 && ip[1] == 254 {
			continue // 链路本地地址，通常是网卡没拿到 DHCP 租约
		}
		return true
	}
	return false
}

// isVirtualNIC 判断是否为虚拟网卡（虚拟机的网卡无法用于远程开机）。
func isVirtualNIC(name string) bool {
	n := strings.ToLower(name)
	for _, key := range []string{
		"vmware", "virtualbox", "vbox", "hyper-v", "vethernet", "loopback",
		"pseudo", "bluetooth", "isatap", "tap-windows", "terragon", "docker",
		"wsl", "vpn", "zerotier", "tun", "tap",
	} {
		if strings.Contains(n, key) {
			return true
		}
	}
	return false
}
