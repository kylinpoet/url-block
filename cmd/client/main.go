// 命令 client 是学生客户端入口：无需任何参数，双击即用。
//
// 行为：
//   - 单实例互斥：启动时检测本机已运行的客户端进程并强制结束，保证同一台机器
//     上只有一个客户端在接管系统代理与本地代理端口；
//   - 无参数运行：默认连接服务端 http://10.230.39.247:8777；
//   - 自守护：主进程转为看门狗，工作进程被结束后 2 秒内自动重新拉起。
package main

import (
	"log"
	"os"
	"os/exec"
	"strings"
	"time"

	"url-block/internal/rules"
	"url-block/internal/version"
)

const (
	// defaultProxyAddr 是本地拦截代理的监听地址。
	defaultProxyAddr = "127.0.0.1:8080"
	// defaultServerAddr 是默认服务端（教师机）地址，客户端无需任何参数即可连接。
	defaultServerAddr = "http://10.230.39.247:8777"

	pollInterval  = 30 * time.Second
	guardInterval = 2 * time.Second

	// proxyBindRetry / proxyBindWait：刚被结束的旧实例可能还没释放监听端口，
	// 此时重试若干次再放弃。
	proxyBindRetry = 10
	proxyBindWait  = time.Second

	// roleEnv / roleWorker 用于标记"工作进程"身份。
	// 工作进程由看门狗拉起，不参与互斥清理，避免误杀自己的父进程。
	roleEnv    = "URLBLOCK_ROLE"
	roleWorker = "worker"

	// envServer / envProxy 是可选的环境变量覆盖（特殊部署或自测时使用），
	// 正常分发时直接双击运行即可，无需任何参数。
	envServer = "URLBLOCK_SERVER"
	envProxy  = "URLBLOCK_PROXY"
)

// clientVersionStamp 引用版本戳变量，确保 build.ps1 通过 -ldflags 注入的
// "urlblock-client-version=<版本>" 标记保留在客户端可执行文件里（服务端据此识别安装包真实版本）。
var clientVersionStamp = version.ClientStamp

func main() {
	_ = clientVersionStamp
	log.SetFlags(log.LstdFlags)

	// 工作进程（由看门狗拉起）：直接干活，不做互斥清理。
	if os.Getenv(roleEnv) == roleWorker {
		setupLog(logFileName, "工作进程")
		runWorker(envOrDefault(envServer, defaultServerAddr), envOrDefault(envProxy, defaultProxyAddr))
		return
	}

	// 主进程（看门狗）：日志单独写一个文件，便于区分"客户端没起来"还是"连不上服务端"。
	setupLog(logSupervisorFile, "看门狗")

	serverAddr := envOrDefault(envServer, defaultServerAddr)
	proxyAddr := envOrDefault(envProxy, defaultProxyAddr)

	// 主进程：先结束掉本机此前残留的客户端实例，再拉起工作进程。
	killOtherInstances(os.Getpid())

	exe, err := os.Executable()
	if err != nil {
		log.Printf("[客户端] 获取自身路径失败，直接以工作模式运行: %v", err)
		runWorker(serverAddr, proxyAddr)
		return
	}
	cleanupOldExe(exe)

	cmd := startWorker(exe, serverAddr, proxyAddr)
	if cmd == nil {
		// 拉起失败则由本进程顶替工作进程
		log.Printf("[客户端] 工作进程拉起失败，本进程顶替执行")
		runWorker(serverAddr, proxyAddr)
		return
	}

	// 父进程退化为看门狗：周期检查子进程，被结束后重新拉起
	watch(cmd, exe, serverAddr, proxyAddr)
}

// envOrDefault 读取环境变量，为空时返回默认值。
func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// startWorker 以隐藏窗口方式拉起工作进程，返回已启动的命令（失败返回 nil）。
func startWorker(exe, serverAddr, proxyAddr string) *exec.Cmd {
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(),
		roleEnv+"="+roleWorker,
		envServer+"="+serverAddr,
		envProxy+"="+proxyAddr,
	)
	hideWindow(cmd)
	if err := cmd.Start(); err != nil {
		log.Printf("[客户端] 拉起工作进程失败: %v", err)
		return nil
	}
	return cmd
}

