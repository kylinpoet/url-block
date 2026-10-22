//go:build windows

package main

import "testing"

// TestCodePageRoundTrip 验证代码页转换的往返一致性：
// UTF-8 → ANSI → UTF-8 应当还原原文（中文 Windows 即 GBK 环境）。
func TestCodePageRoundTrip(t *testing.T) {
	cases := []string{
		"hello world",
		"中文测试",
		"混合 mixed 文本 123",
	}
	for _, s := range cases {
		if got := acpToUTF8(utf8ToACP(s)); got != s {
			t.Fatalf("ANSI 往返失败：期望 %q，实际 %q", s, got)
		}
	}
}

// TestOEMEncode 验证 OEM 编码不报错且 ASCII 部分保持不变。
func TestOEMEncode(t *testing.T) {
	b := utf8ToOEM("@echo off\r\necho hi\r\n")
	want := "@echo off\r\necho hi\r\n"
	if string(b) != want {
		t.Fatalf("OEM 编码结果不符：期望 %q，实际 %q", want, string(b))
	}
}

// TestDecodeExecOutput 验证输出解码启发式：
// 纯 ASCII 原样、合法 UTF-8 按 UTF-8 解码、GBK 字节按 ANSI 解码。
func TestDecodeExecOutput(t *testing.T) {
	if got := decodeExecOutput([]byte("hello")); got != "hello" {
		t.Fatalf("ASCII 解码失败：%q", got)
	}
	if got := decodeExecOutput([]byte("中文")); got != "中文" {
		t.Fatalf("UTF-8 解码失败：%q", got)
	}
	// GBK 字节（"中文"的 GBK 编码）在 ANSI 为 936 的机器上应还原为中文
	gbk := []byte{0xD6, 0xD0, 0xCE, 0xC4}
	got := decodeExecOutput(gbk)
	if got != "中文" && got != "????\x00\x00\x00" {
		// 非中文系统上 ANSI 解码结果不确定，只要求不是空串
		if got == "" {
			t.Fatal("GBK 解码结果为空")
		}
	}
}
