package main

import (
	"os/exec"
	"strconv"
	"time"
)

// 远程电源动作（关机 / 重启）的客户端实现。
//
// 服务端下发的是"电源动作"而不是普通命令文本，客户端据此调用系统 shutdown.exe：
//   - shutdown /s /t N 关机，shutdown /r /t N 重启；
//   - /t N 表示 N 秒后真正断电，命令本身立即返回，
//     因此客户端还有时间把执行结果回传服务端（服务端也能看到"已执行"）；
//   - /f 强制关闭正在运行的应用。

// powerActionTimeout 是电源动作命令自身的超时（shutdown.exe 会立即返回）。
const powerActionTimeout = 20 * time.Second

// runPowerAction 执行一次电源动作，返回合并后的输出、退出码与错误信息。
// kind 为 "shutdown"（关机）或 "reboot"（重启）；delay 为断电延时秒数。
func runPowerAction(kind string, delay int, force bool) (string, int, string) {
	cmd := exec.Command("shutdown", powerArgs(kind, delay, force)...)
	return runAndCollect(cmd, powerActionTimeout)
}

// powerArgs 生成 shutdown.exe 的命令行参数。
// delay 会被限制在 0~600 秒（shutdown.exe 自身也是这个范围）。
func powerArgs(kind string, delay int, force bool) []string {
	if delay < 0 {
		delay = 0
	}
	if delay > 600 {
		delay = 600
	}
	args := []string{"/s"}
	comment := "机房管控系统远程关机"
	if kind == "reboot" {
		args = []string{"/r"}
		comment = "机房管控系统远程重启"
	}
	args = append(args, "/t", strconv.Itoa(delay))
	if force {
		args = append(args, "/f")
	}
	args = append(args, "/c", comment)
	return args
}
