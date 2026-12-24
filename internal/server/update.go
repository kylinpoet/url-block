package server

import (
	"crypto/sha256"
	"encoding/hex"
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

// clientPackage 管理待分发的客户端安装包（带 mtime 缓存，避免重复哈希/读取）。
type clientPackage struct {
	path string

	mu      sync.Mutex
	modTime time.Time
	size    int64
	sha     string
	ver     string // 从安装包内嵌版本标记解析出的实际客户端版本；旧版无标记时为空
}

// info 返回安装包摘要：SHA-256、大小，以及从安装包内嵌标记解析出的客户端版本（旧包为空）。
func (p *clientPackage) info() (sha string, size int64, pkgVersion string, ok bool) {
	if p.path == "" {
		return "", 0, "", false
	}
	st, err := os.Stat(p.path)
	if err != nil || st.IsDir() {
		return "", 0, "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sha != "" && p.modTime.Equal(st.ModTime()) && p.size == st.Size() {
		return p.sha, p.size, p.ver, true
	}
	data, err := os.ReadFile(p.path)
	if err != nil {
		return "", 0, "", false
	}
	sum := sha256.Sum256(data)
	p.sha = hex.EncodeToString(sum[:])
	p.size = int64(len(data))
	p.modTime = st.ModTime()
	p.ver = version.ParseClientStamp(data)
	return p.sha, p.size, p.ver, true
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
		_, _, pkgVer, _ := s.clientPkg.info()
		if pkgVer == "" {
			log.Printf("[服务端] 客户端安装包：%s（未识别到版本标记，旧版客户端；服务端版本 %s，%d 字节）", path, version.Version, st.Size())
			log.Printf("[服务端] 警告：请用与本次编译同批次的 urlblock-client.exe 替换安装包，否则客户端可能反复下载旧版本")
		} else {
			log.Printf("[服务端] 客户端安装包：%s（安装包版本 %s，服务端版本 %s，%d 字节）", path, pkgVer, version.Version, st.Size())
			if version.Compare(pkgVer, version.Version) != 0 {
				log.Printf("[服务端] 警告：客户端安装包版本（%s）与服务端版本（%s）不一致，请用同一次编译的 urlblock-client.exe 替换", pkgVer, version.Version)
			}
		}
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

// clientPackageVersion 返回安装包的"真实版本"：优先用安装包内嵌的版本标记；
// 旧版客户端（无标记）回落到服务端构建版本。
func (s *Server) clientPackageVersion(pkgVer string) string {
	if pkgVer != "" {
		return pkgVer
	}
	return version.Version
}

// clientLatest 返回当前可用的客户端升级信息；无安装包时 ok=false。
// 注意：version 用安装包内嵌版本（旧包回落服务端版本），保证下发的版本号与二进制一致。
func (s *Server) clientLatest() (clientLatestPayload, bool) {
	if s.clientPkg == nil {
		return clientLatestPayload{}, false
	}
	sha, size, pkgVer, ok := s.clientPkg.info()
	if !ok {
		return clientLatestPayload{}, false
	}
	return clientLatestPayload{Version: s.clientPackageVersion(pkgVer), SHA256: sha, Size: size}, true
}

// handleClientLatest 返回客户端安装包元信息（客户端/管理页均可查询，免鉴权）。
func (s *Server) handleClientLatest(w http.ResponseWriter, r *http.Request) {
	latest, ok := s.clientLatest()
	pkgVer := ""
	stamped := false
	if s.clientPkg != nil {
		if _, _, v, ok2 := s.clientPkg.info(); ok2 && v != "" {
			pkgVer = v
			stamped = true
		}
	}
	mismatch := ok && pkgVer != "" && version.Compare(pkgVer, version.Version) != 0
	writeJSON(w, map[string]any{
		"available":       ok,
		"server_version":  version.Version,
		"version":         latest.Version,
		"package_version": pkgVer,
		"stamped":         stamped,
		"mismatch":        mismatch,
		"sha256":          latest.SHA256,
		"size":            latest.Size,
	})
}

// handleClientDownload 下载客户端安装包（学生端无管理密码，免鉴权，与 /api/rules 一致）。
func (s *Server) handleClientDownload(w http.ResponseWriter, r *http.Request) {
	if s.clientPkg == nil || s.clientPkg.path == "" {
		http.Error(w, "客户端安装包不存在", http.StatusNotFound)
		return
	}
	if _, _, _, ok := s.clientPkg.info(); !ok {
		http.Error(w, "客户端安装包不存在", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="urlblock-client.exe"`)
	w.Header().Set("Cache-Control", "no-store")
	http.ServeFile(w, r, s.clientPkg.path)
}

// handleClientRefresh 立即唤醒全部客户端（让它们马上收到升级信息并开始升级）。
// 返回：在线台数、待升级台数、安装包版本等，管理页据此给出明确回执。
func (s *Server) handleClientRefresh(w http.ResponseWriter, r *http.Request) {
	s.store.BumpVersion()
	s.notifyChanged()
	latest, ok := s.clientLatest()
	online, outdated := 0, 0
	for _, st := range s.students.List() {
		if st.Online {
			online++
		}
		if ok && st.ClientVersion != "" && version.Compare(st.ClientVersion, latest.Version) < 0 {
			outdated++
		}
	}
	warning := ""
	if ok && s.clientPkg != nil {
		if _, _, pkgVer, ok2 := s.clientPkg.info(); ok2 && pkgVer == "" {
			warning = "客户端安装包未识别到版本标记（旧版客户端文件），请把本次编译的 urlblock-client.exe 复制到服务端同目录后重试"
		}
	}
	log.Printf("[服务端] 已唤醒客户端检查更新：在线 %d 台，待升级 %d 台（安装包版本 %s，可用=%v）", online, outdated, latest.Version, ok)
	writeJSON(w, map[string]any{
		"ok":        true,
		"available": ok,
		"version":   latest.Version,
		"online":    online,
		"outdated":  outdated,
		"warning":   warning,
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
