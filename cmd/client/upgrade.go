package main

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

// 客户端自动升级：
//   - 服务端在规则载荷里附带 client_latest（版本、大小、SHA-256）；
//   - 客户端发现服务端版本比自身新，就下载新 exe 到同目录 urlblock-client.new.exe 并校验；
//   - 校验通过后写 upgrade.pending 并让工作进程退出；
//   - 看门狗（父进程）在重启工作进程前完成文件替换（旧 exe 改名 .old，新 exe 顶替），
//     再拉起新版本工作进程，实现静默热升级。

const (
	upgradeMarkerName = "upgrade.pending"
	upgradeNewName    = "urlblock-client.new.exe"
	upgradeOldSuffix  = ".old"
	upgradeRetryWait  = 10 * time.Minute
	upgradeHTTPWait   = 3 * time.Minute
)

// clientLatest 是服务端下发的客户端安装包信息。
type clientLatest struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
}

var upgradeState struct {
	mu          sync.Mutex
	running     bool
	lastAttempt time.Time
}

// exeDir 返回客户端可执行文件所在目录。
func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return "."
	}
	return filepath.Dir(exe)
}

// checkForUpgrade 在收到服务端载荷时调用：版本较旧则异步下载升级。
func checkForUpgrade(latest *clientLatest, serverURL string) {
	if latest == nil || strings.TrimSpace(latest.Version) == "" {
		return
	}
	if version.Compare(version.Version, latest.Version) >= 0 {
		return
	}
	upgradeState.mu.Lock()
	if upgradeState.running || time.Since(upgradeState.lastAttempt) < upgradeRetryWait {
		upgradeState.mu.Unlock()
		return
	}
	upgradeState.running = true
	upgradeState.lastAttempt = time.Now()
	upgradeState.mu.Unlock()

	go func() {
		defer func() {
			upgradeState.mu.Lock()
			upgradeState.running = false
			upgradeState.mu.Unlock()
		}()
		if err := downloadAndStage(latest, serverURL); err != nil {
			log.Printf("[客户端] 自动升级失败：%v（%v 后重试）", err, upgradeRetryWait)
			return
		}
		log.Printf("[客户端] 新版本 %s 已下载并校验通过，准备重启升级（当前 %s）", latest.Version, version.Version)
		time.Sleep(300 * time.Millisecond)
		os.Exit(0) // 工作进程退出，看门狗替换文件后拉起新版本
	}()
}

// downloadAndStage 下载新客户端到临时文件，校验大小与 SHA-256 后落盘并写升级标记。
func downloadAndStage(latest *clientLatest, serverURL string) error {
	dir := exeDir()
	tmpPath := filepath.Join(dir, upgradeNewName+".tmp")
	newPath := filepath.Join(dir, upgradeNewName)

	req, err := http.NewRequest(http.MethodGet, strings.TrimRight(serverURL, "/")+"/api/client/download", nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: upgradeHTTPWait}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return &execError{"下载客户端返回 HTTP " + itoa(resp.StatusCode)}
	}
	f, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), resp.Body)
	cerr := f.Close()
	if err != nil {
		os.Remove(tmpPath)
		return err
	}
	if cerr != nil {
		os.Remove(tmpPath)
		return cerr
	}
	if latest.Size > 0 && n != latest.Size {
		os.Remove(tmpPath)
		return &execError{"下载文件大小不符"}
	}
	if latest.SHA256 != "" && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), latest.SHA256) {
		os.Remove(tmpPath)
		return &execError{"下载文件校验失败（SHA-256 不匹配）"}
	}
	_ = os.Remove(newPath)
	if err := os.Rename(tmpPath, newPath); err != nil {
		os.Remove(tmpPath)
		return err
	}
	marker := filepath.Join(dir, upgradeMarkerName)
	if err := os.WriteFile(marker, []byte(latest.Version), 0644); err != nil {
		os.Remove(newPath)
		return err
	}
	return nil
}

// applyPendingUpdate 由看门狗在工作进程退出后调用：若存在升级标记与新 exe，则替换文件。
func applyPendingUpdate(exe string) bool {
	dir := filepath.Dir(exe)
	marker := filepath.Join(dir, upgradeMarkerName)
	newPath := filepath.Join(dir, upgradeNewName)
	if _, err := os.Stat(marker); err != nil {
		return false
	}
	if _, err := os.Stat(newPath); err != nil {
		os.Remove(marker)
		return false
	}
	oldPath := exe + upgradeOldSuffix
	_ = os.Remove(oldPath)
	if err := os.Rename(exe, oldPath); err != nil {
		log.Printf("[客户端] 升级替换失败（旧文件无法改名）: %v", err)
		return false
	}
	if err := os.Rename(newPath, exe); err != nil {
		_ = os.Rename(oldPath, exe) // 回滚
		log.Printf("[客户端] 升级替换失败（新文件无法就位）: %v", err)
		return false
	}
	_ = os.Remove(marker)
	log.Printf("[客户端] 客户端文件已替换为新版本，正在启动新版本工作进程")
	return true
}

// cleanupOldExe 清理上次升级留下的旧文件（看门狗启动时调用）。
func cleanupOldExe(exe string) {
	_ = os.Remove(exe + upgradeOldSuffix)
	_ = os.Remove(filepath.Join(filepath.Dir(exe), upgradeNewName+".tmp"))
}
