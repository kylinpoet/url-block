package main

import (
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
)

// 客户端日志文件。
//
// 客户端以 -H windowsgui 编译，运行期没有可见控制台，进程崩溃、被杀、
// 连不上服务端时没有任何现场信息可查。日志文件是唯一的排障手段：
// 教师在学生机上打开 exe 同目录的 client.log 即可看到完整运行轨迹。
//
// 角色分工（父进程与工作进程各写各的文件，避免两个进程抢写同一文件）：
//   - client.log          工作进程日志：连接服务端、规则同步、拦截记录、远程命令
//   - client-supervisor.log 看门狗日志：拉起工作进程、工作进程退出与自动重启
const (
	logFileName       = "client.log"
	logSupervisorFile = "client-supervisor.log"
	logTempDirName    = "urlblock-client"
	// logMaxSize 是日志文件上限（100KB）。超出后直接覆写主文件
	//（清空重写，不保留 .1 备份），保证磁盘占用恒定、不无限增长。
	logMaxSize = 100 << 10
)

// logFile 是写日志文件的自定义 Writer：带 100KB 上限，超限自动覆写。
// log 包自身已串行化写入，这里再加锁是为了兼容覆写时的文件句柄替换。
type logFile struct {
	mu   sync.Mutex
	f    *os.File
	path string
	size int64
}

// setupLog 初始化日志输出：写入 exe 同目录的日志文件。
// exe 目录不可写时（如放在 Program Files 下）自动退回 %TEMP%\urlblock-client。
func setupLog(fileName, role string) {
	path, err := logFilePath(fileName)
	if err != nil {
		// 连日志文件都建不出来时，放弃落盘（log 包会忽略写入错误）
		log.SetOutput(io.Discard)
		return
	}
	lf, err := openLogFile(path)
	if err != nil {
		log.SetOutput(io.Discard)
		return
	}
	if stderrIsConsole() {
		// 从命令行手动运行时同时输出到控制台，便于实时观察
		log.SetOutput(io.MultiWriter(lf, os.Stderr))
	} else {
		log.SetOutput(lf)
	}
	log.Printf("[客户端] 日志文件：%s", path)
	log.Printf("[客户端] 进程启动（角色：%s，PID %d）", role, os.Getpid())
}

// logFilePath 返回日志文件路径：优先 exe 同目录，其次 %TEMP%\urlblock-client。
func logFilePath(name string) (string, error) {
	var dirs []string
	if exe, err := os.Executable(); err == nil {
		dirs = append(dirs, filepath.Dir(exe))
	}
	dirs = append(dirs, filepath.Join(os.TempDir(), logTempDirName))

	var lastErr error
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if err := os.MkdirAll(d, 0755); err != nil {
			lastErr = err
			continue
		}
		p := filepath.Join(d, name)
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			lastErr = err
			continue
		}
		_ = f.Close()
		return p, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("无可用日志目录")
	}
	return "", lastErr
}

// openLogFile 以追加方式打开日志文件；空文件写入 UTF-8 BOM，
// 保证记事本等工具按 UTF-8 显示中文。
//
// 若文件已超过上限（例如上次运行结束时日志就超了、之后没有新写入），
// 打开时立即覆写，避免超限文件一直滞留在磁盘上。
func openLogFile(path string) (*logFile, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return nil, err
	}
	lf := &logFile{f: f, path: path, size: fileSize(path)}
	if lf.size == 0 {
		_, _ = f.Write([]byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM
		lf.size = 3
	} else if lf.size > logMaxSize {
		// 打开时即超限：立刻覆写
		lf.rotateLocked()
	}
	return lf, nil
}

// Write 追加写入并统计大小。写入前先判断是否已超限：
// 若超限则先覆写再写，保证当前这条日志不会因覆写而丢失。
func (l *logFile) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return len(p), nil
	}
	if l.size > logMaxSize {
		l.rotateLocked()
		if l.f == nil {
			return len(p), nil
		}
	}
	n, err := l.f.Write(p)
	l.size += int64(n)
	return n, err
}

// rotateLocked 在日志超限时覆写主文件：清空内容重新开始，
// 并写入一行分隔标记，说明此处日志已被截断（便于教师判断断点）。
// 调用方需持有锁。
func (l *logFile) rotateLocked() {
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
	// 以截断方式重开同一文件：不产生 .1 备份，磁盘占用恒定。
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		// 截断失败（如文件被其它工具独占）：退回追加写模式
		if f2, err2 := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644); err2 == nil {
			l.f = f2
			l.size = fileSize(l.path)
			return
		}
		return
	}
	_, _ = f.Write([]byte{0xEF, 0xBB, 0xBF}) // UTF-8 BOM
	_, _ = f.WriteString("---- 日志超过 100KB，已自动覆写（此处为新的起点）----\n")
	l.f = f
	l.size = fileSize(l.path)
}

// Close 关闭日志文件。
func (l *logFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// fileSize 返回文件大小，失败返回 0。
func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// stderrIsConsole 判断标准错误是否连接到真实控制台。
// -H windowsgui 编译时为 false，日志只写文件。
func stderrIsConsole() bool {
	fi, err := os.Stderr.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}
