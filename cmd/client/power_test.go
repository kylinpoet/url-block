//go:build windows

package main

import (
	"strings"
	"testing"
)

// TestPowerArgs 验证 shutdown.exe 参数构造：
// 关机用 /s，重启用 /r，延时用 /t，强制用 /f，并带中文说明。
func TestPowerArgs(t *testing.T) {
	cases := []struct {
		kind  string
		delay int
		force bool
		want  []string
	}{
		{"shutdown", 5, false, []string{"/s", "/t", "5", "/c", "机房管控系统远程关机"}},
		{"shutdown", 0, true, []string{"/s", "/t", "0", "/f", "/c", "机房管控系统远程关机"}},
		{"reboot", 30, false, []string{"/r", "/t", "30", "/c", "机房管控系统远程重启"}},
		// 越界延时会被夹到合法范围
		{"shutdown", -1, false, []string{"/s", "/t", "0", "/c", "机房管控系统远程关机"}},
		{"shutdown", 9999, false, []string{"/s", "/t", "600", "/c", "机房管控系统远程关机"}},
	}
	for _, c := range cases {
		got := powerArgs(c.kind, c.delay, c.force)
		if len(got) != len(c.want) {
			t.Fatalf("powerArgs(%s,%d,%v) = %v，期望 %v", c.kind, c.delay, c.force, got, c.want)
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Fatalf("powerArgs(%s,%d,%v) = %v，期望 %v", c.kind, c.delay, c.force, got, c.want)
			}
		}
	}
}

// TestMachineMACs 验证 MAC 采集：返回的 MAC 格式合法，且不含全 0 地址。
func TestMachineMACs(t *testing.T) {
	macs := machineMACs()
	if len(macs) == 0 {
		t.Skip("本机未发现可用的物理网卡，跳过")
	}
	for _, m := range macs {
		if len(m) != 17 { // AA:BB:CC:DD:EE:FF
			t.Fatalf("MAC 格式异常：%q", m)
		}
		if strings.Contains(m, "00:00:00:00:00:00") {
			t.Fatalf("不应包含全 0 的 MAC：%q", m)
		}
	}
	t.Logf("本机 MAC：%v", macs)
}
