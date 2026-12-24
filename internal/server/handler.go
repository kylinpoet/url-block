// Package server 实现教师服务端：Web 管理页与规则下发 API。
package server

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"url-block/internal/rules"
	"url-block/internal/version"
)

//go:embed static
var adminFS embed.FS

// 学生管控模式。
const (
	ModeDefault  = "default"   // 跟随全局规则
	ModeBlockAll = "block_all" // 单独全禁
	ModeAllowAll = "allow_all" // 单独放行
)

const (
	// longPollWait 是长轮询挂起上限。
	// 必须小于机房网络里常见的 TCP 空闲超时（路由器/NAT 常见 60s），
	// 否则连接会被中间设备静默丢弃，客户端表现为"断线"。
	// 也必须小于 onlineWindow，否则挂起期间会被误判为离线。
	longPollWait = 30 * time.Second
	// keepAliveInterval 是长轮询挂起期间的响应保活间隔：
	// 周期性写入空白并 flush，避免中间设备因链路空闲而掐断连接。
	keepAliveInterval = 10 * time.Second
)

// errPasswordTooShort 表示管理密码过短。
var errPasswordTooShort = errors.New("管理密码至少 4 个字符")

// Server 是教师服务端。
type Server struct {
	store        *rules.Store
	addr         string
	changed      chan struct{} // 规则/学生管理变更广播（长轮询唤醒）
	changedM     sync.Mutex    // 保护 changed 的关闭重建
	students     *StudentRegistry
	auth         *Auth                // 管理密码与会话
	exec         *ExecRegistry        // 远程命令任务与结果
	wolBroadcast string               // 远程开机魔术包的广播地址
	procs        *ProcessRegistry     // 进程黑名单与学生机进程快照
	urls         *URLRegistry         // 学生机访问网址记录
	clientPkg    *clientPackage       // 待分发的客户端安装包（自动升级）
	screens      *ScreenRegistry      // 远程桌面图像监测（最新截图 + 监测订阅）
	restrict     *RestrictionRegistry // 机房常用封禁（系统策略开关）
	inputs       *InputHub            // 远程桌面控制输入通道（鼠标/键盘事件）
}

// New 创建服务端，addr 形如 ":8777"。
func New(store *rules.Store, addr string) *Server {
	return &Server{
		store:        store,
		addr:         addr,
		changed:      make(chan struct{}),
		students:     NewStudentRegistry(),
		auth:         NewAuth(),
		exec:         NewExecRegistry(),
		procs:        NewProcessRegistry(),
		urls:         NewURLRegistry(),
		screens:      NewScreenRegistry(),
		restrict:     NewRestrictionRegistry(),
		inputs:       NewInputHub(),
		wolBroadcast: defaultWOLBroadcast,
	}
}

// Restrict 暴露机房策略注册表（服务端启动时设置 restrictions.json 路径）。
func (s *Server) Restrict() *RestrictionRegistry { return s.restrict }

// Screens 暴露屏幕监测注册表。
func (s *Server) Screens() *ScreenRegistry { return s.screens }

// Procs 暴露进程注册表（服务端启动时设置 processes.json 路径）。
func (s *Server) Procs() *ProcessRegistry { return s.procs }

// URLs 暴露访问网址注册表。
func (s *Server) URLs() *URLRegistry { return s.urls }

// SetWOLBroadcast 设置远程开机魔术包的广播地址（留空恢复默认 255.255.255.255）。
func (s *Server) SetWOLBroadcast(addr string) {
	addr = strings.TrimSpace(addr)
	if addr == "" {
		addr = defaultWOLBroadcast
	}
	s.wolBroadcast = addr
}

// Students 暴露学生注册表供管理页 API 使用。
func (s *Server) Students() *StudentRegistry { return s.students }

// Auth 暴露鉴权器（服务端启动时设置 admin.json 路径）。
func (s *Server) Auth() *Auth { return s.auth }

// Exec 暴露命令任务注册表（服务端启动时设置 exec.json 路径）。
func (s *Server) Exec() *ExecRegistry { return s.exec }

