package server

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// 本文件实现"远程批量命令执行"的服务端部分：
// 教师在管理页勾选学生机 → 批量下发 PowerShell / cmd 命令 →
// 客户端领取后在学生机上执行 → 结果回传服务端 → 管理页展示并保留。
//
// 关键约束：
//   - 命令以"领取"方式交付：客户端在长轮询载荷里取走命令，服务端标记 running；
//     长时间无结果的 running 命令会被重新排队（客户端崩溃/断网可自愈）。
//   - 下发动作会 bump 规则版本并广播唤醒长轮询，客户端秒级领取。
//   - 任务与结果持久化到 exec.json，服务端重启后历史不丢。

// 支持的两种命令解释器。
const (
	ExecShellCmd        = "cmd"
	ExecShellPowerShell = "powershell"
	// ExecShellPower 是"电源动作"任务的标识（关机/重启），不是命令行解释器。
	ExecShellPower = "power"
	// ExecShellProcess 是"进程管控"任务（批量结束进程）。
	ExecShellProcess = "process"
	// ExecShellURL 是"关闭网址窗口"任务。
	ExecShellURL = "url"
)

// execActionTarget 是一次性动作任务里单个目标的动作文本（不同机器可不同）。
type execActionTarget struct {
	ClientID string
	Text     string
}

// 电源动作类型（ExecCommand.Kind）。
const (
	PowerKindShutdown = "shutdown" // 关机
	PowerKindReboot   = "reboot"   // 重启
)

const (
	// maxExecTexts 是单批最多下发的命令条数。
	maxExecTexts = 20
	// maxExecTextLen 是单条命令的最大长度（字符）。
	maxExecTextLen = 1024
	// maxExecOutput 是单条命令结果的输出上限（字节），超出截断。
	maxExecOutput = 16 << 10
	// maxExecTasks 是保留的历史任务数，超出丢弃最旧的。
	maxExecTasks = 30
	// execStaleAfter 是"已领取但长时间没有结果"的重排时间。
	execStaleAfter = 3 * time.Minute
)

