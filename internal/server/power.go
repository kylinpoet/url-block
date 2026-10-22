package server

import (
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
)

// 本文件实现"远程电源管理"：
//   - 远程开机：服务端向局域网广播发送 Wake-on-LAN 魔术包，唤醒已关机/休眠的学生机；
//   - 远程关机/重启：复用远程命令通道下发"电源动作"，由客户端调用系统 shutdown.exe 执行。
//
// 远程开机的生效条件（缺一不可）：
//  1. 学生机 BIOS/UEFI 中开启 Wake on LAN（PME）；
//  2. Windows 网卡属性 → 电源管理 → 勾选"允许此设备唤醒计算机"与"只允许幻数据包唤醒"；
//  3. 客户端至少上线过一次（服务端需要网卡 MAC，MAC 由客户端自动上报，也可在管理页手填）。
//
// 注意：Windows 的"快速启动"会让 S5 关机状态下的机器无法被魔术包唤醒，
// 需要在"电源选项 → 电源计划 → 关闭快速启动"中取消勾选。

const (
	// wolPort 是 Wake-on-LAN 魔术包的传统目标端口（7/9 均可，这里用 9）。
	wolPort = 9
	// defaultWOLBroadcast 是默认的广播地址（255.255.255.255 全局广播）。
	defaultWOLBroadcast = "255.255.255.255"
	// maxWOLTargets 是单次唤醒最多尝试的广播地址数。
	maxWOLTargets = 4
)

// powerWakeRequest 是远程开机请求体。
// ids 为目标学生机；macs 为教师手动填写的 MAC（按机器 ID 对应，留空则用客户端上报值）；
// mac 为"不针对任何已登记机器"的裸 MAC（用于唤醒从未运行过客户端的机器）；
// broadcast 为魔术包广播地址，留空用服务端默认值。
type powerWakeRequest struct {
	IDs       []string          `json:"ids"`
	MACs      map[string]string `json:"macs"`
	MAC       string            `json:"mac"`
	Broadcast string            `json:"broadcast"`
}

// powerActionRequest 是远程关机/重启请求体。
type powerActionRequest struct {
	IDs   []string `json:"ids"`
	Kind  string   `json:"kind"`  // shutdown（默认） / reboot
	Delay int      `json:"delay"` // 断电延时秒数，0 立即，1~600
	Force bool     `json:"force"` // 强制关闭应用
}

// powerResult 是单台机器的电源操作结果。
type powerResult struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	IP   string `json:"ip"`
	MAC  string `json:"mac"`
	OK   bool   `json:"ok"`
	Msg  string `json:"msg"`
}

