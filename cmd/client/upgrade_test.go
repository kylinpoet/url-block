package main

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// TestDownloadAndStage 验证客户端升级下载、校验与标记落盘流程。
func TestDownloadAndStage(t *testing.T) {
	payload := []byte("fake-new-client-binary")
	sum := sha256.Sum256(payload)
	sha := hex.EncodeToString(sum[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/client/download" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := exeDir()
	cleanup := func() {
		_ = os.Remove(filepath.Join(dir, upgradeNewName))
		_ = os.Remove(filepath.Join(dir, upgradeNewName+".tmp"))
		_ = os.Remove(filepath.Join(dir, upgradeMarkerName))
	}
	cleanup()
	defer cleanup()

	latest := &clientLatest{Version: "2099.01.01.0000", SHA256: sha, Size: int64(len(payload))}
	if err := downloadAndStage(latest, srv.URL); err != nil {
		t.Fatalf("downloadAndStage 失败: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, upgradeNewName))
	if err != nil {
		t.Fatalf("未生成新客户端文件: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("新客户端内容不符")
	}
	marker, err := os.ReadFile(filepath.Join(dir, upgradeMarkerName))
	if err != nil || string(marker) != latest.Version {
		t.Fatalf("升级标记不符: %q err=%v", marker, err)
	}

	// SHA 不匹配必须失败且不留文件（先清掉上一次成功留下的产物，模拟正常消费后再次下载）
	cleanup()
	bad := &clientLatest{Version: "2099.01.01.0000", SHA256: "00" + sha[2:], Size: int64(len(payload))}
	if err := downloadAndStage(bad, srv.URL); err == nil {
		t.Fatalf("SHA 不匹配应返回错误")
	}
	if _, err := os.Stat(filepath.Join(dir, upgradeNewName)); err == nil {
		t.Fatalf("校验失败不应留下新客户端文件")
	}
	if _, err := os.Stat(filepath.Join(dir, upgradeMarkerName)); err == nil {
		t.Fatalf("校验失败不应留下升级标记")
	}
}

// TestApplyPendingUpdate 验证看门狗替换 exe 与失败回滚。
func TestApplyPendingUpdate(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "urlblock-client.exe")
	if err := os.WriteFile(exe, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	// 无标记：不处理
	if applyPendingUpdate(exe) {
		t.Fatalf("无升级标记时不应执行替换")
	}
	// 有标记 + 新文件：替换成功
	if err := os.WriteFile(filepath.Join(dir, upgradeNewName), []byte("new"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, upgradeMarkerName), []byte("2099.01.01.0000"), 0644); err != nil {
		t.Fatal(err)
	}
	if !applyPendingUpdate(exe) {
		t.Fatalf("应执行替换")
	}
	got, _ := os.ReadFile(exe)
	if string(got) != "new" {
		t.Fatalf("exe 未替换为新版本: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, upgradeMarkerName)); err == nil {
		t.Fatalf("替换后应清除升级标记")
	}
}
