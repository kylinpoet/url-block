package server

import (
	"os"
	"path/filepath"
	"testing"

	"url-block/internal/rules"
	"url-block/internal/version"
)

// TestClientPackageVersionFromStamp 验证：服务端识别客户端安装包内嵌的版本标记，
// 下发的 client_latest.version 是安装包自身的版本（而不是服务端构建版本），
// 这样"只替换了服务端 exe、客户端安装包还是旧版"时不会误报新版本导致客户端反复下载旧包。
func TestClientPackageVersionFromStamp(t *testing.T) {
	oldServerVer := version.Version
	version.Version = "2026.12.23.1700"
	defer func() { version.Version = oldServerVer }()

	dir := t.TempDir()
	pkg := filepath.Join(dir, "urlblock-client.exe")
	// 模拟真实客户端二进制：同时包含默认 dev 字面量（后紧跟其它字符串）与 -X 注入的版本标记
	content := []byte("\x00urlblock-client-version=devuninitialized\x00...urlblock-client-version=2026.12.23.1600\x00tail")
	if err := os.WriteFile(pkg, content, 0644); err != nil {
		t.Fatal(err)
	}

	store, _ := rules.NewStore("")
	s := New(store, ":0")
	s.SetClientPackage(pkg)

	latest, ok := s.clientLatest()
	if !ok {
		t.Fatal("clientLatest 应可用")
	}
	if latest.Version != "2026.12.23.1600" {
		t.Fatalf("client_latest.version = %q，应为安装包内嵌版本 2026.12.23.1600", latest.Version)
	}
	if latest.Size != int64(len(content)) {
		t.Fatalf("size = %d，应为 %d", latest.Size, len(content))
	}

	// 旧版安装包（无版本标记）回落到服务端版本
	oldPkg := filepath.Join(dir, "old-client.exe")
	if err := os.WriteFile(oldPkg, []byte("legacy-client-without-stamp"), 0644); err != nil {
		t.Fatal(err)
	}
	s.SetClientPackage(oldPkg)
	latest, ok = s.clientLatest()
	if !ok || latest.Version != "2026.12.23.1700" {
		t.Fatalf("无标记安装包应回落服务端版本，实际 ok=%v version=%q", ok, latest.Version)
	}

	// 更新安装包内容后应重新解析（mtime/size 变化）
	if err := os.WriteFile(pkg, []byte("urlblock-client-version=2026.12.23.1800\x00"), 0644); err != nil {
		t.Fatal(err)
	}
	s.SetClientPackage(pkg)
	if latest, _ := s.clientLatest(); latest.Version != "2026.12.23.1800" {
		t.Fatalf("替换安装包后版本应更新为 2026.12.23.1800，实际 %q", latest.Version)
	}
}