// handlePowerWake 远程开机：向勾选的学生机发送 Wake-on-LAN 魔术包。
//
// 魔术包从服务端（教师机）发出，因此只要求"教师机与学生机在同一广播域"，
// 学生机此时可以处于关机状态——这正是远程开机的意义所在。
func (s *Server) handlePowerWake(w http.ResponseWriter, r *http.Request) {
	var req powerWakeRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	ids := mergeIDs(req.IDs)
	rawMAC := strings.TrimSpace(req.MAC)
	if len(ids) == 0 && rawMAC == "" {
		http.Error(w, `{"error":"未选择目标机器"}`, http.StatusBadRequest)
		return
	}

	// 教师手动填写的 MAC：先落库（覆盖客户端上报值），再用于唤醒
	for id, mac := range req.MACs {
		mac = strings.ToLower(strings.TrimSpace(mac))
		if mac == "" {
			continue
		}
		if _, err := parseMAC(mac); err != nil {
			continue // 非法 MAC 忽略
		}
		s.students.SetMAC(id, mac) // 未登记的机器会返回 false，但本次唤醒仍用该 MAC
	}

	bcast := strings.TrimSpace(req.Broadcast)
	if bcast == "" {
		bcast = s.wolBroadcast
	}

	// 本次唤醒使用的 MAC：优先取教师手填的，否则取名册里的
	macFor := func(id string) string {
		if m, ok := req.MACs[id]; ok {
			m = strings.ToLower(strings.TrimSpace(m))
			if m != "" {
				if _, err := parseMAC(m); err == nil {
					return m
				}
			}
		}
		return s.students.MACOf(id)
	}

	results := make([]powerResult, 0, len(ids)+1)
	sent := 0
	for _, id := range ids {
		name := s.students.NameOf(id)
		ip := s.students.IPOf(id)
		mac := macFor(id)
		if mac == "" {
			results = append(results, powerResult{
				ID: id, Name: name, IP: ip,
				OK:  false,
				Msg: "缺少 MAC 地址：客户端未上报，可在下方表格手动填写后重试",
			})
			continue
		}
		addrs := wolBroadcastTargets(bcast, ip)
		if err := sendMagicPacket(mac, addrs); err != nil {
			results = append(results, powerResult{
				ID: id, Name: name, IP: ip, MAC: mac,
				OK:  false,
				Msg: "发送魔术包失败：" + err.Error(),
			})
			continue
		}
		sent++
		results = append(results, powerResult{
			ID: id, Name: name, IP: ip, MAC: mac,
			OK:  true,
			Msg: "已发送魔术包（" + strings.Join(addrs, "、") + "）",
		})
	}

	// 裸 MAC：唤醒一台从未登记过的机器
	if rawMAC != "" {
		rawMAC = strings.ToLower(rawMAC)
		res := powerResult{ID: "", Name: "手动指定", MAC: rawMAC}
		if _, err := parseMAC(rawMAC); err != nil {
			res.OK = false
			res.Msg = "MAC 地址格式无效：" + err.Error()
		} else if err := sendMagicPacket(rawMAC, []string{bcast}); err != nil {
			res.OK = false
			res.Msg = "发送魔术包失败：" + err.Error()
		} else {
			res.OK = true
			res.Msg = "已发送魔术包（" + bcast + "）"
			sent++
		}
		results = append(results, res)
	}

	log.Printf("[服务端] 远程开机：%d/%d 台已发送魔术包（广播 %s），来源 %s", sent, len(results), bcast, remoteIP(r))
	writeJSON(w, map[string]any{
		"ok":      true,
		"sent":    sent,
		"total":   len(results),
		"results": results,
	})
}

// handlePowerAction 远程关机/重启：把"电源动作"下发给勾选的学生机。
//
// 动作由客户端调用系统 shutdown.exe 执行，延时几秒后真正断电，
// 期间客户端还有机会把执行结果回传服务端。
func (s *Server) handlePowerAction(w http.ResponseWriter, r *http.Request) {
	var req powerActionRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	kind := req.Kind
	if kind == "" {
		kind = PowerKindShutdown
	}
	if kind != PowerKindShutdown && kind != PowerKindReboot {
		http.Error(w, `{"error":"无效的操作类型（shutdown / reboot）"}`, http.StatusBadRequest)
		return
	}
	if req.Delay < 0 || req.Delay > 600 {
		http.Error(w, `{"error":"延时必须在 0~600 秒之间"}`, http.StatusBadRequest)
		return
	}
	ids := mergeIDs(req.IDs)
	if len(ids) == 0 {
		http.Error(w, `{"error":"未选择目标机器"}`, http.StatusBadRequest)
		return
	}
	// 只对当前在线的机器下发：离线机排队会在它下次开机时突然关机，多半不是教师本意
	var online []string
	var skipped []string
	for _, id := range ids {
		if s.students.Online(id) {
			online = append(online, id)
		} else {
			skipped = append(skipped, id)
		}
	}
	if len(online) == 0 {
		http.Error(w, `{"error":"所选学生机当前均离线，无法执行（需要开机自启的客户端在线）"}`, http.StatusBadRequest)
		return
	}
	task := s.exec.DispatchPower(online, kind, req.Delay, req.Force, remoteIP(r), s.students.NameOf)
	action := "关机"
	if kind == PowerKindReboot {
		action = "重启"
	}
	log.Printf("[服务端] 远程%s：%d 台（延时 %d 秒%s），来源 %s",
		action, len(online), req.Delay, map[bool]string{true: "，强制", false: ""}[req.Force], remoteIP(r))
	if len(skipped) > 0 {
		log.Printf("[服务端] 跳过 %d 台离线学生机", len(skipped))
	}
	s.store.BumpVersion() // 版本变化让客户端被唤醒后能收到带电源动作的完整载荷
	s.notifyChanged()
	writeJSON(w, map[string]any{
		"ok":      true,
		"task_id": task.ID,
		"kind":    kind,
		"delay":   req.Delay,
		"force":   req.Force,
		"targets": len(online),
		"skipped": len(skipped),
	})
}