// ExecCommand 是任务中一条命令在某台机器上的执行记录。
type ExecCommand struct {
	ID         string `json:"id"`
	TaskID     string `json:"task_id"`
	Shell      string `json:"shell"`
	Text       string `json:"text"`
	Index      int    `json:"index"`
	State      string `json:"state"` // pending / running / done / unknown
	ClientID   string `json:"client_id"`
	Output     string `json:"output,omitempty"`
	ExitCode   int    `json:"exit_code"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Time       string `json:"time,omitempty"`

	// 以下字段用于"电源动作"（关机/重启），普通命令为空。
	Kind    string `json:"kind,omitempty"`    // 空=普通命令；shutdown=关机；reboot=重启
	Delay   int    `json:"delay,omitempty"`   // 断电延时秒数
	Force   bool   `json:"force,omitempty"`   // 强制关闭应用
	NoRetry bool   `json:"no_retry,omitempty"`// 不自动重排（电源动作执行完即断电）

	dispatched time.Time // 领取时间（非导出，不持久化）
}

// ExecTarget 是任务中的一个执行目标（一台学生机）。
type ExecTarget struct {
	ClientID string        `json:"client_id"`
	Name     string        `json:"name"`
	State    string        `json:"state"` // pending / running / done
	Commands []*ExecCommand `json:"commands"`
}

// ExecTask 是一次批量下发。
type ExecTask struct {
	ID      string        `json:"id"`
	Created string        `json:"created"`
	Shell   string        `json:"shell"`
	By      string        `json:"by"`
	Texts   []string      `json:"texts"`
	Targets []*ExecTarget `json:"targets"`
	State   string        `json:"state"` // running / done
}

// execEntry 索引：命令 ID → 所在任务/目标/命令，用于结果回填。
type execEntry struct {
	task   *ExecTask
	target *ExecTarget
	cmd    *ExecCommand
}

// ExecRegistry 保存所有命令任务与执行结果。
type ExecRegistry struct {
	mu    sync.Mutex
	tasks []*ExecTask           // 按时间倒序：最新在前
	byCmd map[string]*execEntry  // 命令 ID 索引
	file  string                 // exec.json 持久化路径；为空则纯内存
}

// NewExecRegistry 创建命令任务注册表。
func NewExecRegistry() *ExecRegistry {
	return &ExecRegistry{byCmd: make(map[string]*execEntry)}
}

// SetFile 设置持久化文件并立即加载（服务端启动时调用）。
func (r *ExecRegistry) SetFile(file string) {
	r.mu.Lock()
	r.file = file
	r.mu.Unlock()
	r.load()
}

// Dispatch 创建一次批量下发：为每台目标机器的每条命令生成独立记录。
// shell 为 cmd / powershell；texts 为按序执行的命令文本。
func (r *ExecRegistry) Dispatch(ids []string, shell, by string, texts []string, nameOf func(string) string) *ExecTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retryStaleLocked()

	task := &ExecTask{
		ID:      randomExecID(),
		Created: time.Now().Format(time.RFC3339),
		Shell:   shell,
		By:      by,
		Texts:   append([]string(nil), texts...),
		State:   "running",
	}
	for _, id := range ids {
		name := ""
		if nameOf != nil {
			name = nameOf(id)
		}
		target := &ExecTarget{ClientID: id, Name: name, State: "pending"}
		for i, text := range texts {
			cmd := &ExecCommand{
				ID:       randomExecID(),
				TaskID:   task.ID,
				Shell:    shell,
				Text:     text,
				Index:    i,
				State:    "pending",
				ClientID: id,
			}
			target.Commands = append(target.Commands, cmd)
			r.byCmd[cmd.ID] = &execEntry{task: task, target: target, cmd: cmd}
		}
		task.Targets = append(task.Targets, target)
	}
	r.tasks = append([]*ExecTask{task}, r.tasks...)
	r.trimLocked()
	r.saveLocked()
	return task
}

// DispatchPower 下发一次"电源动作"（关机/重启）任务。
//
// 与普通命令的区别：
//   - 每台目标机只生成一条记录，Kind 标明动作类型，Delay 是断电延时秒数；
//   - 标记 NoRetry：动作执行后机器立刻断电，结果多半回传不上，
//     若像普通命令那样超时重排，就会出现"反复下发关机"的恶性循环；
//   - 超时无结果时状态置为 unknown（无响应），仅作记录，不再下发。
func (r *ExecRegistry) DispatchPower(ids []string, kind string, delay int, force bool, by string, nameOf func(string) string) *ExecTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retryStaleLocked()

	label := powerLabel(kind, delay, force)
	task := &ExecTask{
		ID:      randomExecID(),
		Created: time.Now().Format(time.RFC3339),
		Shell:   ExecShellPower,
		By:      by,
		Texts:   []string{label},
		State:   "running",
	}
	for _, id := range ids {
		name := ""
		if nameOf != nil {
			name = nameOf(id)
		}
		target := &ExecTarget{ClientID: id, Name: name, State: "pending"}
		cmd := &ExecCommand{
			ID:       randomExecID(),
			TaskID:   task.ID,
			Shell:    ExecShellPower,
			Text:     label,
			Index:    0,
			State:    "pending",
			ClientID: id,
			Kind:     kind,
			Delay:    delay,
			Force:    force,
			NoRetry:  true,
		}
		target.Commands = append(target.Commands, cmd)
		r.byCmd[cmd.ID] = &execEntry{task: task, target: target, cmd: cmd}
		task.Targets = append(task.Targets, target)
	}
	r.tasks = append([]*ExecTask{task}, r.tasks...)
	r.trimLocked()
	r.saveLocked()
	return task
}

// DispatchAction 下发一次性动作任务（结束进程 / 关闭网址窗口）。
// 每个目标可携带不同的动作文本（如每台机器要结束的进程名列表）；
// 与电源动作一样标记 NoRetry：动作只执行一次，超时无结果记为 unknown，不反复下发。
func (r *ExecRegistry) DispatchAction(shell, kind, label string, targets []execActionTarget, by string, nameOf func(string) string) *ExecTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retryStaleLocked()

	task := &ExecTask{
		ID:      randomExecID(),
		Created: time.Now().Format(time.RFC3339),
		Shell:   shell,
		By:      by,
		Texts:   []string{label},
		State:   "running",
	}
	for _, t := range targets {
		name := ""
		if nameOf != nil {
			name = nameOf(t.ClientID)
		}
		target := &ExecTarget{ClientID: t.ClientID, Name: name, State: "pending"}
		cmd := &ExecCommand{
			ID:       randomExecID(),
			TaskID:   task.ID,
			Shell:    shell,
			Text:     t.Text,
			Index:    0,
			State:    "pending",
			ClientID: t.ClientID,
			Kind:     kind,
			NoRetry:  true,
		}
		target.Commands = append(target.Commands, cmd)
		r.byCmd[cmd.ID] = &execEntry{task: task, target: target, cmd: cmd}
		task.Targets = append(task.Targets, target)
	}
	r.tasks = append([]*ExecTask{task}, r.tasks...)
	r.trimLocked()
	r.saveLocked()
	return task
}

// powerLabel 生成电源动作的显示文本（管理页展示用）。
func powerLabel(kind string, delay int, force bool) string {
	name := "远程关机"
	if kind == PowerKindReboot {
		name = "远程重启"
	}
	if force {
		name += "（强制）"
	}
	return fmt.Sprintf("%s（%d 秒后执行）", name, delay)
}

// HasPending 判断某台机器是否还有待领取的命令。
func (r *ExecRegistry) HasPending(clientID string) bool {
	if clientID == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retryStaleLocked()
	for _, t := range r.tasks {
		for _, tg := range t.Targets {
			if tg.ClientID != clientID {
				continue
			}
			for _, c := range tg.Commands {
				if c.State == "pending" {
					return true
				}
			}
		}
	}
	return false
}

// Claim 领取某台机器所有待执行的命令（标记为 running），返回可下发的命令副本。
// 领取后若长时间没有结果，retryStaleLocked 会把它重新排队。
func (r *ExecRegistry) Claim(clientID string) []*ExecCommand {
	if clientID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.retryStaleLocked()
	var out []*ExecCommand
	for _, t := range r.tasks {
		for _, tg := range t.Targets {
			if tg.ClientID != clientID {
				continue
			}
			for _, c := range tg.Commands {
				if c.State == "pending" {
					c.State = "running"
					c.dispatched = time.Now()
					out = append(out, &ExecCommand{
						ID:       c.ID,
						TaskID:   c.TaskID,
						Shell:    c.Shell,
						Text:     c.Text,
						Index:    c.Index,
						ClientID: c.ClientID,
						Kind:     c.Kind,
						Delay:    c.Delay,
						Force:    c.Force,
					})
				}
			}
		}
	}
	return out
}

// Report 回填一条命令的执行结果。cmdID 不存在或不属于该机器时返回 false。
func (r *ExecRegistry) Report(clientID, cmdID, output string, exitCode int, durationMS int64, errMsg string) bool {
	if clientID == "" || cmdID == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.byCmd[cmdID]
	if !ok || e.cmd.ClientID != clientID {
		return false
	}
	e.cmd.State = "done"
	e.cmd.Output = trimExecOutput(output)
	e.cmd.ExitCode = exitCode
	e.cmd.Error = errMsg
	e.cmd.DurationMS = durationMS
	e.cmd.Time = time.Now().Format(time.RFC3339)
	e.cmd.dispatched = time.Time{}
	e.target.State = execTargetState(e.target)
	e.task.State = execTaskState(e.task)
	r.saveLocked()
	return true
}

// Tasks 返回任务列表快照（含每条命令的执行结果）。
func (r *ExecRegistry) Tasks() []*ExecTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*ExecTask, 0, len(r.tasks))
	for _, t := range r.tasks {
		out = append(out, cloneExecTask(t))
	}
	return out
}

// Clear 清空全部任务与结果。
func (r *ExecRegistry) Clear() {
	r.mu.Lock()
	r.tasks = nil
	r.byCmd = make(map[string]*execEntry)
	r.saveLocked()
	r.mu.Unlock()
}

// retryStaleLocked 把"已领取但超时无结果"的命令重新排队（调用方需持有锁）。
// 电源动作（NoRetry）例外：机器执行完就断电，重排只会造成反复下发，
// 因此超时后直接标记为 unknown（无响应），仅作记录。
func (r *ExecRegistry) retryStaleLocked() {
	now := time.Now()
	changed := false
	for _, t := range r.tasks {
		for _, tg := range t.Targets {
			for _, c := range tg.Commands {
				if c.State == "running" && !c.dispatched.IsZero() && now.Sub(c.dispatched) > execStaleAfter {
					if c.NoRetry {
						c.State = "unknown"
						c.Error = "未收到结果（目标机可能已离线或已关闭）"
					} else {
						c.State = "pending"
					}
					c.dispatched = time.Time{}
					changed = true
				}
			}
			tg.State = execTargetState(tg)
		}
		t.State = execTaskState(t)
	}
	if changed {
		r.saveLocked()
	}
}

// trimLocked 只保留最近的 maxExecTasks 个任务。
func (r *ExecRegistry) trimLocked() {
	for len(r.tasks) > maxExecTasks {
		old := r.tasks[len(r.tasks)-1]
		r.tasks = r.tasks[:len(r.tasks)-1]
		for _, tg := range old.Targets {
			for _, c := range tg.Commands {
				delete(r.byCmd, c.ID)
			}
		}
	}
}

// execTargetState 根据命令状态推导目标（机器）的状态。
func execTargetState(t *ExecTarget) string {
	all, any, running, unknown := true, false, false, false
	for _, c := range t.Commands {
		any = true
		switch c.State {
		case "done":
		case "unknown":
			unknown = true
		case "running":
			running = true
		default:
			all = false
		}
	}
	switch {
	case !any:
		return "pending"
	case running:
		return "running"
	case !all:
		return "pending"
	case unknown:
		return "unknown"
	default:
		return "done"
	}
}

// execTaskState 根据各目标状态推导任务状态。
func execTaskState(t *ExecTask) string {
	for _, tg := range t.Targets {
		if tg.State != "done" && tg.State != "unknown" {
			return "running"
		}
	}
	return "done"
}

// cloneExecTask 深拷贝任务（避免把内部状态直接暴露给 JSON 编码与调用方）。
func cloneExecTask(t *ExecTask) *ExecTask {
	cp := &ExecTask{
		ID:      t.ID,
		Created: t.Created,
		Shell:   t.Shell,
		By:      t.By,
		Texts:   append([]string(nil), t.Texts...),
		State:   t.State,
	}
	for _, tg := range t.Targets {
		nt := &ExecTarget{ClientID: tg.ClientID, Name: tg.Name, State: tg.State}
		for _, c := range tg.Commands {
			nc := *c
			nc.dispatched = time.Time{}
			nt.Commands = append(nt.Commands, &nc)
		}
		cp.Targets = append(cp.Targets, nt)
	}
	return cp
}

// trimExecOutput 截断过长的输出，控制内存与传输体积。
func trimExecOutput(s string) string {
	if len(s) <= maxExecOutput {
		return s
	}
	return s[:maxExecOutput] + "\n…（输出过长已截断）"
}

// randomExecID 生成不可猜测的任务/命令 ID（客户端上报结果时需携带）。
func randomExecID() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("x%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// saveLocked 持久化（调用方需持有锁）。
func (r *ExecRegistry) saveLocked() {
	if r.file == "" {
		return
	}
	data, err := jsonMarshalIndent(struct {
		Tasks []*ExecTask `json:"tasks"`
	}{Tasks: r.tasks})
	if err != nil {
		return
	}
	tmp := r.file + ".tmp"
	if os.WriteFile(tmp, data, 0644) != nil {
		return
	}
	_ = os.Rename(tmp, r.file)
}

// load 从持久化文件恢复任务。
func (r *ExecRegistry) load() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.file == "" {
		return
	}
	data, err := os.ReadFile(r.file)
	if err != nil {
		return
	}
	st := struct {
		Tasks []*ExecTask `json:"tasks"`
	}{}
	if jsonUnmarshal(data, &st) != nil {
		return
	}
	r.tasks = nil
	r.byCmd = make(map[string]*execEntry)
	for _, t := range st.Tasks {
		if t == nil {
			continue
		}
		// 服务端重启后，之前"领取中"的命令重新排队，避免永久卡住。
		// 电源动作例外：机器多半已断电，重排会在学生机下次开机时再次关机，
		// 故直接标记为无响应，仅作记录。
		for _, tg := range t.Targets {
			for _, c := range tg.Commands {
				if c.State == "running" {
					if c.NoRetry {
						c.State = "unknown"
						c.Error = "未收到结果（目标机可能已离线或已关闭）"
					} else {
						c.State = "pending"
					}
				}
			}
			tg.State = execTargetState(tg)
		}
		t.State = execTaskState(t)
		r.tasks = append(r.tasks, t)
		for _, tg := range t.Targets {
			for _, c := range tg.Commands {
				r.byCmd[c.ID] = &execEntry{task: t, target: tg, cmd: c}
			}
		}
	}
	r.trimLocked()
}

// validExecShell 校验命令解释器。
func validExecShell(s string) bool {
	return s == ExecShellCmd || s == ExecShellPowerShell
}

// parseExecTexts 把多行命令文本拆成命令列表，并做条数与长度限制。
func parseExecTexts(text string) ([]string, error) {
	lines := splitNonEmpty(text)
	if len(lines) == 0 {
		return nil, fmt.Errorf("命令为空")
	}
	if len(lines) > maxExecTexts {
		return nil, fmt.Errorf("单批最多 %d 条命令", maxExecTexts)
	}
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		if len([]rune(l)) > maxExecTextLen {
			return nil, fmt.Errorf("单条命令不能超过 %d 个字符", maxExecTextLen)
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("命令为空")
	}
	return out, nil
}