// Handler 返回服务端路由。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	// 学生端与公开探测接口：客户端只带机器 ID，无管理密码，保持免鉴权
	mux.HandleFunc("GET /", s.handleAdmin)
	mux.HandleFunc("GET /api/rules", s.handleGetRules)
	mux.HandleFunc("GET /api/health", s.handleHealth)
	// 鉴权入口
	mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("POST /api/auth/password", s.requireAuth(s.handleAuthPassword))
	// 教师管理接口：全部要求有效会话（未启用密码时 requireAuth 直接放行）
	mux.HandleFunc("POST /api/rules", s.requireAuth(s.handleUpdateRules))
	mux.HandleFunc("GET /api/students", s.requireAuth(s.handleListStudents))
	mux.HandleFunc("POST /api/students/mode", s.requireAuth(s.handleStudentMode))
	mux.HandleFunc("POST /api/students/group", s.requireAuth(s.handleStudentGroup))
	mux.HandleFunc("POST /api/groups", s.requireAuth(s.handleGroups))
	mux.HandleFunc("POST /api/students/server-url", s.requireAuth(s.handleServerURL))
	// 远程命令执行：下发与查询需鉴权；客户端回报结果走公开接口（学生端无管理密码）
	mux.HandleFunc("POST /api/exec/dispatch", s.requireAuth(s.handleExecDispatch))
	mux.HandleFunc("GET /api/exec/tasks", s.requireAuth(s.handleExecTasks))
	mux.HandleFunc("POST /api/exec/clear", s.requireAuth(s.handleExecClear))
	mux.HandleFunc("POST /api/exec/result", s.handleExecResult)
	// 远程电源管理：远程开机（魔术包）/ 远程关机重启（电源动作）
	mux.HandleFunc("POST /api/power/wake", s.requireAuth(s.handlePowerWake))
	mux.HandleFunc("POST /api/power/action", s.requireAuth(s.handlePowerAction))
	mux.HandleFunc("POST /api/students/mac", s.requireAuth(s.handleStudentMAC))
	mux.HandleFunc("POST /api/students/delete", s.requireAuth(s.handleStudentDelete))
	// 机房布局（座位）管理：设置/自动排位/清空座位 + 布局参数（每行台数、行数）
	mux.HandleFunc("POST /api/students/layout", s.requireAuth(s.handleStudentLayout))
	// 客户端自动升级：元信息/下载免鉴权（学生端无管理密码）；唤醒检查需鉴权
	mux.HandleFunc("GET /api/client/latest", s.handleClientLatest)
	mux.HandleFunc("GET /api/client/download", s.handleClientDownload)
	mux.HandleFunc("POST /api/client/refresh", s.requireAuth(s.handleClientRefresh))
	// 学生端上报：进程快照与访问网址（免鉴权）
	mux.HandleFunc("POST /api/client/processes", s.handleClientProcesses)
	mux.HandleFunc("POST /api/client/urls", s.handleClientURLs)
	// 进程黑名单与批量结束进程
	mux.HandleFunc("GET /api/processes", s.requireAuth(s.handleProcesses))
	mux.HandleFunc("GET /api/processes/summary", s.requireAuth(s.handleProcessesSummary))
	mux.HandleFunc("POST /api/processes/blacklist", s.requireAuth(s.handleProcessBlacklist))
	mux.HandleFunc("POST /api/processes/system", s.requireAuth(s.handleProcessSystemProcs))
	mux.HandleFunc("POST /api/processes/kill", s.requireAuth(s.handleProcessKill))
	// 学生机访问网址与批量关闭窗口
	mux.HandleFunc("GET /api/urls", s.requireAuth(s.handleURLs))
	mux.HandleFunc("GET /api/urls/summary", s.requireAuth(s.handleURLsSummary))
	mux.HandleFunc("POST /api/urls/close", s.requireAuth(s.handleURLClose))
	// 不监控网址关键字列表（包含匹配，命中即不记录/不展示）
	mux.HandleFunc("GET /api/urls/ignore", s.requireAuth(s.handleURLIgnoreGet))
	mux.HandleFunc("POST /api/urls/ignore", s.requireAuth(s.handleURLIgnoreSet))
	// 远程桌面图像监测：客户端上传截图免鉴权；监测订阅与取画面需鉴权
	mux.HandleFunc("POST /api/client/screen", s.handleClientScreen)
	mux.HandleFunc("POST /api/screen/watch", s.requireAuth(s.handleScreenWatch))
	mux.HandleFunc("GET /api/screens", s.requireAuth(s.handleScreens))
	// 远程桌面控制：管理页下发鼠标/键盘事件；学生机长轮询领取
	mux.HandleFunc("POST /api/control/input", s.requireAuth(s.handleControlInput))
	mux.HandleFunc("POST /api/control/session", s.requireAuth(s.handleControlSession))
	mux.HandleFunc("GET /api/client/input", s.handleClientInput)
	// 学生端运行状态上报（输入被 UIPI/安全桌面拦截、抓屏失败、权限级别）
	mux.HandleFunc("POST /api/client/status", s.handleClientStatus)
	// 机房常用封禁（系统策略开关）
	mux.HandleFunc("GET /api/restrictions", s.requireAuth(s.handleGetRestrictions))
	mux.HandleFunc("POST /api/restrictions", s.requireAuth(s.handleSetRestrictions))
	return mux
}

