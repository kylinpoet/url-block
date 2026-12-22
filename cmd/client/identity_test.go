package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestParseMachineID 验证 machine.id 的两行格式解析，
// 以及旧格式（只有 ID）能被正确识别为"无指纹"。
func TestParseMachineID(t *testing.T) {
	// 新格式：ID + 指纹
	id, fp := parseMachineID([]byte("0123456789abcdef0123456789abcdef\ng:机器指纹\n"))
	if id != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("ID 解析错误：%q", id)
	}
	if fp != "g:机器指纹" {
		t.Fatalf("指纹解析错误：%q", fp)
	}

	// 旧格式：只有 ID，指纹为空（会被判定为"无法确认归属本机"）
	id, fp = parseMachineID([]byte("0123456789abcdef0123456789abcdef"))
	if id == "" {
		t.Fatal("旧格式的 ID 应能解析出来")
	}
	if fp != "" {
		t.Fatalf("旧格式的指纹应为空，实际 %q", fp)
	}

	// 内容损坏
	id, _ = parseMachineID([]byte("太短"))
	if id != "" {
		t.Fatalf("过短的 ID 应解析为空，实际 %q", id)
	}
}

// TestSaveMachineID 验证写入的是两行格式，且能原样读回。
func TestSaveMachineID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "machine.id")
	if err := saveMachineID(path, "abcdef0123456789", "g:fp"); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	id, fp := parseMachineID(data)
	if id != "abcdef0123456789" || fp != "g:fp" {
		t.Fatalf("读回内容不符：id=%q fp=%q", id, fp)
	}
}

// TestMachineFingerprintStable 验证同一台机器算出的指纹稳定不变
//（指纹变了会导致机器 ID 反复重建，服务端出现大量僵尸记录）。
func TestMachineFingerprintStable(t *testing.T) {
	fp1 := machineFingerprint()
	fp2 := machineFingerprint()
	if fp1.String() != fp2.String() {
		t.Fatalf("指纹不稳定：%q != %q", fp1.String(), fp2.String())
	}
	if fp1.String() == "" {
		t.Fatal("指纹不应为空")
	}
	if !strings.HasPrefix(fp1.String(), fpVersionPrefix) {
		t.Fatalf("指纹应带 v2 前缀：%q", fp1.String())
	}
}

