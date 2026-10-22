package main

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// machineID 返回本机唯一标识：随机生成并持久化到 machine.id 文件。
// 服务端以此识别每台学生机，实现单独放行/封禁。
//
// 关键设计：ID 与"本机指纹"绑定，而不是仅仅与文件绑定。
//
// 机房部署时教师常把整个目录（含 machine.id）复制到多台学生机，
// 若 ID 只跟着文件走，多台机器会共用同一个 ID，在服务端被合并成
// 同一条记录（表现为"只有一台能连上"）。因此文件里同时记录本机指纹，
// 启动时校验指纹：不匹配说明文件来自别的机器，自动重新生成 ID，
// 保证每台学生机在服务端都是独立的一条记录。
func machineID() string {
	dir := machineIDDir()
	idFile := filepath.Join(dir, "machine.id")
	fp := machineFingerprint()

	if data, err := os.ReadFile(idFile); err == nil {
		id, savedFP := parseMachineID(data)
		switch {
		case id == "":
			// 内容损坏，按新机器处理
		case savedFP == "":
			// 旧版本格式（只有 ID、没有指纹）：无法证明归属本机，重新生成
			log.Printf("[客户端] machine.id 为旧格式，无法确认是否属于本机，重新生成机器 ID")
		case savedFP != fp:
			// 指纹不匹配：文件是从其它机器复制来的，必须换新 ID
			log.Printf("[客户端] 检测到 machine.id 来自其它机器（指纹不匹配），已重新生成机器 ID")
		default:
			return id
		}
	}

	// 生成 16 字节随机 ID
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		log.Printf("[客户端] 生成机器 ID 失败: %v", err)
		return "unknown"
	}
	id := hex.EncodeToString(buf)
	if err := saveMachineID(idFile, id, fp); err != nil {
		log.Printf("[客户端] 保存 machine.id 失败（每次启动会生成新 ID）: %v", err)
	}
	return id
}

// machineIDDir 返回 machine.id 的存放目录：优先 exe 同目录，
// 目录不可写时退回 %LOCALAPPDATA%\urlblock。
// 退回是必要的：否则放在 Program Files 等只读位置时，
// ID 每次启动都变，服务端会不断新增僵尸记录。
func machineIDDir() string {
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		if dirWritable(dir) {
			return dir
		}
	}
	dir := filepath.Join(os.Getenv("LOCALAPPDATA"), "urlblock")
	if err := os.MkdirAll(dir, 0755); err == nil {
		return dir
	}
	return os.TempDir()
}

// dirWritable 检测目录是否可写（用于选择 machine.id 的存放位置）。
func dirWritable(dir string) bool {
	f, err := os.CreateTemp(dir, ".wtest-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return true
}

// parseMachineID 解析 machine.id 文件内容。
// 新格式为两行：第 1 行 ID，第 2 行本机指纹；旧格式只有 ID（指纹为空）。
func parseMachineID(data []byte) (id string, fingerprint string) {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) == 0 {
		return "", ""
	}
	id = strings.TrimSpace(lines[0])
	if len(id) < 8 || len(id) > 64 {
		return "", ""
	}
	if len(lines) > 1 {
		fingerprint = strings.TrimSpace(lines[1])
	}
	return id, fingerprint
}

// saveMachineID 写入 machine.id（ID + 指纹两行）。
func saveMachineID(path, id, fingerprint string) error {
	content := id + "\n" + fingerprint + "\n"
	return os.WriteFile(path, []byte(content), 0644)
}

// machineName 返回本机计算机名（如 DESKTOP-ABC123），随每次轮询上报给服务端，
// 便于教师在管理页按机器名识别学生机。取不到时回退到环境变量，再回退 "未知"。
func machineName() string {
	name := strings.TrimSpace(os.Getenv("COMPUTERNAME"))
	if name == "" {
		name = strings.TrimSpace(os.Getenv("HOSTNAME"))
	}
	if name == "" {
		if h, err := os.Hostname(); err == nil {
			name = strings.TrimSpace(h)
		}
	}
	// 限长 64 字符（按 rune），避免异常超长
	rs := []rune(name)
	if len(rs) > 64 {
		name = string(rs[:64])
	}
	if name == "" {
		name = "未知"
	}
	return name
}

// trimSpaceBytes 去掉字节切片首尾的空白字符。
func trimSpaceBytes(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && isSpaceByte(b[start]) {
		start++
	}
	for end > start && isSpaceByte(b[end-1]) {
		end--
	}
	return b[start:end]
}

// isSpaceByte 判断是否为空白字符。
func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\n' || c == '\r' || c == '\t'
}

// machineFingerprint 返回本机指纹：优先用 Windows 的 MachineGuid
//（每台机器唯一且稳定，不会因拔网线/禁用网卡而变化），
// 读不到时退回"计算机名 + 首个物理网卡 MAC"。
func machineFingerprint() string {
	if g := readMachineGUID(); g != "" {
		return "g:" + g
	}
	var sb strings.Builder
	sb.WriteString("n:")
	sb.WriteString(machineName())
	if macs := machineMACs(); len(macs) > 0 {
		sb.WriteString("|")
		sb.WriteString(macs[0])
	}
	return sb.String()
}

// readMachineGUID 读取 Windows 的 MachineGuid
// （注册表 HKLM\SOFTWARE\Microsoft\Cryptography）。读不到时返回空串，
// 调用方自动退回备用指纹。
func readMachineGUID() string {
	const keyPath = `SOFTWARE\Microsoft\Cryptography`
	const valueName = "MachineGuid"

	var h syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE,
		syscall.StringToUTF16Ptr(keyPath), 0,
		syscall.KEY_READ|syscall.KEY_WOW64_64KEY, &h); err != nil {
		return ""
	}
	defer syscall.RegCloseKey(h)

	var typ uint32
	var size uint32
	namePtr := syscall.StringToUTF16Ptr(valueName)
	if err := syscall.RegQueryValueEx(h, namePtr, nil, &typ, nil, &size); err != nil {
		return ""
	}
	if typ != syscall.REG_SZ || size == 0 || size > 512 {
		return ""
	}
	// REG_SZ 是 UTF-16LE 字符串，按 uint16 读取后再转成 Go 字符串。
	buf := make([]uint16, size/2+1)
	if err := syscall.RegQueryValueEx(h, namePtr, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size); err != nil {
		return ""
	}
	return syscall.UTF16ToString(buf)
}
