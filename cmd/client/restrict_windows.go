package main

import (
	"fmt"
	"log"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// 本文件实现"机房常用封禁"（系统策略开关）的客户端部分：
//   - 服务端在规则载荷里下发 restrictions（启用的策略 key 列表）；
//   - 客户端通过注册表写入用户策略（任务管理器/注册表编辑器/控制面板/命令提示符/运行）
//     与系统策略（U 盘），通过 netsh 关闭/恢复 Windows 防火墙；
//   - 每 8 秒校验一次注册表策略（防止学生手动改回），取消勾选时自动恢复默认设置。

var (
	advapi32DLL          = syscall.NewLazyDLL("advapi32.dll")
	procRegOpenKeyExW    = advapi32DLL.NewProc("RegOpenKeyExW")
	procRegCreateKeyExW  = advapi32DLL.NewProc("RegCreateKeyExW")
	procRegSetValueExW   = advapi32DLL.NewProc("RegSetValueExW")
	procRegDeleteValueW  = advapi32DLL.NewProc("RegDeleteValueW")
	procRegQueryValueExW = advapi32DLL.NewProc("RegQueryValueExW")
	procRegCloseKey      = advapi32DLL.NewProc("RegCloseKey")
)

const (
	hiveHKCU         = 0x80000001
	hiveHKLM         = 0x80000002
	regAccessSet     = 0x0002 // KEY_SET_VALUE
	regAccessQuery   = 0x0001 // KEY_QUERY_VALUE
	regTypeDWORD     = 4      // REG_DWORD
	policySystemKey  = `Software\Microsoft\Windows\CurrentVersion\Policies\System`
	policyExplorerKey = `Software\Microsoft\Windows\CurrentVersion\Policies\Explorer`
	usbStorKey       = `SYSTEM\CurrentControlSet\Services\USBSTOR`
)

// regPolicy 描述一项通过注册表实现的策略。
type regPolicy struct {
	key    string // 策略 key（与服务端一致）
	hive   uintptr
	subkey string
	value  string
	on     uint32
	// offMode：0 = 删除该值（恢复系统默认）；1 = 写入 off 值
	offMode int
	off     uint32
}

var regPolicies = []regPolicy{
	{key: "taskmgr", hive: hiveHKCU, subkey: policySystemKey, value: "DisableTaskMgr", on: 1},
	{key: "regedit", hive: hiveHKCU, subkey: policySystemKey, value: "DisableRegistryTools", on: 1},
	{key: "controlpanel", hive: hiveHKCU, subkey: policySystemKey, value: "NoControlPanel", on: 1},
	{key: "cmd", hive: hiveHKCU, subkey: policySystemKey, value: "DisableCMD", on: 1},
	{key: "run", hive: hiveHKCU, subkey: policySystemKey, value: "NoRun", on: 1},
	{key: "shutdown", hive: hiveHKCU, subkey: policyExplorerKey, value: "NoClose", on: 1},
	{key: "usb", hive: hiveHKLM, subkey: usbStorKey, value: "Start", on: 4, offMode: 1, off: 3},
}

// utf16Ptr 把字符串转为以 0 结尾的 UTF-16 指针（供注册表 API 使用）。
func utf16Ptr(s string) *uint16 {
	p, err := syscall.UTF16PtrFromString(s)
	if err != nil {
		return nil
	}
	return p
}

// regOpenKey 打开注册表键（需要指定访问权限）。
func regOpenKey(hive uintptr, subkey string, access uint32) (uintptr, bool) {
	sp := utf16Ptr(subkey)
	if sp == nil {
		return 0, false
	}
	var h uintptr
	r, _, _ := procRegOpenKeyExW.Call(hive, uintptr(unsafe.Pointer(sp)), 0, uintptr(access), uintptr(unsafe.Pointer(&h)))
	if r != 0 || h == 0 {
		return 0, false
	}
	return h, true
}

// regCreateKey 创建/打开注册表键（可写）。
func regCreateKey(hive uintptr, subkey string) (uintptr, bool) {
	sp := utf16Ptr(subkey)
	if sp == nil {
		return 0, false
	}
	var h uintptr
	var disp uint32
	r, _, _ := procRegCreateKeyExW.Call(hive, uintptr(unsafe.Pointer(sp)), 0, 0, 0,
		uintptr(regAccessSet|regAccessQuery), 0, uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&disp)))
	if r != 0 || h == 0 {
		return 0, false
	}
	return h, true
}

// regSetDWORD 写入 REG_DWORD 值。
func regSetDWORD(hive uintptr, subkey, value string, data uint32) error {
	h, ok := regCreateKey(hive, subkey)
	if !ok {
		return fmt.Errorf("打开/创建注册表键失败（可能权限不足）")
	}
	defer procRegCloseKey.Call(h)
	vp := utf16Ptr(value)
	if vp == nil {
		return fmt.Errorf("值名无效")
	}
	d := data
	r, _, _ := procRegSetValueExW.Call(h, uintptr(unsafe.Pointer(vp)), 0, regTypeDWORD,
		uintptr(unsafe.Pointer(&d)), 4)
	if r != 0 {
		return fmt.Errorf("写入注册表失败（错误码 %d，可能权限不足）", r)
	}
	return nil
}

// regDeleteValue 删除注册表值（值不存在视为成功）。
func regDeleteValue(hive uintptr, subkey, value string) error {
	h, ok := regOpenKey(hive, subkey, regAccessSet)
	if !ok {
		return nil
	}
	defer procRegCloseKey.Call(h)
	vp := utf16Ptr(value)
	if vp == nil {
		return nil
	}
	procRegDeleteValueW.Call(h, uintptr(unsafe.Pointer(vp)))
	return nil
}