// TestFingerprintRoundTrip 验证指纹序列化/反序列化一致。
func TestFingerprintRoundTrip(t *testing.T) {
	cases := []machineFP{
		{guid: "1111-2222", macs: []string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:02"}},
		{guid: "1111-2222"}, // 没有 MAC（网卡全禁用等）
		{name: "PC-01", macs: []string{"aa:bb:cc:dd:ee:03"}},
		{name: "PC-01"},
	}
	for _, c := range cases {
		s := c.String()
		got, ok := parseFingerprint(s)
		if !ok {
			t.Fatalf("解析失败：%q", s)
		}
		if got.guid != c.guid || got.name != c.name || strings.Join(got.macs, ",") != strings.Join(c.macs, ",") {
			t.Fatalf("往返不一致：原 %+v，解析 %+v（串 %q）", c, got, s)
		}
	}
}

// TestFingerprintLegacyRejected 验证旧格式指纹（无 v2 前缀）被判为无效，
// 从而触发机器 ID 重新生成——克隆机上的旧指纹无法区分两台机器。
func TestFingerprintLegacyRejected(t *testing.T) {
	for _, s := range []string{"", "g:1111-2222", "n:PC-01|aa:bb:cc:dd:ee:01", "v2|", "v2|x:abc"} {
		if _, ok := parseFingerprint(s); ok {
			t.Fatalf("旧格式/空指纹不应被接受：%q", s)
		}
	}
}

// TestFingerprintMatches 覆盖同机、克隆机（Guid 同 MAC 不同）、换机等情形。
func TestFingerprintMatches(t *testing.T) {
	macA := []string{"aa:bb:cc:dd:ee:01"}
	macB := []string{"aa:bb:cc:dd:ee:02"}
	macAB := []string{"aa:bb:cc:dd:ee:01", "aa:bb:cc:dd:ee:03"}

	cases := []struct {
		name  string
		saved machineFP
		cur   machineFP
		want  bool
	}{
		{"同机：Guid 与 MAC 相同", machineFP{guid: "g1", macs: macA}, machineFP{guid: "g1", macs: macA}, true},
		{"同机：插了新网卡（MAC 有交集）", machineFP{guid: "g1", macs: macA}, machineFP{guid: "g1", macs: macAB}, true},
		{"克隆机：Guid 相同但 MAC 不同", machineFP{guid: "g1", macs: macA}, machineFP{guid: "g1", macs: macB}, false},
		{"不同机器：Guid 不同", machineFP{guid: "g1", macs: macA}, machineFP{guid: "g2", macs: macA}, false},
		{"同机：网卡被禁用（当前无 MAC）", machineFP{guid: "g1", macs: macA}, machineFP{guid: "g1"}, true},
		{"无 Guid：同名同 MAC", machineFP{name: "PC-1", macs: macA}, machineFP{name: "PC-1", macs: macA}, true},
		{"无 Guid：同名但 MAC 不同（克隆机）", machineFP{name: "PC-1", macs: macA}, machineFP{name: "PC-1", macs: macB}, false},
		{"无 Guid：不同名", machineFP{name: "PC-1", macs: macA}, machineFP{name: "PC-2", macs: macA}, false},
		{"保存侧有 Guid 当前侧读不到（按名字+MAC）", machineFP{guid: "g1", macs: macA}, machineFP{name: "PC-1", macs: macA}, true},
	}
	for _, c := range cases {
		if got := fingerprintMatches(c.saved, c.cur); got != c.want {
			t.Errorf("%s：期望 %v，实际 %v", c.name, c.want, got)
		}
	}
}

// TestMachineIDKeepsSameMachine 验证指纹匹配时沿用原 ID。
func TestMachineIDKeepsSameMachine(t *testing.T) {
	dir := t.TempDir()
	const want = "0123456789abcdef0123456789abcdef"
	fp := machineFingerprint().String()
	if err := saveMachineID(filepath.Join(dir, "machine.id"), want, fp); err != nil {
		t.Fatal(err)
	}
	if got := machineIDIn(dir); got != want {
		t.Fatalf("同机应沿用原 ID：期望 %s，实际 %s", want, got)
	}
}

// TestMachineIDRegeneratesOnClone 验证"克隆机"（Guid 相同、MAC 不同）会重新生成 ID。
func TestMachineIDRegeneratesOnClone(t *testing.T) {
	fp := machineFingerprint()
	if len(fp.macs) == 0 {
		t.Skip("本机没有可用的物理网卡 MAC，无法构造克隆场景")
	}
	dir := t.TempDir()
	const oldID = "0123456789abcdef0123456789abcdef"
	// 构造一个与当前机器同 Guid、但 MAC 完全不同的指纹（模拟同传克隆的另一台机器）
	clone := machineFP{guid: fp.guid, name: fp.name, macs: []string{"02:00:00:00:00:01"}}
	if macsOverlapOrUnknown(fp.macs, clone.macs) {
		t.Skip("测试网卡 MAC 恰好与占位 MAC 冲突，跳过")
	}
	if err := saveMachineID(filepath.Join(dir, "machine.id"), oldID, clone.String()); err != nil {
		t.Fatal(err)
	}
	got := machineIDIn(dir)
	if got == oldID {
		t.Fatal("克隆机应重新生成 ID，不能沿用旧 ID")
	}
	// 重新生成后应写回本机指纹，下次启动保持稳定
	if again := machineIDIn(dir); again != got {
		t.Fatalf("重新生成后应保持稳定：%s != %s", got, again)
	}
}

// TestMachineIDRegeneratesOnLegacyFingerprint 验证旧格式指纹（只有 Guid）会触发换新 ID。
func TestMachineIDRegeneratesOnLegacyFingerprint(t *testing.T) {
	dir := t.TempDir()
	const oldID = "0123456789abcdef0123456789abcdef"
	legacy := "g:" + readMachineGUID()
	if legacy == "g:" {
		legacy = "n:PC-1|aa:bb:cc:dd:ee:01"
	}
	if err := saveMachineID(filepath.Join(dir, "machine.id"), oldID, legacy); err != nil {
		t.Fatal(err)
	}
	if got := machineIDIn(dir); got == oldID {
		t.Fatal("旧格式指纹应重新生成 ID")
	}
}

// TestDirWritable 验证可写性检测。
func TestDirWritable(t *testing.T) {
	if !dirWritable(t.TempDir()) {
		t.Fatal("临时目录应可写")
	}
}
