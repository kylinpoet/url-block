---
name: url-block-system
overview: 用 Go 开发学生上网网址管控系统：教师服务端（Web 管理页 + 规则下发 HTTP API）与学生客户端（本地 HTTP 代理拦截 + 轮询拉取规则 + 自守护），并通过 go build 编译出 Windows 可执行文件，输出部署说明。
design:
  architecture:
    framework: html
  styleKeywords:
    - 简洁后台
    - 实用优先
    - 无依赖原生实现
  fontSystem:
    fontFamily: system-ui, Microsoft YaHei
    heading:
      size: 20px
      weight: 600
    subheading:
      size: 15px
      weight: 500
    body:
      size: 14px
      weight: 400
  colorSystem:
    primary:
      - "#2563EB"
    background:
      - "#F5F7FA"
      - "#FFFFFF"
    text:
      - "#1F2937"
      - "#6B7280"
    functional:
      - "#DC2626"
      - "#16A34A"
      - "#F59E0B"
todos:
  - id: init-module
    content: 初始化 go.mod 与目录骨架，创建 internal/rules 包结构
    status: completed
  - id: rules-engine
    content: 使用 [skill:test-driven-development] 先编写 rule_test.go 再实现通配符匹配引擎与规则存储（rules.json 原子写入、版本号、RWMutex）
    status: completed
  - id: server-api
    content: 实现服务端 HTTP API（管理页、/api/rules 下发、规则增删改与批量导入）及嵌入式 admin.html 管理页
    status: completed
  - id: client-proxy
    content: 实现客户端本地 HTTP 代理与 HTTPS CONNECT 隧道拦截，命中规则返回拦截提示页
    status: completed
  - id: client-poll-guard
    content: 实现客户端规则轮询器（30 秒、版本比较、服务端不可达降级）与静默常驻自守护逻辑
    status: completed
  - id: build-deploy
    content: 编写 build.ps1 编译脚本与 README.md 部署说明（代理设置方法、开机自启、客户端自守护说明）
    status: completed
  - id: verify-e2e
    content: 运行 go test ./... 与 go build 编译验证，启动服务端+客户端做端到端拦截自测
    status: completed
---

## 产品概述

机房环境的"学生上网网址管控系统"，分为教师服务端与学生客户端两个独立 Go 程序，编译为 Windows 可执行文件部署。教师通过浏览器管理封禁网址规则（支持 `*.a.com` 通配符匹配所有子域名），学生客户端在本地以 HTTP(S) 代理方式拦截违规网址访问。

## 核心功能

- **服务端规则管理**：内置 Web 管理页，教师打开 `http://服务器IP:端口` 即可增删改封禁规则、批量导入（每行一条），规则持久化到本地 JSON 文件
- **规则下发**：提供 HTTP API 供客户端拉取规则，采用版本号机制，规则变更后版本号递增，客户端识别新版本即时生效
- **通配符匹配**：支持精确域名（`a.com`）、通配子域名（`*.a.com`）、路径前缀（`a.com/game`）三类规则
- **客户端代理拦截**：客户端在 `127.0.0.1:8080` 起本地 HTTP 代理，处理普通 HTTP 请求与 HTTPS CONNECT 隧道，命中规则返回拦截提示页
- **规则轮询同步**：客户端每 30 秒向服务端 GET 规则列表，带版本号做增量判断，服务端不可达时沿用上一次规则继续拦截
- **客户端自守护**：无窗口静默常驻，检测到进程被结束后由守护逻辑自动重新拉起
- **编译与部署**：提供 PowerShell 编译脚本与部署说明，一键生成服务端、客户端 exe

## 视觉效果

服务端管理页为简洁实用的后台风格：规则列表表格 + 添加/批量导入表单 + 即时生效提示，无需华丽视觉，以清晰易用为先。

## 技术选型