// regQueryDWORD 读取 REG_DWORD 值；不存在或类型不符返回 false。
func regQueryDWORD(hive uintptr, subkey, value string) (uint32, bool) {
	h, ok := regOpenKey(hive, subkey, regAccessQuery)
	if !ok {
		return 0, false
	}
	defer procRegCloseKey.Call(h)
	vp := utf16Ptr(value)
	if vp == nil {
		return 0, false
	}
	var typ uint32
	var data uint32
	sz := uint32(4)
	r, _, _ := procRegQueryValueExW.Call(h, uintptr(unsafe.Pointer(vp)), 0,
		uintptr(unsafe.Pointer(&typ)), uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&sz)))
	if r != 0 || typ != regTypeDWORD {
		return 0, false
	}
	return data, true
}

// RestrictionManager 接收服务端下发的策略并应用/恢复。
type RestrictionManager struct {
	desired atomic.Value // []string
	applied []string
	mu      sync.Mutex
	lastLog map[string]time.Time
}

// NewRestrictionManager 创建策略管理器。
func NewRestrictionManager() *RestrictionManager {
	m := &RestrictionManager{lastLog: make(map[string]time.Time)}
	m.desired.Store([]string(nil))
	return m
}

// Set 由轮询器在收到服务端载荷时调用，保存期望启用的策略列表。
func (m *RestrictionManager) Set(keys []string) {
	cp := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != "" {
			cp = append(cp, k)
		}
	}
	m.desired.Store(cp)
}

func (m *RestrictionManager) desiredList() []string {
	if v, ok := m.desired.Load().([]string); ok {
		return v
	}
	return nil
}

func hasKey(list []string, key string) bool {
	for _, k := range list {
		if k == key {
			return true
		}
	}
	return false
}

func sameKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, k := range a {
		if !hasKey(b, k) {
			return false
		}
	}
	return true
}

// Run 应用与校验循环（阻塞，建议放 goroutine）。
func (m *RestrictionManager) Run() {
	ticker := time.NewTicker(1 * time.Second)
	defer ticker.Stop()
	var lastEnforce time.Time
	for range ticker.C {
		desired := m.desiredList()
		if !sameKeys(desired, m.applied) {
			m.applyDiff(desired)
		}
		if time.Since(lastEnforce) >= 8*time.Second {
			m.enforceRegistry(desired)
			lastEnforce = time.Now()
		}
	}
}

// applyDiff 把已应用策略调整为 desired：新增的启用，移除的恢复。
func (m *RestrictionManager) applyDiff(desired []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range regPolicies {
		want := hasKey(desired, p.key)
		had := hasKey(m.applied, p.key)
		if want == had {
			continue
		}
		if want {
			if err := regSetDWORD(p.hive, p.subkey, p.value, p.on); err != nil {
				m.logRate(p.key, "启用失败：%v", err)
			} else {
				log.Printf("[客户端] 机房封禁已启用：%s", p.key)
			}
		} else {
			if p.offMode == 1 {
				if err := regSetDWORD(p.hive, p.subkey, p.value, p.off); err != nil {
					m.logRate(p.key, "恢复失败：%v", err)
				} else {
					log.Printf("[客户端] 机房封禁已恢复：%s", p.key)
				}
			} else {
				_ = regDeleteValue(p.hive, p.subkey, p.value)
				log.Printf("[客户端] 机房封禁已恢复：%s", p.key)
			}
		}
	}
	// 防火墙：关闭/开启（netsh，耗时约 0.5~1 秒，仅在变化时执行）
	wantFw := hasKey(desired, "firewall")
	hadFw := hasKey(m.applied, "firewall")
	if wantFw != hadFw {
		state := "off"
		if !wantFw {
			state = "on"
		}
		if out, code, errMsg := runNetsh("advfirewall", "set", "allprofiles", "state", state); code != 0 {
			m.logRate("firewall", "设置防火墙状态失败（%s）：%s %s", state, errMsg, out)
		} else if wantFw {
			log.Printf("[客户端] 机房封禁已启用：firewall（Windows 防火墙已关闭）")
		} else {
			log.Printf("[客户端] 机房封禁已恢复：firewall（Windows 防火墙已开启）")
		}
	}
	m.applied = append([]string(nil), desired...)
}

// enforceRegistry 周期校验已启用策略的注册表值，防止被学生手动改回。
func (m *RestrictionManager) enforceRegistry(desired []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range regPolicies {
		if !hasKey(desired, p.key) {
			continue
		}
		cur, ok := regQueryDWORD(p.hive, p.subkey, p.value)
		if ok && cur == p.on {
			continue
		}
		if err := regSetDWORD(p.hive, p.subkey, p.value, p.on); err != nil {
			m.logRate(p.key, "校验重写失败：%v", err)
		}
	}
}

// runNetsh 执行 netsh 命令（隐藏窗口，15 秒超时）。
func runNetsh(args ...string) (string, int, string) {
	cmd := exec.Command("netsh", args...)
	return runAndCollect(cmd, 15*time.Second)
}

// logRate 同一策略的错误日志 30 秒最多一条。
func (m *RestrictionManager) logRate(key, format string, args ...any) {
	if t, ok := m.lastLog[key]; ok && time.Since(t) < 30*time.Second {
		return
	}
	m.lastLog[key] = time.Now()
	log.Printf("[客户端] 机房封禁 %s："+format, append([]any{key}, args...)...)
}