// handleStudentMAC 保存/清除某台学生机手动指定的 MAC 地址。
type studentMACRequest struct {
	ID  string `json:"id"`
	MAC string `json:"mac"`
}

func (s *Server) handleStudentMAC(w http.ResponseWriter, r *http.Request) {
	var req studentMACRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if !safeClientID(req.ID) {
		http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
		return
	}
	mac := strings.ToLower(strings.TrimSpace(req.MAC))
	if mac != "" {
		if _, err := parseMAC(mac); err != nil {
			http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadRequest)
			return
		}
	}
	if !s.students.SetMAC(req.ID, mac) {
		http.Error(w, `{"error":"学生机不存在"}`, http.StatusNotFound)
		return
	}
	log.Printf("[服务端] 已保存 %s 的 MAC：%s", req.ID, mac)
	writeJSON(w, map[string]any{"ok": true, "mac": mac})
}

// wolBroadcastTargets 汇总本次唤醒要投递的广播地址：
// 服务端配置的广播地址 + 学生机所在网段的定向广播（按 /24 近似）。
func wolBroadcastTargets(bcast, ip string) []string {
	out := make([]string, 0, maxWOLTargets)
	add := func(s string) {
		if s == "" || len(out) >= maxWOLTargets {
			return
		}
		for _, v := range out {
			if v == s {
				return
			}
		}
		out = append(out, s)
	}
	add(bcast)
	if d := directedBroadcast(ip); d != "" {
		add(d)
	}
	return out
}

// directedBroadcast 按 /24 近似推算网段广播地址（10.0.0.5 → 10.0.0.255）。
// 机房网段基本都是 /24，这样即使路由器屏蔽了 255.255.255.255 也能送达。
func directedBroadcast(ip string) string {
	parsed := net.ParseIP(strings.TrimSpace(ip))
	if parsed == nil {
		return ""
	}
	v4 := parsed.To4()
	if v4 == nil {
		return ""
	}
	return fmt.Sprintf("%d.%d.%d.255", v4[0], v4[1], v4[2])
}

// parseMAC 解析 MAC 地址，支持 AA:BB:CC:DD:EE:FF、AA-BB-CC-DD-EE-FF 与 AA.BB.CC.DD.EE.FF。
func parseMAC(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer("-", ":", ".", ":").Replace(s)
	parts := strings.Split(s, ":")
	if len(parts) != 6 {
		return nil, fmt.Errorf("MAC 地址格式无效（应为 AA:BB:CC:DD:EE:FF）")
	}
	out := make([]byte, 6)
	for i, p := range parts {
		if len(p) != 2 {
			return nil, fmt.Errorf("MAC 地址格式无效（应为 AA:BB:CC:DD:EE:FF）")
		}
		v, err := hex.DecodeString(p)
		if err != nil {
			return nil, fmt.Errorf("MAC 地址格式无效（应为 AA:BB:CC:DD:EE:FF）")
		}
		out[i] = v[0]
	}
	return out, nil
}

// magicPacket 构造 Wake-on-LAN 魔术包：6 字节 0xFF + 16 次目标 MAC。
func magicPacket(mac string) ([]byte, error) {
	hw, err := parseMAC(mac)
	if err != nil {
		return nil, err
	}
	pkt := make([]byte, 6+16*6)
	for i := 0; i < 6; i++ {
		pkt[i] = 0xFF
	}
	for i := 0; i < 16; i++ {
		copy(pkt[6+i*6:], hw)
	}
	return pkt, nil
}

// sendMagicPacket 把魔术包投递到给定的广播地址，任一地址发送成功即视为成功。
func sendMagicPacket(mac string, addrs []string) error {
	pkt, err := magicPacket(mac)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return err
	}
	defer conn.Close()
	// 向广播地址发送必须显式打开 SO_BROADCAST（否则 Windows 会报 WSAEACCES）
	enableBroadcast(conn)

	var firstErr error
	ok := false
	for _, a := range addrs {
		ip := net.ParseIP(strings.TrimSpace(a))
		if ip == nil || ip.To4() == nil {
			continue
		}
		if _, err := conn.WriteToUDP(pkt, &net.UDPAddr{IP: ip, Port: wolPort}); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		ok = true
	}
	if ok {
		return nil
	}
	if firstErr != nil {
		return firstErr
	}
	return fmt.Errorf("没有可用的广播地址")
}
