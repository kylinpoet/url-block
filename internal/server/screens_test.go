package server

import (
	"testing"
	"time"
)

// TestScreenControlQuality 验证远程控制会话的画质档位与实时模式保存、续期与复位。
func TestScreenControlQuality(t *testing.T) {
	r := NewScreenRegistry()
	r.SetWatch([]string{"a"}, 5)

	if ok := r.SetControl("a", true, "uhd"); !ok {
		t.Fatal("SetControl(active=true) 应成功")
	}
	watching, interval, realtime, quality := r.WatchState("a")
	if !watching || !realtime || quality != ScreenQualityUHD || interval != 5 {
		t.Fatalf("控制中状态异常: watching=%v realtime=%v quality=%q interval=%d", watching, realtime, quality, interval)
	}
	// 续期监测不应打断实时模式与画质
	r.SetWatch([]string{"a"}, 5)
	if _, _, rt, q := r.WatchState("a"); !rt || q != ScreenQualityUHD {
		t.Fatalf("续期后状态被重置: realtime=%v quality=%q", rt, q)
	}
	// 非法画质回落到高清
	r.SetControl("a", true, "bogus")
	if _, _, _, q := r.WatchState("a"); q != ScreenQualityHD {
		t.Fatalf("非法画质应回落 hd，实际 %q", q)
	}
	// 关闭控制：实时模式关闭，画质复位高清
	r.SetControl("a", false, "uhd")
	if _, _, rt, q := r.WatchState("a"); rt || q != ScreenQualityHD {
		t.Fatalf("停止控制后应复位: realtime=%v quality=%q", rt, q)
	}
	// 未监测的机器不能开启控制
	if r.SetControl("ghost", true, "hd") {
		t.Fatal("未监测机器不应允许开启控制")
	}
}

// TestClientStatusAttach 验证客户端状态（输入被拦截 / 抓屏失败 / 权限级别）随画面返回。
func TestClientStatusAttach(t *testing.T) {
	r := NewScreenRegistry()
	r.SetWatch([]string{"a", "b"}, 5)
	no := false
	r.SetClientStatus("a", "uipi", "注册表编辑器（regedit.exe）", "", &no)
	r.SetClientStatus("b", "", "", "secure_desktop", nil)

	items := r.Get([]string{"a", "b"})
	if len(items) != 2 {
		t.Fatalf("应返回 2 项，实际 %d", len(items))
	}
	a, b := items[0], items[1]
	if a.InputError != "uipi" || a.InputWindow != "注册表编辑器（regedit.exe）" || a.CaptureError != "" {
		t.Errorf("a 状态不符: %+v", a)
	}
	if a.ClientElevated == nil || *a.ClientElevated != false {
		t.Errorf("a 权限级别应为 false，实际 %v", a.ClientElevated)
	}
	if b.CaptureError != "secure_desktop" || b.InputError != "" || b.ClientElevated != nil {
		t.Errorf("b 状态不符: %+v", b)
	}

	// 重新开始控制会话应清掉上一轮遗留的异常提示
	r.SetControl("a", true, "hd")
	items = r.Get([]string{"a"})
	if items[0].InputError != "" || items[0].InputWindow != "" {
		t.Errorf("SetControl 后应清除旧输入错误: %+v", items[0])
	}
	if items[0].ClientElevated == nil || *items[0].ClientElevated != false {
		t.Errorf("权限级别应保留")
	}

	// 异常状态超过 TTL 未续报则不再提示（避免残留），权限级别保留
	r.SetClientStatus("a", "uipi", "regedit.exe", "", &no)
	r.mu.Lock()
	r.status["a"].Updated = time.Now().Add(-2 * clientStatusTTL)
	r.mu.Unlock()
	items = r.Get([]string{"a"})
	if items[0].InputError != "" || items[0].InputWindow != "" {
		t.Errorf("过期状态不应继续提示: %+v", items[0])
	}
	if items[0].ClientElevated == nil || *items[0].ClientElevated != false {
		t.Errorf("过期的状态仍应保留权限级别")
	}
}

// TestCleanStatusReason 验证原因值白名单。
func TestCleanStatusReason(t *testing.T) {
	if cleanInputReason("uipi") != "uipi" || cleanInputReason("capture") != "" || cleanInputReason("<script>") != "" {
		t.Error("cleanInputReason 过滤不正确")
	}
	if cleanCaptureReason("secure_desktop") != "secure_desktop" || cleanCaptureReason("uipi") != "" {
		t.Error("cleanCaptureReason 过滤不正确")
	}
	if got := cleanWindowDesc(" 标题\x01\n（regedit.exe） "); got != "标题（regedit.exe）" {
		t.Errorf("cleanWindowDesc = %q", got)
	}
	if cleanWindowDesc("   ") != "" {
		t.Error("空窗口描述应为空串")
	}
}
