package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// 本文件实现客户端的"单实例互斥"：启动时发现本机已运行的客户端进程并强制结束，
// 保证同一台机器上只有一个客户端实例在接管系统代理与本地代理端口。
//
// 清理策略：
//  1. 优先用 PowerShell/CIM 查询进程（能拿到父进程号与可执行文件路径）；
//  2. PowerShell 不可用（被策略禁用等）时退化为 tasklist 按映像名查询；
//  3. 匹配范围为"与本程序同名"的进程（如 urlblock-client.exe），不论其所在目录；
//  4. 用 taskkill /F /T 结束进程树（/T 连同子进程一起结束），
//     并按"先父后子"的顺序结束，避免旧看门狗在被杀前又拉起工作进程；
//  5. 反复若干轮，直到没有残留进程为止（覆盖看门狗 2 秒的重启窗口）。

const (
	// killRounds 是清理轮数：看门狗重启间隔为 2 秒，轮数需覆盖该窗口。
	killRounds = 8
	// killRoundWait 是每轮清理之间的等待时间。
	killRoundWait = 500 * time.Millisecond
	// procQueryTimeout 是查询进程列表的超时时间。
	procQueryTimeout = 10 * time.Second
)

// procInfo 描述一个客户端进程。
type procInfo struct {
	pid  int
	ppid int
	path string
}

// killOtherInstances 结束除当前进程外的所有同名客户端进程。
func killOtherInstances(selfPID int) {
	image := selfImageName()
	if image == "" {
		return
	}
	for round := 0; round < killRounds; round++ {
		procs := listClientProcesses(image, selfPID)
		if len(procs) == 0 {
			return
		}
		for _, p := range killOrder(procs) {
			if p.path != "" {
				log.Printf("[客户端] 检测到已运行的客户端实例（PID %d，%s），正在结束", p.pid, p.path)
			} else {
				log.Printf("[客户端] 检测到已运行的客户端实例（PID %d），正在结束", p.pid)
			}
			taskkillTree(p.pid)
		}
		time.Sleep(killRoundWait)
	}
	log.Printf("[客户端] 警告：仍有旧实例未能结束，请检查权限或安全软件拦截")
}

// selfImageName 返回当前可执行文件的进程映像名（如 urlblock-client.exe）。
func selfImageName() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return strings.ToLower(filepath.Base(exe))
}

// listClientProcesses 列出需要清理的客户端进程（已排除自身）。
// 优先用 CIM 查询（可拿到父进程号，用于确定结束顺序），
// 失败则退化为 tasklist 按映像名查询。
func listClientProcesses(image string, selfPID int) []procInfo {
	procs := listByCIM(image)
	if procs == nil {
		procs = listByTasklist(image)
	}
	out := make([]procInfo, 0, len(procs))
	for _, p := range procs {
		if p.pid == selfPID || p.pid <= 0 {
			continue
		}
		out = append(out, p)
	}
	return out
}

// listByCIM 用 PowerShell/CIM 查询同名进程。
// 查询失败（PowerShell 不可用）时返回 nil，表示"换用备用方案"。
func listByCIM(image string) []procInfo {
	safe := strings.ReplaceAll(image, "'", "''")
	script := fmt.Sprintf(
		"Get-CimInstance Win32_Process -Filter \"Name='%s'\" | ForEach-Object { \"{0}`t{1}`t{2}\" -f $_.ProcessId, $_.ParentProcessId, $_.ExecutablePath }",
		safe)
	ctx, cancel := context.WithTimeout(context.Background(), procQueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var procs []procInfo
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		pid, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err1 != nil {
			continue
		}
		ppid, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err2 != nil {
			ppid = 0
		}
		path := ""
		if len(parts) >= 3 {
			path = strings.TrimSpace(parts[2])
		}
		procs = append(procs, procInfo{pid: pid, ppid: ppid, path: path})
	}
	return procs
}

// listByTasklist 是备用方案：按映像名列出进程（拿不到父进程号）。
func listByTasklist(image string) []procInfo {
	ctx, cancel := context.WithTimeout(context.Background(), procQueryTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "tasklist", "/FO", "CSV", "/NH", "/FI", "IMAGENAME eq "+image)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	r := csv.NewReader(strings.NewReader(string(out)))
	r.FieldsPerRecord = -1
	var procs []procInfo
	for {
		rec, err := r.Read()
		if err != nil {
			break
		}
		if len(rec) < 2 {
			continue
		}
		if name := strings.ToLower(strings.TrimSpace(rec[0])); name != image {
			continue
		}
		pid, err := strconv.Atoi(strings.TrimSpace(rec[1]))
		if err != nil {
			continue
		}
		procs = append(procs, procInfo{pid: pid, ppid: 0})
	}
	return procs
}

// killOrder 计算结束顺序：先结束"根"进程（父进程不在列表内的看门狗），
// 再结束其子孙，避免看门狗在被结束后又拉起工作进程。
func killOrder(procs []procInfo) []procInfo {
	set := make(map[int]procInfo, len(procs))
	for _, p := range procs {
		set[p.pid] = p
	}
	var depth func(pid, guard int) int
	depth = func(pid, guard int) int {
		if guard > 16 {
			return 0
		}
		p, ok := set[pid]
		if !ok {
			return 0
		}
		if p.ppid == 0 {
			return 1
		}
		d := depth(p.ppid, guard+1)
		if d == 0 {
			return 1
		}
		return d + 1
	}
	out := make([]procInfo, len(procs))
	copy(out, procs)
	// 深度小的是祖先（看门狗），先结束
	sort.SliceStable(out, func(i, j int) bool {
		return depth(out[i].pid, 0) < depth(out[j].pid, 0)
	})
	return out
}

// taskkillTree 强制结束进程及其子进程树。
// 失败不打印错误：进程可能已被同批次的 /T 连带结束，
// 是否真正清理干净由 killOtherInstances 的多轮复查判断。
func taskkillTree(pid int) {
	cmd := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(pid))
	hideWindow(cmd)
	_ = cmd.Run()
}
