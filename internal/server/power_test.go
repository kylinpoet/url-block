package server

import (
	"testing"
	"time"
)

// TestParseMAC 验证 MAC 地址解析（三种分隔符 + 非法输入）。
func TestParseMAC(t *testing.T) {
	want := []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF}
	for _, in := range []string{
		"AA:BB:CC:DD:EE:FF",
		"aa-bb-cc-dd-ee-ff",
		"AA.BB.CC.DD.EE.FF",
		" aa:bb:cc:dd:ee:ff ",
	} {
		got, err := parseMAC(in)
		if err != nil {
			t.Fatalf("解析 %q 失败: %v", in, err)
		}
		if len(got) != 6 {
			t.Fatalf("解析 %q 得到 %d 字节", in, len(got))
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("解析 %q 结果不符：%v", in, got)
			}
		}
	}
	for _, bad := range []string{"", "AA:BB:CC:DD:EE", "ZZ:BB:CC:DD:EE:FF", "AABBCCDDEEFF", "AA:BB:CC:DD:EE:FF:00"} {
		if _, err := parseMAC(bad); err == nil {
			t.Fatalf("非法 MAC %q 应报错", bad)
		}
	}
}

// TestMagicPacket 验证魔术包格式：6 字节 0xFF + 16 次目标 MAC。
func TestMagicPacket(t *testing.T) {
	pkt, err := magicPacket("AA:BB:CC:DD:EE:FF")
	if err != nil {
		t.Fatalf("构造魔术包失败: %v", err)
	}
	if len(pkt) != 102 {
		t.Fatalf("魔术包长度应为 102，实际 %d", len(pkt))
	}
	for i := 0; i < 6; i++ {
		if pkt[i] != 0xFF {
			t.Fatalf("魔术包头部第 %d 字节应为 0xFF", i)
		}
	}
	mac := []byte{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF}
	for i := 0; i < 16; i++ {
		for j := 0; j < 6; j++ {
			if pkt[6+i*6+j] != mac[j] {
				t.Fatalf("魔术包第 %d 组 MAC 不符", i)
			}
		}
	}
}

// TestDirectedBroadcast 验证网段广播地址推算。
func TestDirectedBroadcast(t *testing.T) {
	cases := map[string]string{
		"10.230.39.247": "10.230.39.255",
		"192.168.1.10":   "192.168.1.255",
		"not-an-ip":      "",
		"::1":            "",
	}
	for in, want := range cases {
		if got := directedBroadcast(in); got != want {
			t.Fatalf("directedBroadcast(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestWOLBroadcastTargets 验证广播地址汇总（配置地址 + 网段广播，去重）。
func TestWOLBroadcastTargets(t *testing.T) {
	got := wolBroadcastTargets("255.255.255.255", "10.230.39.247")
	if len(got) != 2 {
		t.Fatalf("应有 2 个广播地址，实际 %d：%v", len(got), got)
	}
	if got[0] != "255.255.255.255" || got[1] != "10.230.39.255" {
		t.Fatalf("广播地址不符：%v", got)
	}
	// 配置的地址本身就是网段广播时不应重复
	got = wolBroadcastTargets("10.230.39.255", "10.230.39.247")
	if len(got) != 1 {
		t.Fatalf("重复地址未去重：%v", got)
	}
}

// TestDispatchPowerNoRetry 验证电源动作不会被自动重排（否则会反复关机）。
func TestDispatchPowerNoRetry(t *testing.T) {
	r := NewExecRegistry()
	task := r.DispatchPower([]string{"stu-1", "stu-2"}, PowerKindShutdown, 5, true, "127.0.0.1", func(string) string { return "" })
	if task.Shell != ExecShellPower {
		t.Fatalf("任务解释器应为 %s，实际 %s", ExecShellPower, task.Shell)
	}
	if len(task.Targets) != 2 {
		t.Fatalf("应有 2 个目标，实际 %d", len(task.Targets))
	}
	cmds := r.Claim("stu-1")
	if len(cmds) != 1 {
		t.Fatalf("应领取到 1 条命令，实际 %d", len(cmds))
	}
	c := cmds[0]
	if c.Kind != PowerKindShutdown || c.Delay != 5 || !c.Force {
		t.Fatalf("电源动作字段不符：kind=%s delay=%d force=%v", c.Kind, c.Delay, c.Force)
	}

	// 模拟"领取后长时间无结果"：超过重排时限后应标记为无响应，而不是重新排队
	r.mu.Lock()
	for _, tg := range r.tasks[0].Targets {
		for _, cmd := range tg.Commands {
			cmd.dispatched = time.Now().Add(-execStaleAfter - time.Minute)
		}
	}
	r.retryStaleLocked()
	states := map[string]string{}
	for _, tg := range r.tasks[0].Targets {
		for _, cmd := range tg.Commands {
			states[cmd.ClientID] = cmd.State
		}
	}
	r.mu.Unlock()
	if states["stu-1"] != "unknown" {
		t.Fatalf("已领取的电源动作超时后应标记为 unknown（无响应），实际 %q", states["stu-1"])
	}
	if r.HasPending("stu-1") {
		t.Fatal("电源动作超时后不应重新排队")
	}
}

// TestStudentMAC 验证 MAC 档案：客户端上报、手动覆盖、清除。
func TestStudentMAC(t *testing.T) {
	r := NewStudentRegistry()
	r.Touch("stu-1", "10.0.0.5", "PC-1", []string{"aa:bb:cc:dd:ee:ff"})
	if got := r.MACOf("stu-1"); got != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("上报的 MAC 不符：%q", got)
	}
	if !r.SetMAC("stu-1", "11:22:33:44:55:66") {
		t.Fatal("设置 MAC 应成功")
	}
	if got := r.MACOf("stu-1"); got != "11:22:33:44:55:66" {
		t.Fatalf("手动指定的 MAC 应优先：%q", got)
	}
	if !r.SetMAC("stu-1", "") {
		t.Fatal("清除 MAC 应成功")
	}
	if got := r.MACOf("stu-1"); got != "aa:bb:cc:dd:ee:ff" {
		t.Fatalf("清除后应回到客户端上报的 MAC：%q", got)
	}
	if r.SetMAC("not-exist", "11:22:33:44:55:66") {
		t.Fatal("不存在的机器不应设置成功")
	}
}