// watch 看门狗循环：子进程退出即重新拉起。
// 若工作进程因自动升级退出（存在 upgrade.pending 标记），先完成客户端文件替换再拉起新版本。
func watch(cmd *exec.Cmd, exe, serverAddr, proxyAddr string) {
	log.Printf("[客户端] 已拉起工作进程（PID %d），本进程转为看门狗监控", cmd.Process.Pid)
	for {
		err := cmd.Wait()
		if applyPendingUpdate(exe) {
			log.Printf("[客户端] 自动升级完成，看门狗即将拉起新版本")
		} else {
			log.Printf("[客户端] 工作进程退出（%v），%v 后自动重启", err, guardInterval)
		}
		time.Sleep(guardInterval)
		next := startWorker(exe, serverAddr, proxyAddr)
		if next == nil {
			log.Printf("[客户端] 重启失败，%v 后重试", guardInterval)
			time.Sleep(guardInterval)
			continue
		}
		cmd = next
		log.Printf("[客户端] 工作进程已重启（PID %d）", cmd.Process.Pid)
	}
}

// runWorker 工作模式：本地代理 + 规则轮询 + 自动接管系统代理。
func runWorker(serverAddr, proxyAddr string) {
	// 优先使用此前由服务端下发的地址（server.url），实现服务端迁移自动跟随
	if saved := loadSavedServerURL(); saved != "" {
		if saved != serverAddr {
			log.Printf("[客户端] 使用同目录 server.url 中的服务端地址 %s（替代内置默认 %s）", saved, serverAddr)
		} else {
			log.Printf("[客户端] 同目录 server.url 与内置默认地址一致：%s", saved)
		}
		serverAddr = saved
	} else {
		log.Printf("[客户端] 未发现同目录 server.url，使用内置默认服务端地址 %s", serverAddr)
	}
	id := machineID()
	log.Printf("[客户端] 启动（版本 %s）：代理 %s，服务端 %s，机器 %s，机器ID %s", version.Version, proxyAddr, serverAddr, machineName(), id[:8]+"...")
	if macs := machineMACs(); len(macs) > 0 {
		log.Printf("[客户端] 本机网卡 MAC：%s", strings.Join(macs, ", "))
	} else {
		log.Printf("[客户端] 未取到可用网卡 MAC（远程开机将不可用）")
	}
	status := NewClientStatus(serverAddr, id)
	if status.Elevated() {
		log.Printf("[客户端] 权限级别：管理员（远程控制可操作 regedit 等管理员窗口；UAC 安全桌面除外）")
	} else {
		log.Printf("[客户端] 权限级别：普通用户（远程控制无法操作 regedit / UAC 等管理员窗口；需管理员权限请见 README）")
	}

	// 自动把系统代理指向本地拦截代理，学生机无需手动配置
	if err := setSystemProxy(proxyAddr); err != nil {
		log.Printf("[客户端] 设置系统代理失败（不影响代理本身）: %v", err)
	} else {
		log.Printf("[客户端] 系统代理已设置为 %s", proxyAddr)
	}

	store, err := rules.NewStore("") // 客户端规则纯内存，由轮询器填充
	if err != nil {
		log.Fatalf("[客户端] 初始化规则存储失败: %v", err)
	}

	tracker := NewVisitTracker(serverAddr, id)
	blacklist := newProcBlacklist()
	procMon := NewProcessMonitor(serverAddr, id, blacklist)
	screenMon := NewScreenMonitor(serverAddr, id)
	screenMon.SetStatus(status)
	restrictMgr := NewRestrictionManager()
	inputClient := NewInputClient(serverAddr, id)
	inputClient.SetStatus(status)
	proxy := NewProxy(store)
	executor := NewExecutor(serverAddr, id)
	go status.Run()                // 异常状态上报（输入被拦截 / 抓屏失败 / 权限级别）
	go executor.Run()
	go tracker.Run()               // 访问网址上报
	go runBrowserScanLoop(tracker) // Chrome / Edge 地址栏网址采集
	go procMon.Run()               // 进程快照上报 + 进程黑名单查杀
	go screenMon.Run()             // 远程桌面图像抓屏上传（仅被监测时）
	go restrictMgr.Run()           // 机房常用封禁策略（注册表 / 防火墙）
	go inputClient.Run()           // 远程桌面控制输入（鼠标 / 键盘注入）
	poller := NewPoller(serverAddr, store, pollInterval, id, proxy, executor, tracker, procMon, blacklist, screenMon, restrictMgr, inputClient, status)
	go poller.Run()

	// 端口重试：刚结束的旧实例可能还没完全释放监听端口
	if err := proxy.ListenAndServeWithRetry(proxyAddr, proxyBindRetry, proxyBindWait); err != nil {
		log.Fatalf("[客户端] 代理退出: %v", err)
	}
}
