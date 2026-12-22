package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"url-block/internal/version"
)

// 本文件实现"客户端自动升级"的服务端部分：
//   - 服务端同目录（或 -client 指定路径）下的 urlblock-client.exe 即为待分发的新客户端；
//   - /api/client/latest 返回客户端包版本、大小与 SHA-256；
//   - /api/client/download 提供二进制下载；
//   - /api/rules 载荷里带上 client_latest，客户端发现版本更新后自动下载、校验并热替换。

// clientPackage 管理待分发的客户端安装包（带 mtime 缓存，避免重复哈希）。
type clientPackage struct {
	path string

	mu      sync.Mutex
	modTime time.Time
	size    int64
	sha     string
}

func (p *clientPackage) info() (sha string, size int64, ok bool) {
	if p.path == "" {
		return "", 0, false
	}
	st, err := os.Stat(p.path)
	if err != nil || st.IsDir() {
		return "", 0, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sha != "" && p.modTime.Equal(st.ModTime()) && p.size == st.Size() {
		return p.sha, p.size, true
	}
	f, err := os.Open(p.path)
	if err != nil {
		return "", 0, false
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", 0, false
	}
	p.sha = hex.EncodeToString(h.Sum(nil))
	p.size = st.Size()
	p.modTime = st.ModTime()
	return p.sha, p.size, true
}

// clientLatestPayload 是下发给客户端的升级信息。
type clientLatestPayload struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

// SetClientPackage 设置待分发的客户端安装包路径。
func (s *Server) SetClientPackage(path string) {
	s.clientPkg = &clientPackage{path: path}
	if path == "" {
		return
	}
	if st, err := os.Stat(path); err == nil && !st.IsDir() {
		log.Printf("[服务端] 客户端安装包：%s（版本 %s，%d 字节）", path, version.Version, st.Size())
	} else {
		log.Printf("[服务端] 未找到客户端安装包 %s，客户端自动升级不可用（把新编译的 urlblock-client.exe 放到服务端同目录即可）", path)
	}
}

// DefaultClientPackagePath 返回默认的客户端安装包路径（服务端 exe 同目录）。
func DefaultClientPackagePath() string {
	exe, err := os.Executable()
	if err == nil {
		p := filepath.Join(filepath.Dir(exe), "urlblock-client.exe")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if wd, err := os.Getwd(); err == nil {
		p := filepath.Join(wd, "urlblock-client.exe")
		if _, err := os.Stat(p); err == nil {
			return p
		}
		return p
	}
	return "urlblock-client.exe"
}

// clientLatest 返回当前可用的客户端升级信息；无安装包时 ok=false。
func (s *Server) clientLatest() (clientLatestPayload, bool) {
	if s.clientPkg == nil {
		return clientLatestPayload{}, false
	}
	sha, size, ok := s.clientPkg.info()
	if !ok {
		return clientLatestPayload{}, false
	}
	return clientLatestPayload{Version: version.Version, SHA256: sha, Size: size}, true
}

// handleClientLatest 返回客户端安装包元信息（客户端/管理页均可查询，免鉴权）。
func (s *Server) handleClientLatest(w http.ResponseWriter, r *http.Request) {
	latest, ok := s.clientLatest()
	writeJSON(w, map[string]any{
		"available":      ok,
		"server_version": version.Version,
		"version":        latest.Version,
		"sha256":         latest.SHA256,
		"size":           latest.Size,
	})
}

// handleClientDownload 下载客户端安装包（学生端无管理密码，免鉴权，与 /api/rules 一致）。
func (s *Server) handleClientDownload(w http.ResponseWriter, r *http.Request) {
	if s.clientPkg == nil || s.clientPkg.path == "" {
		http.Error(w, "客户端安装包不存在", http.StatusNotFound)
		return
	}
	if _, _, ok := s.clientPkg.info(); !ok {
		http.Error(w, "客户端安装包不存在", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="urlblock-client.exe"`)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, s.clientPkg.path)
}

// handleClientRefresh 立即唤醒全部客户端（让它们马上收到升级信息并开始升级）。
func (s *Server) handleClientRefresh(w http.ResponseWriter, r *http.Request) {
	s.store.BumpVersion()
	s.notifyChanged()
	latest, ok := s.clientLatest()
	log.Printf("[服务端] 已唤醒全部客户端检查更新（最新版本 %s，可用=%v）", version.Version, ok)
	writeJSON(w, map[string]any{
		"ok":        true,
		"available": ok,
		"version":   latest.Version,
	})
}

// cleanBrowser 归一化浏览器标识（chrome / edge / web）。
func cleanBrowser(b string) string {
	switch strings.ToLower(strings.TrimSpace(b)) {
	case "chrome", "google chrome", "google-chrome":
		return "chrome"
	case "edge", "msedge", "microsoft edge":
		return "edge"
	case "http", "https", "web", "proxy":
		return "web"
	}
	return ""
}
