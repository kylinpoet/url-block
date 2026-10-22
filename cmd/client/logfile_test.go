package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestLogFileOverwriteAfterLimit 验证日志超过 100KB 上限后自动覆写，
// 且覆写标记会写入文件、当前这条日志不会丢失。
func TestLogFileOverwriteAfterLimit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "client.log")

	lf, err := openLogFile(path)
	if err != nil {
		t.Fatalf("打开日志失败: %v", err)
	}
	defer lf.Close()

	// 写入超过上限的日志
	chunk := strings.Repeat("A", 1024) + "\n"
	for i := 0; i < 200; i++ {
		if _, err := lf.Write([]byte(chunk)); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
	}
	if lf.size > logMaxSize*2 {
		t.Fatalf("覆写未生效，文件仍过大: %d", lf.size)
	}

	// 覆写标记应存在
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if !strings.Contains(string(data), "已自动覆写") {
		t.Fatal("缺少覆写标记")
	}
}

// TestLogFileOverwriteOnOpen 验证打开时已超限的文件会立即被覆写
//（避免上次运行结束时超限、之后无新写入导致文件一直滞留）。
func TestLogFileOverwriteOnOpen(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "client.log")

	// 预置一个超限文件
	big := strings.Repeat("B", logMaxSize+1024)
	if err := os.WriteFile(path, []byte(big), 0644); err != nil {
		t.Fatalf("预置文件失败: %v", err)
	}

	lf, err := openLogFile(path)
	if err != nil {
		t.Fatalf("打开日志失败: %v", err)
	}
	defer lf.Close()

	if lf.size > logMaxSize {
		t.Fatalf("打开时未覆写，文件仍过大: %d", lf.size)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if !strings.Contains(string(data), "已自动覆写") {
		t.Fatal("缺少覆写标记")
	}
}

// TestLogFileKeepsCurrentWrite 验证覆写发生时当前这条日志不丢失。
func TestLogFileKeepsCurrentWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "client.log")

	lf, err := openLogFile(path)
	if err != nil {
		t.Fatalf("打开日志失败: %v", err)
	}
	defer lf.Close()

	chunk := strings.Repeat("C", 1024) + "\n"
	for i := 0; i < 200; i++ {
		lf.Write([]byte(chunk))
	}
	// 最后一条关键日志
	lf.Write([]byte("关键日志标记\n"))

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if !strings.Contains(string(data), "关键日志标记") {
		t.Fatal("覆写后当前日志丢失")
	}
}
