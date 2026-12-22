package main

import (
	"crypto/rand"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unsafe"
)

// machineID 返回本机唯一标识：随机生成并持久化到 machine.id 文件。
// 服务端以此识别每台学生机，实现单独放行/封禁。
//
// 关键设计：ID 与"本机指纹"绑定，而不是仅仅与文件绑定。
//
// 机房部署时教师常把整个目录（含 machine.id）复制/同传到多台学生机，
// 若 ID 只跟着文件走，多台机器会共用同一个 ID，在服务端被合并成
// 同一条记录（表现为"只有一台有效"）。因此文件里同时记录本机指纹，
// 启动时校验指纹：不匹配说明文件来自别的机器，自动重新生成 ID，
// 保证每台学生机在服务端都是独立的一条记录。
//
// 指纹必须包含**物理网卡 MAC**：同传/克隆的机房机器 Windows MachineGuid
// 往往相同（母盘没跑过 sysprep），只看 MachineGuid 会把克隆机误判成同一台；
// 而正常工作的局域网里 MAC 必然互不相同（否则 ARP 冲突、网络不通）。
func machineID() string {
	return machineIDIn(machineIDDir())
}

// machineIDIn 是 machineID 的实现，dir 为 machine.id 所在目录（便于测试）。
func machineIDIn(dir string) string {
	idFile := filepath.Join(dir, "machine.id")
	fp := machineFingerprint()

	if data, err := os.ReadFile(idFile); err == nil {
		id, savedFP := parseMachineID(data)
		saved, ok := parseFingerprint(savedFP)
		switch {
		case id == "":
			// 内容损坏，按新机器处理
		case savedFP == "":
			// 旧版本格式（只有 ID、没有指纹）：无法证明归属本机，重新生成
			log.Printf("[客户端] machine.id 为旧格式（无指纹），无法确认是否属于本机，重新生成机器 ID")
		case !ok:
			// 上一代指纹（只有 MachineGuid，不含网卡）：克隆机上无法区分，重新生成
			log.Printf("[客户端] machine.id 指纹为旧格式（不含网卡信息），重新生成机器 ID")
		case !fingerprintMatches(saved, fp):
			// 指纹不匹配：文件是从其它机器复制/同传来的，必须换新 ID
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
	if err := saveMachineID(idFile, id, fp.String()); err != nil {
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

// ---- 机器指纹 ----
//
// 指纹格式（v2，写入 machine.id 第 2 行）：
//
//	v2|g:<MachineGuid>|m:<mac1>,<mac2>,...
//	v2|n:<计算机名>|m:<mac1>,<mac2>,...   （读不到 MachineGuid 时退回）
//
// 字段说明：
//   - g: Windows MachineGuid（同传/克隆的机器可能相同，不能单独作为依据）；
//   - n: 计算机名（仅在读不到 MachineGuid 时使用）；
//   - m: 本机全部已启用物理网卡的 MAC（小写、排序、逗号分隔）。
//
// 没有 "v2|" 前缀的（如 "g:xxx"、"n:xxx|mac" 或空串）一律视为旧格式，
// 无法证明归属本机，启动时会重新生成机器 ID。

// fpVersionPrefix 是当前指纹格式的版本前缀。
const fpVersionPrefix = "v2|"

// machineFP 是解析后的机器指纹。
type machineFP struct {
	guid string   // Windows MachineGuid，读不到为空
	name string   // 计算机名（无 guid 时的备用标识）
	macs []string // 物理网卡 MAC（小写、去重、排序）
}

// String 序列化为写入 machine.id 的指纹串。
func (f machineFP) String() string {
	var sb strings.Builder
	sb.WriteString(fpVersionPrefix)
	if f.guid != "" {
		sb.WriteString("g:")
		sb.WriteString(f.guid)
	} else {
		sb.WriteString("n:")
		sb.WriteString(f.name)
	}
	if len(f.macs) > 0 {
		sb.WriteString("|m:")
		sb.WriteString(strings.Join(f.macs, ","))
	}
	return sb.String()
}

// machineFingerprint 采集本机指纹：MachineGuid（读不到则用计算机名）+ 全部物理网卡 MAC。
// MAC 排序后保存，网卡顺序（有线/无线谁先拿到 IPv4）变化不影响指纹。
func machineFingerprint() machineFP {
	f := machineFP{guid: readMachineGUID()}
	if f.guid == "" {
		f.name = machineName()
	}
	seen := make(map[string]bool)
	for _, mac := range physicalMACs() {
		mac = strings.ToLower(strings.TrimSpace(mac))
		if mac == "" || seen[mac] {
			continue
		}
		seen[mac] = true
		f.macs = append(f.macs, mac)
	}
	sort.Strings(f.macs)
	return f
}

// parseFingerprint 解析指纹串；没有 v2 前缀（旧格式）或内容为空时返回 ok=false。
func parseFingerprint(s string) (machineFP, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, fpVersionPrefix) {
		return machineFP{}, false
	}
	var f machineFP
	for _, part := range strings.Split(s[len(fpVersionPrefix):], "|") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "g:"):
			f.guid = strings.TrimSpace(part[2:])
		case strings.HasPrefix(part, "n:"):
			f.name = strings.TrimSpace(part[2:])
		case strings.HasPrefix(part, "m:"):
			for _, mac := range strings.Split(part[2:], ",") {
				if mac = strings.ToLower(strings.TrimSpace(mac)); mac != "" {
					f.macs = append(f.macs, mac)
				}
			}
		}
	}
	if f.guid == "" && f.name == "" && len(f.macs) == 0 {
		return machineFP{}, false
	}
	return f, true
}

// fingerprintMatches 判断已保存的指纹是否属于当前这台机器。
//
// 规则：
//  1. 双方都有 MachineGuid：Guid 必须相同，且两边都有 MAC 时至少有一个 MAC 重合
//     （克隆机 Guid 相同但 MAC 不同 → 判为不同机器）；
//  2. 任一方没有 MachineGuid：退回比较计算机名（双方都有名字时须相同），
//     两边都有 MAC 时至少有一个重合；
//  3. 某一方没有 MAC（如网卡被禁用/未识别）时，无法进一步校验，按前面已匹配的
//     部分放行，避免网卡临时不可用导致 ID 反复重建。
func fingerprintMatches(saved, cur machineFP) bool {
	if saved.guid != "" && cur.guid != "" {
		if !strings.EqualFold(saved.guid, cur.guid) {
			return false
		}
		return macsOverlapOrUnknown(saved.macs, cur.macs)
	}
	if saved.name != "" && cur.name != "" && !strings.EqualFold(saved.name, cur.name) {
		return false
	}
	return macsOverlapOrUnknown(saved.macs, cur.macs)
}

// macsOverlapOrUnknown：两边都有 MAC 时要求有交集；任一方没有 MAC 时返回 true。
func macsOverlapOrUnknown(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return true
	}
	set := make(map[string]bool, len(a))
	for _, m := range a {
		set[m] = true
	}
	for _, m := range b {
		if set[m] {
			return true
		}
	}
	return false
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
