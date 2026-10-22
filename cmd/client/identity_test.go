package main

import (
	"os"
	"path/filepath"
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
	if fp1 != fp2 {
		t.Fatalf("指纹不稳定：%q != %q", fp1, fp2)
	}
	if fp1 == "" {
		t.Fatal("指纹不应为空")
	}
}

// TestDirWritable 验证可写性检测。
func TestDirWritable(t *testing.T) {
	if !dirWritable(t.TempDir()) {
		t.Fatal("临时目录应可写")
	}
}