- **语言**：Go 1.27（本机已安装 go1.27.2 windows/amd64），仅用标准库，零第三方依赖，保证机房离线环境可编译
- **服务端**：`net/http` 提供 Web 管理页与 `/api/rules` API；管理页 HTML 用 `go:embed` 嵌入二进制；规则持久化为 `rules.json`（原子写入：写临时文件后 rename）
- **客户端**：`net/http` + `httputil` 实现本地代理（HTTP 明文请求直接改写转发；HTTPS 采用 CONNECT 隧道，在 CONNECT 阶段按目标域名拦截，无需解密证书）；规则轮询用带版本的 GET；自守护用看门狗逻辑（父进程启动子进程并监控，或互拉脚本）
- **通信协议**：`GET /api/rules?version=N` → 返回 `{"version":M,"rules":[...]}`，`M>N` 时客户端更新内存规则表（读写锁保护）
- **匹配引擎**：请求 URL → 解析 host + path → 小写归一化 → 规则匹配：
- `a.com` 精确匹配 host
- `*.a.com` 匹配 host 为 `a.com` 及任意层级子域名（实现为去掉 `*.` 前缀后比较后缀）
- `a.com/path` 要求 host 精确且 path 以前缀匹配
- **性能**：规则量机房场景通常 < 1 千条，线性遍历匹配每次请求 O(n)，微秒级，无需额外索引；规则表更新为整体替换 + RWMutext
- **编译**：`go build -ldflags "-s -w -H windowsgui"`（客户端隐藏窗口），服务端保留控制台便于教师查看日志

## 系统架构

```mermaid
flowchart LR
    subgraph 教师机
        S[服务端 server.exe]
        W[浏览器管理页]
    end
    subgraph 学生机
        C[客户端 client.exe]
        P[本地代理 127.0.0.1:8080]
        B[浏览器]
    end
    W -- 增删改规则 --> S
    S -- rules.json 持久化 --> S
    B -- 系统代理指向 --> P
    P -- 拦截判定 --> C
    C -- 每30秒 GET /api/rules?version=N --> S
    S -- 新版本规则 JSON --> C
```

## 目录结构

```
url-block/
├── go.mod                          # [NEW] Go module 定义（url-block）
├── build.ps1                       # [NEW] 一键编译脚本：生成 server.exe 与 client.exe
├── README.md                       # [NEW] 部署与使用说明（服务端配置、客户端代理设置、编译命令）
├── internal/
│   ├── rules/
│   │   ├── rule.go                 # [NEW] Rule 结构体与通配符匹配核心逻辑
│   │   ├── rule_test.go            # [NEW] 匹配引擎单元测试（精确/通配/路径/大小写/端口）
│   │   ├── store.go                # [NEW] 规则存储：加载/保存 rules.json、版本号、RWMutex 并发安全
│   └── server/
│       ├── handler.go              # [NEW] HTTP 路由：管理页、/api/rules、/api/rules/update、批量导入
│       └── static/
│           └── admin.html          # [NEW] 内置 Web 管理页（go:embed 嵌入）
├── cmd/
│   ├── server/
│   │   └── main.go                 # [NEW] 服务端入口：监听 :8777，加载规则，启动 HTTP 服务
│   └── client/
│       ├── main.go                 # [NEW] 客户端入口：启动代理 + 轮询协程 + 自守护
│       ├── proxy.go                # [NEW] 本地 HTTP 代理与 HTTPS CONNECT 拦截
│       └── poller.go               # [NEW] 规则轮询器：30 秒拉取、版本比较、失败降级沿用旧规则
```

## 关键接口

```
// internal/rules/rule.go
type Rule struct {
    Pattern string `json:"pattern"` // 如 "a.com" / "*.a.com" / "a.com/game"
}

// 匹配给定 URL 是否命中封禁规则；host 已归一化为小写、无端口
func (r Rule) Match(host, path string) bool

// internal/rules/store.go
type Store struct { /* rules []*Rule, version int64, mu sync.RWMutex */ }
func (s *Store) Snapshot() (rules []Rule, version int64)  // 客户端侧/下发用
func (s *Store) Update(rules []string) error              // 服务端管理页修改用，版本号自增
```

## 设计说明

服务端内置管理页为单个嵌入式 HTML 文件（go:embed），无构建流程。采用简洁后台风格：顶部标题栏 + 左右两栏布局（左侧规则列表表格，右侧添加/批量导入表单），操作后即时刷新并显示生效版本号。原生 JS fetch 调用本地 API，无任何外部依赖，适配教师机离线环境。学生端拦截页为简洁提示页："该网址已被管控系统拦截"，附时间戳。

## Agent Extensions

### Skill

- **test-driven-development**
- Purpose：通配符匹配引擎是拦截正确性的核心，先写 `rule_test.go` 用例（精确域名、`*.a.com` 子域名、路径前缀、端口/大小写归一化、非匹配）再实现匹配逻辑
- Expected outcome：匹配引擎有完整单元测试覆盖，`go test ./...` 全部通过