// requireAuth 校验管理会话令牌。未启用管理密码时直接放行。
func (s *Server) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.auth.Enabled() {
			next(w, r)
			return
		}
		token := r.Header.Get("X-Auth-Token")
		if token == "" {
			token = bearerToken(r)
		}
		if !s.auth.ValidToken(token) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"请先登录管理页"}`))
			return
		}
		next(w, r)
	}
}

// bearerToken 兼容 Authorization: Bearer <token> 形式。
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}

// ---- 管理密码相关接口 ----

// handleAuthStatus 返回是否已启用密码与当前请求是否已登录（供管理页决定是否弹登录框）。
func (s *Server) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Auth-Token")
	if token == "" {
		token = bearerToken(r)
	}
	writeJSON(w, map[string]any{
		"enabled": s.auth.Enabled(),
		"authed":  s.auth.ValidToken(token),
	})
}

// authLoginRequest 是登录请求体。
type authLoginRequest struct {
	Password string `json:"password"`
}

// handleAuthLogin 校验密码并签发会话令牌。
func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req authLoginRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	token, ok := s.auth.Login(req.Password)
	if !ok {
		log.Printf("[服务端] 管理密码错误（来自 %s）", remoteIP(r))
		http.Error(w, `{"error":"密码错误"}`, http.StatusUnauthorized)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "token": token})
}

// handleAuthLogout 注销当前会话。
func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	token := r.Header.Get("X-Auth-Token")
	if token == "" {
		token = bearerToken(r)
	}
	s.auth.Logout(token)
	writeJSON(w, map[string]any{"ok": true})
}

// authPasswordRequest 是设置/修改管理密码的请求体。
type authPasswordRequest struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// handleAuthPassword 设置或修改管理密码；已启用密码时必须提供正确旧密码。
// 修改成功会清空所有会话，前端将自动退回登录框。
func (s *Server) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	var req authPasswordRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if s.auth.Enabled() && !s.auth.Verify(req.Old) {
		http.Error(w, `{"error":"原密码错误"}`, http.StatusForbidden)
		return
	}
	if err := s.auth.SetPassword(req.New); err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadRequest)
		return
	}
	log.Printf("[服务端] 管理密码已设置")
	writeJSON(w, map[string]any{"ok": true})
}

// ---- 机房分组 ----

// groupRequest 是分组增删改请求体。
// op 取值：create / rename / delete。
type groupRequest struct {
	Op      string `json:"op"`
	Name    string `json:"name"`
	NewName string `json:"new_name"`
}

// handleGroups 处理分组的创建、重命名与删除。
func (s *Server) handleGroups(w http.ResponseWriter, r *http.Request) {
	var req groupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	switch req.Op {
	case "create":
		if !s.students.AddGroup(req.Name) {
			http.Error(w, `{"error":"分组名无效或已存在"}`, http.StatusBadRequest)
			return
		}
	case "rename":
		if !s.students.RenameGroup(req.Name, req.NewName) {
			http.Error(w, `{"error":"分组不存在或新名称无效"}`, http.StatusBadRequest)
			return
		}
	case "delete":
		if !s.students.DeleteGroup(req.Name) {
			http.Error(w, `{"error":"分组不存在"}`, http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, `{"error":"未知操作"}`, http.StatusBadRequest)
		return
	}
	log.Printf("[服务端] 分组操作 %s: %s", req.Op, req.Name)
	// 分组只影响管理页展示，不进入客户端载荷，故不必唤醒长轮询
	writeJSON(w, map[string]any{"ok": true, "groups": s.students.Groups()})
}

// studentGroupRequest 是批量分配分组的请求体（group 为空串表示移出分组）。
type studentGroupRequest struct {
	IDs   []string `json:"ids"`
	Group string   `json:"group"`
}

// handleStudentGroup 把选中的学生机批量移入/移出某个机房分组。
func (s *Server) handleStudentGroup(w http.ResponseWriter, r *http.Request) {
	var req studentGroupRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	ids := mergeIDs(req.IDs)
	if len(ids) == 0 {
		http.Error(w, `{"error":"未选择学生机"}`, http.StatusBadRequest)
		return
	}
	n := s.students.SetGroups(ids, req.Group)
	if n == 0 {
		http.Error(w, `{"error":"学生机不存在"}`, http.StatusNotFound)
		return
	}
	log.Printf("[服务端] 已把 %d 台学生机分配到分组 %q", n, req.Group)
	writeJSON(w, map[string]any{"ok": true, "updated": n, "groups": s.students.Groups()})
}

// ListenAndServe 启动 HTTP 服务（阻塞）。
func (s *Server) ListenAndServe() error {
	go s.screenJanitor()
	go s.urlJanitor()
	log.Printf("[服务端] 监听 %s，管理页: http://本机IP%s/", s.addr, s.addr)
	if s.auth.Enabled() {
		log.Printf("[服务端] 管理密码已启用，管理页需登录")
	} else {
		log.Printf("[服务端] 尚未设置管理密码（同网段任何人可访问管理页）")
	}
	srv := &http.Server{
		Addr:    s.addr,
		Handler: s.Handler(),
		// ReadHeaderTimeout 防止半开连接占用；不设 WriteTimeout，
		// 否则会截断长轮询挂起连接（挂起上限 30s < 空闲超时 90s）。
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	return srv.ListenAndServe()
}

// handleAdmin 返回内置管理页。
// handleAdmin 提供管理页：`/` 返回 admin.html，`/admin.css` 与 `/js/*` 返回拆分出的样式与脚本。
// 管理页由多个静态文件组成（纯静态，无构建步骤，随 exe 一起 go:embed 打包）：
// admin.html 引用它们时带 `?v=<构建版本>`，服务端在此替换为实际版本号，
// 这样每次换新版本浏览器都会重新拉取，不会缓存旧的 css / js。
//
// 路径安全：http.ServeMux 在分发前已对路径做清洗（含 `..` 的路径会被折叠后再匹配），
// 因此这里拿到的 r.URL.Path 不会包含 `..`；再叠加下面对后缀与目录的白名单限制，
// 只会读出 static/ 下明确允许的三类文件。
func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	var name, contentType string
	switch {
	case path == "/":
		name, contentType = "static/admin.html", "text/html; charset=utf-8"
	case path == "/admin.css":
		name, contentType = "static/admin.css", "text/css; charset=utf-8"
	case strings.HasPrefix(path, "/js/") && strings.HasSuffix(path, ".js") && !strings.Contains(strings.TrimPrefix(path, "/js/"), "/"):
		// 只接受 /js/<文件名>.js 这一层，不允许再带子目录
		name, contentType = "static"+path, "application/javascript; charset=utf-8"
	default:
		http.NotFound(w, r)
		return
	}
	data, err := adminFS.ReadFile(name)
	if err != nil {
		http.Error(w, "管理页资源缺失", http.StatusInternalServerError)
		return
	}
	data = bytes.ReplaceAll(data, []byte("__BUILD_VERSION__"), []byte(version.Version))
	w.Header().Set("Content-Type", contentType)
	// 管理页资源随版本更新：允许缓存但在重新验证前不直接使用（版本号变化时 URL 本身也会变）
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

// rulesPayload 是 /api/rules 的响应结构。
// mode 是针对该学生机的管控模式；serverURL 非空表示服务端地址已迁移，
// 客户端应持久化并切换到新地址；commands 是待该机执行的远程命令。
type rulesPayload struct {
	Version int64    `json:"version"`
	Rules   []string `json:"rules"` // 当前生效模式对应的名单（客户端按此拦截/放行）
	// Blacklist / Whitelist 是两份相互独立的名单（管理页分别编辑与保存）；Rules 始终等于二者中当前模式的那份。
	Blacklist []string `json:"blacklist"`
	Whitelist []string `json:"whitelist"`
	// DisabledBlacklist / DisabledWhitelist 是名单内被取消勾选（停用）的规则：
	// 仍保留在名单里但不生效。客户端只接收 Rules（已过滤掉停用项），管理页用这两个字段渲染勾选状态。
	DisabledBlacklist []string `json:"disabled_blacklist"`
	DisabledWhitelist []string `json:"disabled_whitelist"`
	RuleMode          string   `json:"rule_mode"` // blacklist 拦截名单内网址；whitelist 仅放行名单内网址
	// URLIgnoreKeywords 是"不监控网址"关键字列表：客户端采集页面网址时命中即忽略（包含匹配、不区分大小写）。
	URLIgnoreKeywords []string             `json:"url_ignore_keywords"`
	Mode              string               `json:"mode,omitempty"`
	ServerURL         string               `json:"server_url,omitempty"`
	Commands          []execCommandPayload `json:"commands,omitempty"`
	// ProcessBlacklist 是进程名单条目（进程名 / kw:关键字）。黑名单模式下命中即结束；
	// 白名单模式下仅放行名单内的进程。
	// 不使用 omitempty：空数组也要下发，客户端才能据此解除全部管控。
	ProcessBlacklist []string `json:"process_blacklist"`
	// ProcessMode 是进程名单模式：blacklist（默认）/ whitelist。
	ProcessMode string `json:"process_mode"`
	// ProcessSystemList 是系统进程列表（进程白名单模式下默认放行，不受白名单限制）。
	ProcessSystemList []string `json:"process_system_list"`
	// ClientLatest 是最新客户端安装包信息，客户端版本较旧时自动下载升级。
	ClientLatest *clientLatestPayload `json:"client_latest,omitempty"`
	// ScreenWatch / ScreenInterval / ScreenRealtime / ScreenQuality：该机是否被管理页监测、
	// 刷新间隔秒数、是否处于远程控制实时模式、画面质量档位。
	ScreenWatch    bool   `json:"screen_watch,omitempty"`
	ScreenInterval int    `json:"screen_interval,omitempty"`
	ScreenRealtime bool   `json:"screen_realtime,omitempty"`
	ScreenQuality  string `json:"screen_quality,omitempty"`
	// Restrictions 是启用的机房常用封禁策略 key 列表（空数组表示全部解除）。
	Restrictions []string `json:"restrictions"`
}

// execCommandPayload 是下发给客户端的一条命令。
type execCommandPayload struct {
	ID     string `json:"id"`
	TaskID string `json:"task_id"`
	Shell  string `json:"shell"`
	Text   string `json:"text"`
	// 以下字段仅"电源动作"（关机/重启）使用，普通命令为空。
	Kind  string `json:"kind,omitempty"`
	Delay int    `json:"delay,omitempty"`
	Force bool   `json:"force,omitempty"`
}

// handleGetRules 下发规则。
// 普通轮询：带 version 且版本一致时返回 304（客户端兜底轮询用）。
// 长轮询：追加 wait=1 时，若版本一致则挂住连接，规则变更立即返回——
// 学生端"立即生效"的核心通道。挂起上限 longPollWait(30s)，期间每 10s 写一次
// 空白保活，避免路由器/NAT 空闲超时掐断连接；超时后返回最新完整载荷，
// 客户端立即重新挂起，保持"秒级生效 + 链路不闲置"。
// 客户端通过 id= 参数注册身份，服务端据此记录在线状态并下发个性模式。
func (s *Server) handleGetRules(w http.ResponseWriter, r *http.Request) {
	clientID := clientIDFromRequest(r)
	clientVersion := r.URL.Query().Get("cv")
	if clientID != "" {
		s.students.TouchInfo(clientID, remoteIP(r), nameFromRequest(r), macsFromRequest(r), clientVersion)
	}

	ver := s.store.Version()
	q := r.URL.Query().Get("version")
	var clientVer int64
	hasVer := false
	if q != "" {
		if v, ok := parseVersion(q); ok {
			clientVer, hasVer = v, true
		}
	}

	// 长轮询模式
	// 若该机还有待领取的命令，则不挂起连接，直接返回完整载荷（命令秒级送达）。
	hasCmd := s.exec.HasPending(clientID)
	if r.URL.Query().Get("wait") == "1" && hasVer && clientVer == ver && !hasCmd {
		s.longPoll(w, r)
		ver = s.store.Version()
		hasCmd = s.exec.HasPending(clientID)
	}

	if clientID != "" {
		s.students.TouchInfo(clientID, remoteIP(r), nameFromRequest(r), macsFromRequest(r), clientVersion) // 长轮询唤醒后也刷新在线时间
	}

	if hasVer && clientVer == ver && r.URL.Query().Get("wait") != "1" && !hasCmd {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	payload := rulesPayload{
		Version:           ver,
		Rules:             splitNonEmpty(s.store.RulesText()),
		Blacklist:         splitNonEmpty(s.store.BlacklistText()),
		Whitelist:         splitNonEmpty(s.store.WhitelistText()),
		DisabledBlacklist: s.store.DisabledRules(rules.ModeBlacklist),
		DisabledWhitelist: s.store.DisabledRules(rules.ModeWhitelist),
		URLIgnoreKeywords: s.urls.IgnoreKeywords(),
	}
	if clientID != "" {
		payload.Mode = s.students.Mode(clientID)
	}
	if u := s.students.ServerURL(); u != "" {
		payload.ServerURL = u
	}
	payload.RuleMode = s.store.Mode()
	// 只下发已勾选（启用）的进程名单条目：未勾选的不拦截、不下发
	payload.ProcessBlacklist = s.procs.ActiveBlacklist()
	payload.ProcessMode = s.procs.Mode()
	payload.ProcessSystemList = s.procs.SystemProcs()
	payload.Restrictions = s.restrict.List()
	if clientID != "" {
		if watching, interval, realtime, quality := s.screens.WatchState(clientID); watching {
			payload.ScreenWatch = true
			payload.ScreenInterval = interval
			payload.ScreenRealtime = realtime
			payload.ScreenQuality = quality
		}
	}
	if latest, ok := s.clientLatest(); ok {
		payload.ClientLatest = &latest
	}
	// 领取该机待执行的远程命令（领取后标记 running，超时未回结果会自动重排）
	if clientID != "" {
		for _, c := range s.exec.Claim(clientID) {
			payload.Commands = append(payload.Commands, execCommandPayload{
				ID:     c.ID,
				TaskID: c.TaskID,
				Shell:  c.Shell,
				Text:   c.Text,
				Kind:   c.Kind,
				Delay:  c.Delay,
				Force:  c.Force,
			})
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(payload)
}

// longPoll 挂起等待规则变更、最长 longPollWait。
// 一旦开始挂起就先提交 200 响应头并周期性写空白保活，因此结束后一律返回完整载荷。
func (s *Server) longPoll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	wait := s.waitChan()
	deadline := time.NewTimer(longPollWait)
	defer deadline.Stop()
	ticker := time.NewTicker(keepAliveInterval)
	defer ticker.Stop()

	for {
		select {
		case <-wait: // 规则/模式/地址变更，立即返回
			return
		case <-ticker.C: // 保活：写一个空白字符并推送，避免链路被空闲超时掐断
			if flusher != nil {
				if _, err := w.Write([]byte(" ")); err != nil {
					return // 客户端已断开
				}
				flusher.Flush()
			}
		case <-deadline.C: // 到期，让客户端重新挂起
			return
		case <-r.Context().Done(): // 客户端断开
			return
		}
	}
}

// updateRequest 是规则更新请求体。
// 新版管理页提交 blacklist / whitelist 两份独立名单；旧版管理页只提交 rules（单名单全文），
// 此时按旧语义归入当前模式对应的名单（兼容旧页面缓存）。mode 为空串表示沿用当前模式。
// disabled_blacklist / disabled_whitelist 是各名单内被取消勾选（停用）的规则，可不传（保持原状）。
type updateRequest struct {
	Rules             string    `json:"rules"` // 旧版：换行分隔的单名单全文
	Mode              string    `json:"mode"`  // blacklist / whitelist / open
	Blacklist         *[]string `json:"blacklist"`
	Whitelist         *[]string `json:"whitelist"`
	DisabledBlacklist *[]string `json:"disabled_blacklist"`
	DisabledWhitelist *[]string `json:"disabled_whitelist"`
}

// handleUpdateRules 接收管理页提交的黑/白名单、名单模式与规则勾选状态，持久化并下发。
func (s *Server) handleUpdateRules(w http.ResponseWriter, r *http.Request) {
	var req updateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Mode) != "" {
		if _, err := rules.NormalizeMode(req.Mode); err != nil {
			http.Error(w, `{"error":"无效的名单模式"}`, http.StatusBadRequest)
			return
		}
	}
	var err error
	if req.Blacklist != nil || req.Whitelist != nil {
		var bl, wl []string
		if req.Blacklist != nil {
			bl = *req.Blacklist
		}
		if req.Whitelist != nil {
			wl = *req.Whitelist
		}
		err = s.store.UpdateLists(strings.Join(bl, "\n"), strings.Join(wl, "\n"), req.Mode)
	} else {
		err = s.store.Update(req.Rules, req.Mode)
	}
	if err == nil {
		// 规则勾选状态与名单在同一次保存里一起提交：未勾选的规则保留在名单中但不生效
		var dbl, dwl []string
		if req.DisabledBlacklist != nil {
			dbl = *req.DisabledBlacklist
		}
		if req.DisabledWhitelist != nil {
			dwl = *req.DisabledWhitelist
		}
		err = s.store.SetDisabledLists(dbl, dwl)
	}
	if err != nil {
		log.Printf("[服务端] 网址名单保存失败: %v", err)
		http.Error(w, `{"error":"保存失败"}`, http.StatusInternalServerError)
		return
	}
	modeLabel := "黑名单模式"
	switch s.store.Mode() {
	case rules.ModeWhitelist:
		modeLabel = "白名单模式"
	case rules.ModeOpen:
		modeLabel = "开放模式"
	}
	log.Printf("[服务端] 网址名单已更新（%s），当前版本 v%d，黑名单 %d 条 / 白名单 %d 条，生效 %d 条",
		modeLabel, s.store.Version(),
		len(splitNonEmpty(s.store.BlacklistText())), len(splitNonEmpty(s.store.WhitelistText())),
		len(splitNonEmpty(s.store.RulesText())))
	s.notifyChanged() // 广播唤醒所有长轮询中的客户端，立即下发
	writeJSON(w, map[string]any{
		"ok":                 true,
		"version":            s.store.Version(),
		"rule_mode":          s.store.Mode(),
		"blacklist":          splitNonEmpty(s.store.BlacklistText()),
		"whitelist":          splitNonEmpty(s.store.WhitelistText()),
		"disabled_blacklist": s.store.DisabledRules(rules.ModeBlacklist),
		"disabled_whitelist": s.store.DisabledRules(rules.ModeWhitelist),
	})
}

// handleListStudents 返回学生机列表、分组顺序与当前对外地址（管理页轮询展示）。
func (s *Server) handleListStudents(w http.ResponseWriter, r *http.Request) {
	cols, rows := s.students.LayoutConfig()
	rooms := make(map[string]map[string]int)
	for g, c := range s.students.RoomLayouts() {
		rooms[g] = map[string]int{"cols": c.Cols, "rows": c.Rows}
	}
	writeJSON(w, map[string]any{
		"students":   s.students.List(),
		"groups":     s.students.Groups(),
		"server_url": s.students.ServerURL(),
		"layout": map[string]any{
			"cols":  cols,
			"rows":  rows,
			"rooms": rooms, // 各机房（分组）独立的布局参数
		},
		"server_version":     version.Version,
		"client_version":     version.Version, // 服务端同目录的客户端安装包版本（构建时与服务端一致）
		"client_available":   func() bool { _, ok := s.clientLatest(); return ok }(),
		"process_blacklist":  s.procs.Blacklist(),
		"blacklist_disabled": s.procs.DisabledList(),
		"process_mode":       s.procs.Mode(),
	})
}

// studentLayoutRequest 是机房布局（座位）管理请求体。
//
// Action 取值：
//   - "set"：把 ids 的座位设为 (row, col)；row/col 任一为 0 表示清除座位；
//   - "auto"：按 ids 的顺序自动排位，每行 cols 台，rows>0 时按固定行数铺满；
//     sort 指定组内排序依据（seq 登记先后 / ip 按 IP / name 按机器名）；
//   - "move"：把 id 指定的机器移动到 (row, col)（拖放用）；
//     目标座位为空则移入，被同组机器占用则与对方交换位置；
//   - "clear"：清除 ids 的座位；
//   - "config"：保存布局参数（每行台数 cols、排位行数 rows），
//     group 为空串表示保存为默认值，否则保存为该机房（分组）独立的布局。
type studentLayoutRequest struct {
	Action string   `json:"action"`
	IDs    []string `json:"ids"`
	ID     string   `json:"id"`
	Row    int      `json:"row"`
	Col    int      `json:"col"`
	Cols   int      `json:"cols"`
	Rows   int      `json:"rows"`
	Group  string   `json:"group"`
	Sort   string   `json:"sort"`
}

// handleStudentLayout 处理机房布局（座位）相关的批量操作。
func (s *Server) handleStudentLayout(w http.ResponseWriter, r *http.Request) {
	var req studentLayoutRequest
	if err := decodeJSONBody(r, &req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	switch req.Action {
	case "config":
		s.students.SetLayoutConfigFor(req.Group, req.Cols, req.Rows)
		cols, rows := s.students.LayoutConfigFor(req.Group)
		log.Printf("[服务端] 已保存机房 %q 的布局参数：每行 %d 台 × %d 排", req.Group, cols, rows)
		writeJSON(w, map[string]any{"ok": true, "cols": cols, "rows": rows, "group": req.Group})
		return
	case "set", "auto", "clear", "move":
	default:
		http.Error(w, `{"error":"无效的操作类型（set / auto / clear / move / config）"}`, http.StatusBadRequest)
		return
	}

	// move：单台机器移动/交换座位
	if req.Action == "move" {
		id := strings.TrimSpace(req.ID)
		if id == "" || !safeClientID(id) {
			http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
			return
		}
		if req.Row < 0 || req.Row > 64 || req.Col < 0 || req.Col > 64 {
			http.Error(w, `{"error":"座位超出范围（1~64）"}`, http.StatusBadRequest)
			return
		}
		if !s.students.MoveSeat(id, req.Row, req.Col) {
			http.Error(w, `{"error":"学生机不存在"}`, http.StatusNotFound)
			return
		}
		log.Printf("[服务端] 已把 %s 的座位移动到 %d-%d", id, req.Row, req.Col)
		writeJSON(w, map[string]any{"ok": true})
		return
	}

	ids := mergeIDs(req.IDs)
	if len(ids) == 0 {
		http.Error(w, `{"error":"未选择学生机"}`, http.StatusBadRequest)
		return
	}
	switch req.Action {
	case "set":
		n := s.students.SetSeats(ids, req.Row, req.Col)
		if n == 0 {
			http.Error(w, `{"error":"学生机不存在"}`, http.StatusNotFound)
			return
		}
		log.Printf("[服务端] 已设置 %d 台学生机座位为 %d-%d", n, req.Row, req.Col)
		writeJSON(w, map[string]any{"ok": true, "updated": n})
	case "auto":
		placed, unplaced := s.students.AutoSeatsSorted(ids, req.Cols, req.Rows, req.Sort)
		if placed+unplaced == 0 {
			http.Error(w, `{"error":"学生机不存在"}`, http.StatusNotFound)
			return
		}
		log.Printf("[服务端] 自动排位：%d 台已排位，%d 台未排位（每行 %d 台，按 %s 排序）", placed, unplaced, req.Cols, seatSortLabel(req.Sort))
		writeJSON(w, map[string]any{"ok": true, "placed": placed, "unplaced": unplaced})
	case "clear":
		n := s.students.ClearSeats(ids)
		writeJSON(w, map[string]any{"ok": true, "updated": n})
	}
}

// seatSortLabel 把自动排位的排序依据翻译成中文（日志用）。
func seatSortLabel(sortBy string) string {
	switch sortBy {
	case SeatSortIP:
		return "IP 地址"
	case SeatSortName:
		return "机器名"
	}
	return "登记先后"
}

// serverURLRequest 是下发服务端地址的请求体。
type serverURLRequest struct {
	ServerURL string `json:"server_url"`
}

// handleServerURL 设置服务端对外地址并广播，所有客户端将自动跟随迁移。
func (s *Server) handleServerURL(w http.ResponseWriter, r *http.Request) {
	var req serverURLRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if err := s.students.SetServerURL(req.ServerURL); err != nil {
		http.Error(w, `{"error":"地址格式无效"}`, http.StatusBadRequest)
		return
	}
	log.Printf("[服务端] 已下发服务端地址: %s", req.ServerURL)
	s.store.BumpVersion()
	s.notifyChanged()
	writeJSON(w, map[string]any{"ok": true})
}

// studentModeRequest 是设置学生机模式的请求体。
// ids 支持多选批量下发；id 为单台快捷方式（两者可同时出现，会合并去重）。
type studentModeRequest struct {
	ID   string   `json:"id"`
	IDs  []string `json:"ids"`
	Mode string   `json:"mode"`
}

// handleStudentMode 设置一台或多台学生机的管控模式（default/block_all/allow_all），
// 并广播唤醒长轮询连接，被改动的学生机立即生效。
func (s *Server) handleStudentMode(w http.ResponseWriter, r *http.Request) {
	var req studentModeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if !validMode(req.Mode) {
		http.Error(w, `{"error":"无效的模式"}`, http.StatusBadRequest)
		return
	}
	ids := mergeIDs(req.IDs, req.ID)
	if len(ids) == 0 {
		http.Error(w, `{"error":"未选择学生机"}`, http.StatusBadRequest)
		return
	}
	n := s.students.SetModes(ids, req.Mode)
	if n == 0 {
		http.Error(w, `{"error":"学生机不存在"}`, http.StatusNotFound)
		return
	}
	log.Printf("[服务端] 已设置 %d 台学生机模式为 %s", n, req.Mode)
	s.store.BumpVersion() // 版本变化让客户端被唤醒后能收到带 mode 的完整载荷
	s.notifyChanged()
	writeJSON(w, map[string]any{"ok": true, "updated": n})
}

// studentDeleteRequest 是删除学生机记录的请求体。
// ids 支持多选批量删除；id 为单台快捷方式（两者可同时出现，会合并去重）。
type studentDeleteRequest struct {
	ID  string   `json:"id"`
	IDs []string `json:"ids"`
}

// handleStudentDelete 删除学生机记录（清理名册中的僵尸条目）。
// 只删服务端名册，不影响客户端运行；该机下次上线仍会自动注册回来。
func (s *Server) handleStudentDelete(w http.ResponseWriter, r *http.Request) {
	var req studentDeleteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	ids := mergeIDs(req.IDs, req.ID)
	if len(ids) == 0 {
		http.Error(w, `{"error":"未选择学生机"}`, http.StatusBadRequest)
		return
	}
	n := s.students.Delete(ids)
	if n == 0 {
		http.Error(w, `{"error":"学生机不存在"}`, http.StatusNotFound)
		return
	}
	for _, id := range ids {
		s.procs.DropHost(id)
		s.urls.DropHost(id)
		s.screens.DropHost(id)
	}
	log.Printf("[服务端] 已删除 %d 台学生机记录", n)
	writeJSON(w, map[string]any{"ok": true, "deleted": n})
}

// ---- 远程命令执行 ----

// execDispatchRequest 是批量下发命令的请求体。
// ids 为目标学生机；shell 为 cmd / powershell；commands 为多行命令文本（每行一条）。
type execDispatchRequest struct {
	IDs      []string `json:"ids"`
	Shell    string   `json:"shell"`
	Commands string   `json:"commands"`
}

// handleExecDispatch 把命令批量下发给选中的学生机。
// 下发后广播唤醒长轮询，客户端秒级领取并执行。
func (s *Server) handleExecDispatch(w http.ResponseWriter, r *http.Request) {
	var req execDispatchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if !validExecShell(req.Shell) {
		http.Error(w, `{"error":"命令解释器无效（cmd / powershell）"}`, http.StatusBadRequest)
		return
	}
	ids := mergeIDs(req.IDs)
	if len(ids) == 0 {
		http.Error(w, `{"error":"未选择学生机"}`, http.StatusBadRequest)
		return
	}
	texts, err := parseExecTexts(req.Commands)
	if err != nil {
		http.Error(w, `{"error":"`+err.Error()+`"}`, http.StatusBadRequest)
		return
	}
	task := s.exec.Dispatch(ids, req.Shell, remoteIP(r), texts, s.students.NameOf)
	log.Printf("[服务端] 下发远程命令：%d 台 × %d 条（%s），来源 %s", len(ids), len(texts), req.Shell, remoteIP(r))
	s.store.BumpVersion() // 版本变化让客户端被唤醒后能收到带 commands 的完整载荷
	s.notifyChanged()
	writeJSON(w, map[string]any{
		"ok":       true,
		"task_id":  task.ID,
		"targets":  len(ids),
		"commands": len(texts),
	})
}

// handleExecTasks 返回命令任务与执行结果（管理页轮询展示）。
func (s *Server) handleExecTasks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"tasks": s.exec.Tasks()})
}

// handleExecClear 清空命令任务历史。
func (s *Server) handleExecClear(w http.ResponseWriter, r *http.Request) {
	s.exec.Clear()
	writeJSON(w, map[string]any{"ok": true})
}

// execResultRequest 是客户端回报的执行结果。
type execResultRequest struct {
	ID         string `json:"id"` // 机器 ID
	TaskID     string `json:"task_id"`
	CmdID      string `json:"cmd_id"`
	Output     string `json:"output"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error"`
}

// handleExecResult 接收客户端回报的命令执行结果（学生端无管理密码，故免鉴权）。
// 仅接受该机器自己名下的命令 ID，伪造他人结果无效。
func (s *Server) handleExecResult(w http.ResponseWriter, r *http.Request) {
	var req execResultRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"请求体格式错误"}`, http.StatusBadRequest)
		return
	}
	if !safeClientID(req.ID) || req.CmdID == "" {
		http.Error(w, `{"error":"参数无效"}`, http.StatusBadRequest)
		return
	}
	if !s.exec.Report(req.ID, req.CmdID, req.Output, req.ExitCode, req.DurationMS, req.Error) {
		http.Error(w, `{"error":"命令不存在或已完成"}`, http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]any{"ok": true})
}

// mergeIDs 合并单台 id 与多选 ids，去重并丢弃非法字符的 ID。
func mergeIDs(lists ...any) []string {
	var out []string
	seen := make(map[string]bool)
	add := func(id string) {
		if !safeClientID(id) || seen[id] {
			return
		}
		seen[id] = true
		out = append(out, id)
	}
	for _, v := range lists {
		switch t := v.(type) {
		case string:
			add(t)
		case []string:
			for _, id := range t {
				add(id)
			}
		}
	}
	return out
}

func validMode(m string) bool {
	return m == ModeDefault || m == ModeBlockAll || m == ModeAllowAll
}

// clientIDFromRequest 提取并校验客户端机器 ID（仅允许安全字符）。
func clientIDFromRequest(r *http.Request) string {
	id := r.URL.Query().Get("id")
	if !safeClientID(id) {
		return ""
	}
	return id
}

// safeClientID 校验机器 ID：非空、不超长、仅含字母数字与 - _。
func safeClientID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

// nameFromRequest 提取并清洗客户端上报的计算机名（允许中文，最多 32 字符）。
func nameFromRequest(r *http.Request) string {
	return cleanStudentName(r.URL.Query().Get("name"))
}

// macsFromRequest 提取客户端上报的网卡 MAC 列表（逗号分隔）。
// 客户端上报的 MAC 用于服务端"远程开机"发送 Wake-on-LAN 魔术包，
// 非法项直接丢弃，避免脏数据进入名册。
func macsFromRequest(r *http.Request) []string {
	raw := strings.TrimSpace(r.URL.Query().Get("mac"))
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.ToLower(strings.TrimSpace(p))
		if p == "" {
			continue
		}
		if _, err := parseMAC(p); err != nil {
			continue
		}
		out = append(out, p)
		if len(out) >= 4 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// cleanStudentName 去掉控制字符、限制长度并去除首尾空白。
func cleanStudentName(s string) string {
	rs := []rune(s)
	if len(rs) > 32 {
		rs = rs[:32]
	}
	out := make([]rune, 0, len(rs))
	for _, c := range rs {
		if c < 0x20 || c == 0x7f {
			continue
		}
		out = append(out, c)
	}
	return strings.TrimSpace(string(out))
}

// remoteIP 提取客户端来源 IP（去掉端口）。
func remoteIP(r *http.Request) string {
	host := r.RemoteAddr
	if i := len(host) - 1; i > 0 {
		for j := i; j >= 0; j-- {
			if host[j] == ':' {
				if !stringsContains(host[j:], "]") { // 不属于 IPv6 尾部
					host = host[:j]
				}
				break
			}
		}
	}
	return host
}

func stringsContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// notifyChanged 广播一次变更：关闭当前 channel 唤醒全部等待者，
// 然后换上新 channel 供下一轮长轮询使用。
func (s *Server) notifyChanged() {
	s.changedM.Lock()
	close(s.changed)
	s.changed = make(chan struct{})
	s.changedM.Unlock()
}

// waitChan 取当前变更广播 channel。
// 读写都受 changedM 保护：避免与 notifyChanged 的关闭重建产生数据竞争
// （Go 的 select 会读取 channel 字段，未加锁会触发 race）。
func (s *Server) waitChan() <-chan struct{} {
	s.changedM.Lock()
	ch := s.changed
	s.changedM.Unlock()
	return ch
}

// handleHealth 健康检查。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"status": "ok", "version": s.store.Version()})
}

// ---- 工具函数 ----

func parseVersion(s string) (int64, bool) {
	var v int64
	neg := false
	if s == "" {
		return 0, false
	}
	if s[0] == '-' {
		neg, s = true, s[1:]
	}
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int64(c-'0')
	}
	if neg {
		v = -v
	}
	return v, true
}

func splitNonEmpty(text string) []string {
	out := make([]string, 0)
	start := 0
	for i := 0; i <= len(text); i++ {
		if i == len(text) || text[i] == '\n' {
			line := text[start:i]
			for len(line) > 0 && (line[0] == ' ' || line[0] == '\t' || line[0] == '\r') {
				line = line[1:]
			}
			for len(line) > 0 && (line[len(line)-1] == ' ' || line[len(line)-1] == '\t' || line[len(line)-1] == '\r') {
				line = line[:len(line)-1]
			}
			if line != "" {
				out = append(out, line)
			}
			start = i + 1
		}
	}
	return out
}

var healthCheckCount atomic.Int64 // 保留：供后续监控扩展

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}
