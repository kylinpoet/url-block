package server

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// sessionTTL 会话有效期：管理页长时间开着不刷新也不会掉线。
	sessionTTL = 12 * time.Hour
	// passwordRounds 口令哈希迭代次数（仅用标准库，无外部依赖）。
	passwordRounds = 20000
	// minPasswordLen 管理密码最短长度。
	minPasswordLen = 4
	// sessionSweepInterval 过期会话的惰性清理间隔。
	sessionSweepInterval = 30 * time.Minute
)

// authFile 是管理密码的持久化格式（<dir>/admin.json）。
// 只存加盐哈希，不存明文。
type authFile struct {
	Salt    string `json:"salt"`
	Hash    string `json:"hash"`
	Updated string `json:"updated,omitempty"`
}

// Auth 管理教师端的管理密码与会话令牌。
// 未设置密码时 Enabled() 为 false，路由层直接放行，兼容局域网直接访问的既有部署。
type Auth struct {
	mu       sync.Mutex
	file     string                  // admin.json 路径；为空则纯内存（重启后失效）
	salt     string                  // 十六进制盐
	hash     string                  // 十六进制口令哈希，空串表示未启用
	sessions map[string]time.Time    // token -> 过期时刻
	nextSweep time.Time              // 下次清理过期会话的时刻
}

// NewAuth 创建鉴权器（未启用密码）。
func NewAuth() *Auth {
	return &Auth{
		sessions:  make(map[string]time.Time),
		nextSweep: time.Now().Add(sessionSweepInterval),
	}
}

// SetFile 设置持久化文件并立即加载（服务端启动时调用）。
func (a *Auth) SetFile(file string) {
	a.mu.Lock()
	a.file = file
	a.mu.Unlock()
	a.load()
}

// Enabled 报告是否已启用管理密码。
func (a *Auth) Enabled() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hash != ""
}

// Verify 校验口令。口令为空或未启用密码时一律通过（保持兼容）。
func (a *Auth) Verify(password string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hash == "" {
		return true
	}
	return subtle.ConstantTimeCompare([]byte(a.hashPasswordLocked(password)), []byte(a.hash)) == 1
}

// SetPassword 设置或修改管理密码，并清空所有既有会话（强制重新登录）。
// 口令过短返回错误；file 为空时仅在内存生效。
func (a *Auth) SetPassword(password string) error {
	password = strings.TrimSpace(password)
	if len([]rune(password)) < minPasswordLen {
		return errPasswordTooShort
	}
	salt, err := randomHex(8)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.salt = salt
	a.hash = a.hashPasswordLocked(password)
	a.sessions = make(map[string]time.Time)
	a.nextSweep = time.Now().Add(sessionSweepInterval)
	a.saveLocked()
	return nil
}

// Login 校验口令并签发会话令牌。密码错误返回 ok=false。
func (a *Auth) Login(password string) (token string, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hash == "" {
		// 未启用密码：仍签发令牌，便于之后启用密码时前端逻辑统一
		token = randomHexLocked()
		a.sessions[token] = time.Now().Add(sessionTTL)
		return token, true
	}
	if subtle.ConstantTimeCompare([]byte(a.hashPasswordLocked(password)), []byte(a.hash)) != 1 {
		return "", false
	}
	token = randomHexLocked()
	a.sessions[token] = time.Now().Add(sessionTTL)
	return token, true
}

// Logout 使令牌立即失效（退出登录）。
func (a *Auth) Logout(token string) {
	if token == "" {
		return
	}
	a.mu.Lock()
	delete(a.sessions, token)
	a.mu.Unlock()
}

// ValidToken 报告令牌是否有效，并惰性清理过期会话。
func (a *Auth) ValidToken(token string) bool {
	if token == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hash == "" {
		return true // 未启用密码，放行
	}
	now := time.Now()
	exp, ok := a.sessions[token]
	if ok && now.Before(exp) {
		return true
	}
	if ok {
		delete(a.sessions, token)
	}
	if now.After(a.nextSweep) {
		for t, e := range a.sessions {
			if now.After(e) {
				delete(a.sessions, t)
			}
		}
		a.nextSweep = now.Add(sessionSweepInterval)
	}
	return false
}

// hashPasswordLocked 计算加盐迭代哈希（调用方需持有锁）。
func (a *Auth) hashPasswordLocked(password string) string {
	sum := sha256.Sum256([]byte(password + a.salt))
	for i := 1; i < passwordRounds; i++ {
		var next [32]byte
		h := sha256.New()
		h.Write(sum[:])
		h.Write([]byte(a.salt))
		copy(next[:], h.Sum(nil))
		sum = next
	}
	return hex.EncodeToString(sum[:])
}

// saveLocked 持久化（调用方需持有写锁）。失败仅忽略（内存态仍可用）。
func (a *Auth) saveLocked() {
	if a.file == "" {
		return
	}
	raw := authFile{Salt: a.salt, Hash: a.hash, Updated: time.Now().Format(time.RFC3339)}
	data, err := jsonMarshalIndent(raw)
	if err != nil {
		return
	}
	tmp := a.file + ".tmp"
	if os.WriteFile(tmp, data, 0600) != nil {
		return
	}
	_ = os.Rename(tmp, a.file)
}

// load 从持久化文件恢复管理密码。
func (a *Auth) load() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.file == "" {
		return
	}
	data, err := os.ReadFile(a.file)
	if err != nil {
		return
	}
	var raw authFile
	if jsonUnmarshal(data, &raw) != nil {
		return
	}
	a.salt, a.hash = raw.Salt, raw.Hash
	if a.hash != "" && a.salt == "" {
		a.hash = "" // 盐缺失则视为损坏，退回未启用
	}
}

// randomHex 生成 n 字节随机十六进制串。
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// randomHexLocked 同 randomHex，但调用方需持有 Auth 锁（rand.Read 本身线程安全，
// 单独拆出以便哈希/会话代码统一加锁调用）。
func randomHexLocked() string {
	s, err := randomHex(16)
	if err != nil {
		// crypto/rand 极少失败；退化为时间派生，保证不返回空令牌。
		return hex.EncodeToString([]byte(time.Now().Format(time.RFC3339Nano)))
	}
	return s
}