package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// 远程命令执行的客户端部分：
// 服务端在长轮询载荷里下发命令 → 客户端排队执行 → 结果回传服务端。

const (
	// execTimeout 是单条命令的最长执行时间，超时强制结束进程树。
	execTimeout = 120 * time.Second
	// execMaxOutput 是单条命令输出的保留上限（字节）。
	execMaxOutput = 16 << 10
	// execQueueSize 是待执行命令队列长度。
	execQueueSize = 64
	// execReportRetry 是结果回传的重试次数（网络抖动时避免丢结果）。
	execReportRetry = 3
	// execReportTimeout 是单次结果回传的超时。
	execReportTimeout = 20 * time.Second
)

// execCommand 是服务端下发给本机的一条命令。
type execCommand struct {
	ID     string `json:"id"`
	TaskID string `json:"task_id"`
	Shell  string `json:"shell"`
	Text   string `json:"text"`
	// 以下字段仅"电源动作"（关机/重启）使用，普通命令为空。
	Kind  string `json:"kind"`
	Delay int    `json:"delay"`
	Force bool   `json:"force"`
}

// execReport 是回报给服务端的执行结果。
type execReport struct {
	ID         string `json:"id"`
	TaskID     string `json:"task_id"`
	CmdID      string `json:"cmd_id"`
	Output     string `json:"output"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error"`
}

// Executor 串行执行服务端下发的命令，并把结果回传服务端。
// 串行执行是刻意的：避免多条命令同时抢占系统资源，也便于在管理页看清先后顺序。
type Executor struct {
	serverURL atomic.Value // string，服务端地址（跟随服务端迁移）
	clientID  string
	client    *http.Client
	queue     chan execCommand
}

// NewExecutor 创建执行器。
func NewExecutor(serverURL, clientID string) *Executor {
	e := &Executor{
		clientID: clientID,
		client:   &http.Client{Timeout: execReportTimeout},
		queue:    make(chan execCommand, execQueueSize),
	}
	e.serverURL.Store(serverURL)
	return e
}

// SetServerURL 更新服务端地址（服务端迁移时跟随）。
func (e *Executor) SetServerURL(u string) {
	if u != "" {
		e.serverURL.Store(u)
	}
}

// Enqueue 把下发的命令放入执行队列（队列满则丢弃并记录日志，不阻塞轮询）。
func (e *Executor) Enqueue(cmds []execCommand) {
	for _, c := range cmds {
		select {
		case e.queue <- c:
		default:
			log.Printf("[客户端] 命令队列已满，丢弃命令 %s", c.ID)
		}
	}
}

// Run 执行循环（阻塞，建议放 goroutine）。
func (e *Executor) Run() {
	for c := range e.queue {
		e.runOne(c)
	}
}

// runOne 执行一条命令并回报结果。
func (e *Executor) runOne(c execCommand) {
	log.Printf("[客户端] 收到命令（%s）：%s", c.Shell, c.Text)
	start := time.Now()
	var out string
	var code int
	var errMsg string
	switch c.Kind {
	case "shutdown", "reboot":
		// 电源动作：不执行命令文本，改调系统 shutdown.exe
		out, code, errMsg = runPowerAction(c.Kind, c.Delay, c.Force)
	case "kill_process":
		// 进程管控：结束指定进程名的全部实例（逗号分隔）
		out, code, errMsg = killProcessesByName(splitComma(c.Text))
	case "close_url":
		// 关闭网址窗口：关闭正在显示该网址的 Chrome / Edge 窗口
		out, code, errMsg = closeURLWindows(c.Text)
	default:
		out, code, errMsg = runShellCommand(c.Shell, c.Text, execTimeout)
	}
	dur := time.Since(start).Milliseconds()
	rep := execReport{
		ID:         e.clientID,
		TaskID:     c.TaskID,
		CmdID:      c.ID,
		Output:     out,
		ExitCode:   code,
		DurationMS: dur,
		Error:      errMsg,
	}
	if err := e.report(rep); err != nil {
		// 回传失败不阻塞后续命令；服务端会在超时后把该命令重新排队下发。
		log.Printf("[客户端] 上报命令结果失败: %v", err)
	}
}

// report 把执行结果回传服务端（失败重试数次）。
func (e *Executor) report(rep execReport) error {
	body, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	u, _ := e.serverURL.Load().(string)
	if u == "" {
		return errNoServerURL
	}
	var lastErr error
	for i := 0; i < execReportRetry; i++ {
		resp, err := e.client.Post(u+"/api/exec/result", "application/json; charset=utf-8", bytes.NewReader(body))
		if err != nil {
			lastErr = err
			time.Sleep(time.Duration(i+1) * time.Second)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			return nil
		}
		lastErr = errHTTPStatus(resp.StatusCode)
		time.Sleep(time.Duration(i+1) * time.Second)
	}
	return lastErr
}

// splitComma 把逗号分隔的文本拆成去空白的片段。
func splitComma(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// errNoServerURL 表示尚未拿到服务端地址。
var errNoServerURL = &execError{"尚未获取到服务端地址"}

// errHTTPStatus 表示服务端返回了非 200。
type execError struct{ msg string }

func (e *execError) Error() string { return e.msg }

func errHTTPStatus(code int) error {
	return &execError{"服务端返回 HTTP " + itoa(code)}
}
