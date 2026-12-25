# `remote-mcp-hub` 技术设计规范（Spec v1）

> 适用版本：`v0.1.0`（`server` / `agent` 版本号均为 `0.1.0`）
> 最后更新：2026-12-25
> 本文档描述仓库当前已实现的行为，是后续迭代的基线规范。

---

## 1. 背景与设计目标

在远程运维或调试场景下（尤其是老旧 Windows Server、无浏览器桌面环境、位于 NAT/防火墙后的主机），直接在目标机器上使用 Web 界面或配置完整 AI Agent 环境（Node.js / API Key / 模型外网通路）往往不可行。

`remote-mcp-hub` 采用 **C/S 反向连接 + 能力驱动的动态 MCP 透传** 架构：

- **远程客户端（`rmcp-agent`）**：Go 单文件二进制，主动出站连向公网服务端并生成（或使用指定的）临时认证 UUID；启动时**自动探测本地运行环境**（OS、架构、可用 Shell 如 `pwsh` / `powershell` / `cmd` / `gitbash` / `bash` / `zsh` / `sh`），并按启动参数**选择性生成并上报本地能力清单（MCP Tools Schema）**。
- **公网服务端（`rmcp-server`）**：不硬编码具体工具实现，作为**通用反向 MCP 中继**，将每个在线客户端上报的能力清单按 UUID 绑定为独立的 MCP 服务，仅提供 **Streamable HTTP（2025-03-26）**；并提供只读 Web 仪表盘，**绝不暴露完整 UUID**。
- **本地工作机**：使用任意支持 MCP 的客户端（Antigravity / Claude / Cursor 等），凭远程终端打印的临时 UUID 接入，即可直接以 AI-native 方式安全操控远端控制台与文件系统；客户端进程退出（`Ctrl+C`）后授权即刻撤销。

### 核心设计原则

1. **客户端驱动能力发现（Client-Driven Capability Discovery）**：客户端探测自身真实环境后，动态裁剪并上报 MCP Tool 定义（包括工具列表、描述文本、Shell `enum` 枚举），服务端透明代理。
2. **工具层 AI-native，远端零模型零密钥**：不在远端运行 LLM 或存放 API Key；通过“原生 Shell + 持久化管道会话 + 纯 Go 文件/搜索原语”向本地 AI 提供完整操作能力。
3. **老旧 WinServer 极限兼容**：`protocol/` 与 `agent/` 严守 **Go 1.20 语法与最小依赖**（`gorilla/websocket` + 客户端 TOML 解析 `BurntSushi/toml`），本机 Go 1.27 可直接交叉编译 WinServer 2016+ / Linux / macOS；同一份源码无需改动即可用 Go 1.20 编译兼容 **WinServer 2008 R2 / 2012 / 2012 R2**。
4. **公网最小暴露面（Capability-Token 安全模型）**：UUID 仅在远程客户端终端显示，Web 页面与接口永不泄露完整 UUID（无自定义 `name` 时仅显示 `****<后4位>`）；服务端内存以 `SHA-256(UUID)` 索引，不保存明文 UUID。
5. **严格 At-Most-Once 指令语义**：允许失败、不允许重复消费指令。服务端绝不自动重发 `tool_call`；客户端使用跨重连持久化的有界 TTL `req_id` 去重缓存保证同一条指令最多执行一次。
6. **协议精简**：仅保留 **Streamable HTTP（2025-03-26）**，已移除 Legacy SSE（2024-11-05）端点（`/sse`、`/sse/{uuid}` 返回 `404`）。
7. **Docker 优先交付**：服务端提供多阶段 `Dockerfile`、Docker Compose、环境变量示例与 Nginx 反向代理示例，并通过 GitHub Actions 发布多架构 GHCR 镜像与跨平台二进制。

---

## 2. 总体架构与时序

### 2.1 系统架构图

```mermaid
flowchart LR
    subgraph Remote["远程主机 (老旧 WinServer / Windows / Linux / macOS)"]
        Agent["rmcp-agent (单文件 Go 二进制)"]
        Probe["环境探测器\npwsh / powershell / cmd\ngitbash / bash / zsh / sh"]
        Caps["模块化能力注册器\n- sysinfo\n- shell (oneshot)\n- session (pipe)\n- fs (read/write/edit/grep/ls)"]
        Agent --> Probe --> Caps
    end

    subgraph Public["公网服务端 (rmcp-server 单文件 / Docker 容器)"]
        WS["/ws/agent\nWebSocket 接入、鉴权与心跳"]
        Hub["Session Hub\nSHA-256(UUID) -> AgentConn\n保存动态上报的 Tools\n同进程重连无缝接管"]
        RL["Auth Rate Limiter\n每 IP 认证失败限流"]
        MCP["Tool-Agnostic MCP Relay\nStreamable HTTP: /mcp & /mcp/{uuid}"]
        Web["Public Web UI & /api/clients & /healthz\n只显示 name 或 ****后4位\n+ 能力/Shell 标签 + 配置模板"]
        WS <--> Hub
        MCP --> RL --> Hub
        Web --> Hub
    end

    subgraph Edge["边缘层（可选）"]
        Nginx["Nginx / TLS 终止\nHTTPS + WebSocket 升级"]
    end

    subgraph Local["用户本地环境"]
        MCPClient["本地 AI / MCP 客户端"]
        Browser["浏览器"]
    end

    Agent -- "主动出站 WSS/WS\nRegister + 动态 Tools Schema" --> Nginx
    MCPClient -- "Streamable HTTP\nBearer UUID 或路径 UUID" --> Nginx
    Browser -- "HTTP / HTTPS" --> Nginx
    Nginx --> WS
    Nginx --> MCP
    Nginx --> Web
```

### 2.2 注册、发现与调用时序

```mermaid
sequenceDiagram
    participant A as rmcp-agent (远端)
    participant S as rmcp-server (公网)
    participant C as 本地 MCP 客户端

    Note over A: 1. 探测本地 OS 与可用 Shell<br/>(pwsh / powershell / gitbash / cmd / bash...)
    Note over A: 2. 按 --caps / --readonly / --shells / --root<br/>动态构建 Tools[] (含精准 Shell enum)
    A->>S: WS Connect /ws/agent (+ 可选 X-Agent-Secret)
    A->>S: register {uuid, instance_id, reconnect_seq, user, name, env, capabilities, tools[]}
    S->>S: 校验 secret / 协议版本 / UUID / Schema<br/>以 SHA-256(uuid) 注册并构建动态 *mcp.Server
    alt 同进程断线重连且 instance_id 一致、seq 递增
        S->>S: 关闭旧连接，无缝替换为当前连接
    else UUID 被其他活跃实例占用
        S-->>A: register_ack {ok: false, error: "uuid already in use..."}
    end
    S-->>A: register_ack {ok: true, conn_id, display_label}
    Note over A: 仅在远端终端打印完整 UUID 与 MCP 连接信息

    C->>S: POST /mcp/{uuid} (或 Bearer UUID) tools/list
    S-->>C: 返回该 Agent 动态上报的 Tools 列表

    C->>S: POST /mcp/{uuid} tools/call {name, arguments}
    S->>S: 按 SHA-256(uuid) 定位在线 Agent<br/>生成 req_id（不自动重试）
    S->>A: tool_call {req_id, tool, arguments}
    A->>A: 先查 DedupCache(req_id)<br/>路由到能力处理器执行<br/>(超时、编码适配、进程树清理、输出截断)
    A-->>S: tool_result {req_id, content[], is_error, duplicate?}
    S-->>C: MCP CallToolResult

    loop 心跳
        S-->>A: WebSocket Ping
        A-->>S: Pong + heartbeat {active_sessions}
    end

    Note over A: 用户按 Ctrl+C
    A->>S: disconnect（并清理所有持久化子进程）
    S->>S: 销毁映射与在途请求，UUID 立即失效
```

---

## 3. 本地环境探测与多 Shell 适配规范

### 3.1 Shell 探测规则

客户端启动时依次探测以下 7 类标准 Shell，记录 `ShellInfo{Name, Path, Version, Family, Default}`（其中 `Family` 取值 `powershell` | `cmd` | `posix`）：

| 标识符 (`name`) | 适用平台 | 家族 (`family`) | 探测路径与优先级策略 |
|---|---|---|---|
| `pwsh` | Windows / Linux / macOS | `powershell` | 1. `exec.LookPath("pwsh.exe")` / `pwsh`；2. Windows 补充检查 `%ProgramFiles%\PowerShell\7\pwsh.exe`、`%ProgramW6432%\PowerShell\7\pwsh.exe`、`...\6\pwsh.exe` |
| `powershell` | Windows | `powershell` | 1. `%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe`；2. `exec.LookPath("powershell.exe")` |
| `gitbash` | Windows | `posix` | **必须与 WSL `System32\bash.exe` 严格区分！**<br>探测顺序：<br>1. 若 `git.exe` 在 PATH 中（解析符号链接后），从其目录推导 `..\bin\bash.exe`、`..\usr\bin\bash.exe`、同目录 `bash.exe`；<br>2. `%ProgramFiles%\Git\bin\bash.exe` / `usr\bin\bash.exe`、`%ProgramFiles(x86)%\...`、`%ProgramW6432%\...`；<br>3. `%LOCALAPPDATA%\Programs\Git\bin\bash.exe` / `usr\bin\bash.exe`；<br>4. `%SCOOP%\apps\git\current\bin\bash.exe`、`%USERPROFILE%\scoop\apps\git\current\bin\bash.exe`；<br>5. PATH 上的 `bash.exe`（若不在 `%SystemRoot%\System32\` 或 `%SystemRoot%\SysWOW64\` 下） |
| `cmd` | Windows | `cmd` | 1. `%ComSpec%`；2. `%SystemRoot%\System32\cmd.exe`；3. `exec.LookPath("cmd.exe")` |
| `bash` | Linux / macOS | `posix` | `exec.LookPath("bash")`、`/bin/bash`、`/usr/bin/bash`、`/usr/local/bin/bash` |
| `zsh` | Linux / macOS | `posix` | `exec.LookPath("zsh")`、`/bin/zsh`、`/usr/bin/zsh`、`/usr/local/bin/zsh` |
| `sh` | Linux / macOS | `posix` | `exec.LookPath("sh")`、`/bin/sh`、`/usr/bin/sh` |
| `pwsh` | Linux / macOS | `powershell` | `exec.LookPath("pwsh")`、`/usr/bin/pwsh`、`/usr/local/bin/pwsh` |

> [!NOTE]
> **默认 Shell 选择优先级**（探测结果本身已按优先级排序，未通过 `--default-shell` 显式指定时取第一个）：
> - Windows：`pwsh` > `powershell` > `gitbash` > `cmd`
> - Linux / macOS：`bash` > `zsh` > `sh` > `pwsh`
>
> 若用户通过 `--shells pwsh,gitbash` 指定了白名单，则仅保留白名单内且本机确实存在的 Shell；若白名单过滤后为空，启动直接报错退出并提示本机实际探测到的列表。若 `--default-shell` 指定的 Shell 不在最终可用列表中，同样报错退出。

版本探测通过执行各 Shell 的版本命令（2 秒超时，取首行、最多 80 字节）：PowerShell 使用 `$PSVersionTable.PSVersion.ToString()`，`gitbash`/`bash`/`zsh` 使用 `--version`，`sh` 不探测版本，`cmd` 固定为 `Windows cmd`。

### 3.2 各 Shell 家族执行规范（One-shot `exec_command`）

| 家族 | 启动方式 | 编码与转义处理 |
|---|---|---|
| `powershell` (`pwsh` / `powershell`) | `<exe> -NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand <Base64(UTF-16LE)>` | 在用户脚本前自动注入：<br>`[Console]::InputEncoding=[System.Text.Encoding]::UTF8;[Console]::OutputEncoding=[System.Text.Encoding]::UTF8;$OutputEncoding=[System.Text.Encoding]::UTF8`<br>使用 `-EncodedCommand` 彻底规避引号嵌套、`$var` 转义和多行脚本截断问题（兼容 PowerShell 2.0 ~ 7.x）。 |
| `cmd` | 单行：`cmd.exe /D /C "chcp 65001 >nul 2>&1 & <cmd>"`<br>多行：写入临时 `%TEMP%\rmcp-<rand>.cmd`（首行 `@echo off` + `chcp 65001 >nul 2>&1`，统一 CRLF）执行后立即 `os.Remove` | 兼顾单行速度与多行批处理语法（`if/for/setlocal`）。 |
| `posix` (`gitbash` / `bash` / `zsh` / `sh`) | `bash`/`gitbash`：`--noprofile --norc -s`；`zsh`：`-f -s`；`sh`：`-s`。通过 `stdin` 写入完整脚本（统一 LF，末尾补换行），避免命令行长度上限与转义问题 | `gitbash` 自动附加 `LC_ALL=C.UTF-8` 与 `LANG=C.UTF-8`（若调用方 `env` 未覆盖），保留用户环境变量；支持 `env` 参数透传（如 `MSYS_NO_PATHCONV=1`）。 |

执行参数与结果：

- 默认超时 `30s`，最大 `300s`（`timeout_seconds` 超过上限会被钳制）。
- 单次调用 `stdout` 与 `stderr` **各自**上限默认 `128 KB`（客户端 `--max-output-kb` / TOML `max_output_kb` 可调）；超限时保留头部并设置 `truncated: true`。
- 返回 `ExecResult`：`stdout`、`stderr`、`exit_code`、`timed_out`、`truncated`、`duration_ms`、`shell_used`。
- 超时或取消时强制清理整个进程树；超时结果 `exit_code = -1`、`timed_out = true`。

### 3.3 跨平台兼容性保障细节

1. **老旧 Windows 输出编码自动回退**：
   - 优先校验输出字节流是否为合法 UTF-8（`utf8.Valid(raw)`）；
   - 若不合法（例如某些老旧 Win32 命令如 `ping` / `ipconfig` / `netstat` 忽略 `chcp 65001` 仍输出本地代码页），在 Windows 上调用 `kernel32.dll!MultiByteToWideChar(CP_ACP, ...)` 转换为 UTF-16 再编码为 UTF-8，零第三方依赖自动适配 GBK/CP936、Big5、Shift-JIS、CP1252 等所有区域设置；Unix 平台直接按字符串返回。
2. **进程树强制清理（防超时僵尸进程）**：
   - **Windows**：为每个命令/持久化会话创建 Win32 Job Object（`CreateJobObjectW` + `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` + `AssignProcessToJobObject`），超时或取消时关闭 Job Handle 即瞬间清理整个子进程树；若受限于极老系统嵌套 Job 策略导致创建/分配失败，自动回退执行 `taskkill /T /F /PID <pid>`；子进程窗口隐藏（`HideWindow: true`）。
   - **Unix**：设置 `SysProcAttr{Setpgid: true}`，超时或关闭时执行 `syscall.Kill(-pid, syscall.SIGKILL)`。
3. **输出大小保护**：`limitedBuffer` 在持续排空子进程管道的同时只保留上限字节，避免子进程因管道写满阻塞；`stdout` 与 `stderr` 各自独立限流与截断标记。
4. **超时与取消**：`ctx` 取消（例如断线/会话关闭）会终止进程并返回上下文错误；`exec_command` 的超时由客户端内部计时器控制并返回结构化超时结果。

### 3.4 轻量持久化管道会话规范（`session` 能力模块）

为兼容无 ConPTY 的老旧 WinServer（2008 R2 / 2012 R2 / 2016），持久化会话基于标准 `stdin/stdout/stderr` 管道 + **双通道随机哨兵协议**实现：

- 会话 ID 格式为 `sh_<12位十六进制随机数>`；默认最多同时保持 **8** 个持久化会话（`--max-sessions` / TOML `max_sessions` 可调），断线或退出时全部回收；超过上限时返回错误并提示先关闭已有会话。
- 每个 `shell_start` 启动常驻子进程：
  - `powershell`/`pwsh`：`-NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -Command -`
  - `gitbash`/`bash`：`--noprofile --norc -s`
  - `zsh`：`-f -s`
  - `sh`：`-s`
  - `cmd`：`cmd.exe /Q /K`
- 启动后执行一次初始化命令（15 秒超时）预热 UTF-8 控制台编码并验证 Shell 可响应：
  - PowerShell：设置 `InputEncoding` / `OutputEncoding` / `$OutputEncoding` 为 UTF-8
  - cmd：`@echo off` + `chcp 65001 >nul 2>&1`
  - POSIX：`:`
- 每次 `shell_exec` 在会话级互斥锁内串行执行，生成唯一随机标记 `S = "__RMCP_DONE_<16hex>__"`：
  - **PowerShell 包装模板**：将用户命令按 LF 规范化后做 UTF-8 Base64，使用 `Invoke-Expression ([System.Text.Encoding]::UTF8.GetString([System.Convert]::FromBase64String('...')))` 在当前作用域执行，捕获异常并输出 `<S>:<exitcode>` 到 stdout、`<S>` 到 stderr。
  - **POSIX (`gitbash`/`bash`/`zsh`/`sh`) 包装模板**：
    ```sh
    <USER_COMMAND>
    __rmcp_ec=$?
    printf '%s:%d\n' '<S>' "$__rmcp_ec"
    printf '%s\n' '<S>' >&2
    ```
  - **cmd 包装模板**：
    ```cmd
    <USER_COMMAND>
    echo <S>:%ERRORLEVEL%
    >&2 echo <S>
    ```
- 双 goroutine 并发读取 `stdout` 与 `stderr` 直至两条流均捕获到 `<S>` 哨兵行，确保输出严格按次隔离；哨兵前的同行业余文本会被保留。
- **超时防错位机制**：若某次 `shell_exec` 超时，立即杀死该会话进程树并标记 `session_alive: false`，彻底杜绝“上一次命令迟到的输出污染下一次命令结果”；进程意外退出同样返回 `session_alive: false` 并从管理器中清理。
- 会话结果包含 `session_id`、`stdout`、`stderr`、`exit_code`、`timed_out`、`truncated`、`duration_ms`、`session_alive`。
- 会话支持在 `shell_start` 时指定 `workdir` 与额外 `env`；启用 `--root` 时 `workdir` 同样受根路径约束。

---

## 4. 模块化能力体系与动态 MCP Schema 规范

### 4.1 能力模块划分

客户端通过 `Registry` 与 `RegisteredTool{Spec, Handler}` 组织本地能力，启动时按开关决定实际注册哪些工具：

| 模块名 (`--caps`) | 包含工具 | 读写属性 | 环境依赖 | 说明 |
|---|---|---|---|---|
| `sysinfo` | `get_system_info` | 只读 | 无（始终可用） | 返回 OS/Arch、主机名、用户、当前工作目录、root 约束、已探测 Shell 详情（路径/版本/默认项）、已启用模块、工具名列表、只读标记及活跃会话数 |
| `shell` | `exec_command` | 读写/执行 | 至少探测到 1 个 Shell，且非只读模式 | 无状态单次命令/脚本执行；`shell` 参数 `enum` 动态注入本机真实可用 Shell |
| `session` | `shell_start`, `shell_exec`, `shell_list`, `shell_close` | 读写/执行（`shell_list` 只读） | 依赖至少 1 个 Shell，且非只读模式 | 持久化管道 Shell 会话，保留 `cd`、环境变量、PowerShell 变量与已导入模块 |
| `fs` | `read_file`, `list_dir`, `grep_files`（只读）<br>`write_file`, `edit_file`（写） | 读写分离 | 无（纯 Go 实现） | AI-native 结构化文件读写、精确替换、目录浏览与正则搜索；受 `--root` 沙箱约束（若启用） |

补充规则：

- 工具注册前会按 `ReadOnlyHint` 过滤（只读模式下仅保留带 `ReadOnlyHint: true` 的工具）。
- `session` 与 `shell` 模块在 `--readonly` 下整体不启用；`fs` 模块仅保留 `read_file` / `list_dir` / `grep_files`。
- 若最终没有任何工具（例如 `--caps` 为空或全部被过滤），自动回退注册 `get_system_info`，保证服务端注册校验（至少 1 个工具）通过。
- `EnabledCaps()` 只列出实际注册成功的模块；`shell_list` 虽然带只读注解，但属于 `session` 模块，只读模式下不会暴露。

### 4.2 选择性暴露控制参数

- `--caps <list>`：逗号分隔启用模块，默认 `sysinfo,shell,session,fs`。示例：
  - 仅控制台模式：`--caps sysinfo,shell,session`
  - 仅单次命令模式：`--caps sysinfo,shell`
- `--readonly`：全局只读开关。开启后**自动过滤掉所有非只读工具**，仅上报 `get_system_info`、`read_file`、`list_dir`、`grep_files`（即使 `--caps` 包含 `shell`/`fs`/`session`）。
- `--shells <list>`：限制允许暴露的 Shell 子集（如 `--shells powershell,cmd` 或 `--shells pwsh,gitbash`）。
- `--default-shell <name>`：覆盖自动选择的默认 Shell；必须位于最终可用 Shell 列表中。
- `--root <dir>`：可选文件根路径约束。设置后 `fs` 模块的所有路径都会做 `filepath.Clean` + `Abs` + 符号链接/最近存在祖先解析，再通过 `filepath.Rel` 校验，禁止逃逸出 `--root`；Shell 默认工作目录及显式 `workdir` 同样受 `--root` 约束。
- `--max-sessions`：默认 8，最大并发持久化 Shell 会话数。
- `--max-output-kb`：默认 128，单次工具输出最大 KB（one-shot 与持久化会话的 stdout/stderr 各自限流）。

### 4.3 动态 Schema 生成示例对比

同一份 `rmcp-agent` 二进制运行在不同主机上，自动向 `rmcp-server` 上报截然不同的 `exec_command` Schema：

- **场景 A：老旧 WinServer 2012 R2（仅探测到 `powershell` 4.0 与 `cmd`）**
  ```json
  {
    "name": "exec_command",
    "description": "Execute a one-shot command or multi-line script on the remote windows/amd64 host. Default shell: powershell. Detected shells: powershell (4.0) [default], cmd (Windows cmd).",
    "inputSchema": {
      "type": "object",
      "properties": {
        "command": { "type": "string", "description": "Command or multi-line script to execute." },
        "shell": { "type": "string", "enum": ["powershell", "cmd"], "description": "Target shell to use (defaults to \"powershell\")." },
        "workdir": { "type": "string", "description": "Optional working directory for the command." },
        "timeout_seconds": { "type": "integer", "minimum": 1, "maximum": 300, "default": 30, "description": "Execution timeout in seconds (1..300, default 30)." },
        "env": { "type": "object", "additionalProperties": { "type": "string" }, "description": "Optional additional environment variables." }
      },
      "required": ["command"]
    }
  }
  ```

- **场景 B：Windows 开发机（探测到 `pwsh` 7.6、`powershell` 5.1、`gitbash`、`cmd`）**
  `shell.enum` 自动变为 `["pwsh", "powershell", "gitbash", "cmd"]`，`description` 标出默认 `pwsh` 及实际探测到的版本。

- **场景 C：Linux 服务器（探测到 `bash`、`sh`）**
  `shell.enum` 自动变为 `["bash", "sh"]`，`description` 标明 `linux/amd64`，不会出现任何 Windows Shell 干扰项。

### 4.4 `fs` 模块工具契约摘要

- **`read_file`**：参数 `path`（必填）、`start_line`（默认 1）、`end_line`（默认 `start_line+199`，单次最多 500 行，且受 `max_output_bytes` 限制）。拒绝超过 10 MB 的文件、目录以及前 512 字节含 NUL 的疑似二进制文件。返回 `path`、`encoding`（`utf-8` 或 `host-ansi`，后者经 Windows CP_ACP 解码）、`total_lines`、`start_line`、`end_line`、`truncated`、带行号文本 `content`。
- **`write_file`**：参数 `path`（必填）、`content`（必填）、`create_dirs`（bool，默认 `true`）、`overwrite`（bool，默认 `false` 防误覆盖）。返回 `path`、`bytes_written`。
- **`edit_file`**：参数 `path`（必填）、`old_text`（必填且非空）、`new_text`（必填）、`replace_all`（bool，默认 `false`；为 `false` 时若匹配次数 != 1 则明确报错并告知匹配次数，避免误改）。返回 `path`、`replacements`。
- **`list_dir`**：参数 `path`（默认当前工作目录或 root）、`max_depth`（默认 2，范围 1..5）、`include_hidden`（bool，默认 `false`）、`max_entries`（默认 200，范围 1..1000）。返回 `root`、`entries[{path, is_dir, size?}]`、`truncated`。
- **`grep_files`**：纯 Go 实现，参数 `pattern`（正则或字面量，必填）、`path`（默认当前工作目录或 root，可为文件或目录）、`glob`（如 `*.ps1`、`*.conf`）、`fixed_string`（bool，默认 `false`）、`case_sensitive`（bool，默认 `true`）、`max_results`（默认 100，最大 500）。自动跳过 `.git` / `node_modules` 目录、二进制文件与超 2 MB 单文件；非 UTF-8 文件按 CP_ACP 解码；每行匹配文本截取前 300 字节并返回 `file`/`line`/`text`，结果含 `root`、`matches`、`truncated`。

所有 `fs` 工具均遵守 `--root` 沙箱；`write_file` 创建目录权限 0755、文件权限 0644。

---

## 5. C/S WebSocket 控制协议规范（`protocol/`）

通信层采用单个 WebSocket 长连接（Text Frame JSON），所有消息封装在统一 `Envelope` 中：

```go
type Envelope struct {
    Type    string          `json:"type"`              // register | register_ack | tool_call | tool_result | heartbeat | disconnect
    ReqID   string          `json:"req_id,omitempty"`  // RPC 关联 ID
    Payload json.RawMessage `json:"payload,omitempty"`
}
```

### 5.1 核心消息体定义

```go
const (
    ProtocolVersion = "1"

    MsgRegister    = "register"
    MsgRegisterAck = "register_ack"
    MsgToolCall    = "tool_call"
    MsgToolResult  = "tool_result"
    MsgHeartbeat   = "heartbeat"
    MsgDisconnect  = "disconnect"

    MinUUIDLen         = 8
    MaxUUIDLen         = 128
    MaxDisplayNameLen  = 64
    MaxUsernameLen     = 64
    MaxToolsPerAgent   = 64
    MaxToolSchemaBytes = 16 * 1024
    MaxToolDescBytes   = 2048

    ShellFamilyPowerShell = "powershell"
    ShellFamilyCmd        = "cmd"
    ShellFamilyPosix      = "posix"
)

type ShellInfo struct {
    Name    string `json:"name"`              // pwsh | powershell | gitbash | cmd | bash | zsh | sh
    Path    string `json:"path,omitempty"`    // 仅内部/get_system_info 使用，不暴露在公网 Web UI
    Version string `json:"version,omitempty"` // 简短版本摘要
    Family  string `json:"family"`            // powershell | cmd | posix
    Default bool   `json:"default,omitempty"`
}

type ToolAnnotations struct {
    ReadOnlyHint    bool `json:"read_only_hint,omitempty"`
    DestructiveHint bool `json:"destructive_hint,omitempty"`
    IdempotentHint  bool `json:"idempotent_hint,omitempty"`
    OpenWorldHint   bool `json:"open_world_hint,omitempty"`
}

type ToolSpec struct {
    Name        string           `json:"name"`
    Description string           `json:"description"`
    InputSchema json.RawMessage  `json:"input_schema"`
    Annotations *ToolAnnotations `json:"annotations,omitempty"`
}

type RegisterPayload struct {
    ProtocolVersion string      `json:"protocol_version"` // "1"
    UUID            string      `json:"uuid"`             // 8-128 位 URL 安全字符
    InstanceID      string      `json:"instance_id"`      // 每次进程启动随机生成的 128-bit 实例标识
    ReconnectSeq    uint64      `json:"reconnect_seq"`    // 同一进程内单调递增的重连序号
    Username        string      `json:"username"`
    DisplayName     string      `json:"display_name,omitempty"`
    OS              string      `json:"os"`
    Arch            string      `json:"arch"`
    Hostname        string      `json:"hostname,omitempty"`
    DefaultShell    string      `json:"default_shell,omitempty"`
    Shells          []ShellInfo `json:"shells,omitempty"`
    Capabilities    []string    `json:"capabilities"`     // 如 ["sysinfo","shell","session","fs"]
    ReadOnly        bool        `json:"readonly"`
    Tools           []ToolSpec  `json:"tools"`
    AgentVersion    string      `json:"agent_version"`
}

type RegisterAckPayload struct {
    OK           bool   `json:"ok"`
    Error        string `json:"error,omitempty"`
    ConnID       string `json:"conn_id,omitempty"`
    DisplayLabel string `json:"display_label,omitempty"`
}

type ToolCallPayload struct {
    Tool      string          `json:"tool"`
    Arguments json.RawMessage `json:"arguments"`
}

type ContentBlock struct {
    Type string `json:"type"` // 当前支持 "text"
    Text string `json:"text,omitempty"`
}

type ToolResultPayload struct {
    Content   []ContentBlock `json:"content"`
    IsError   bool           `json:"is_error,omitempty"`
    Duplicate bool           `json:"duplicate,omitempty"` // 去重命中时标记
}

type HeartbeatPayload struct {
    ActiveSessions int `json:"active_sessions"`
}
```

### 5.2 服务端注册校验规则

客户端连接 `/ws/agent` 时，服务端按以下顺序校验：

1. **接入密钥**（若服务端配置了 `-secret` / `RMCP_SECRET`）：HTTP 升级前校验 `X-Agent-Secret` 请求头，使用常量时间比较；不匹配返回 `401 Unauthorized`，不升级 WebSocket。
2. **首帧与超时**：升级后 15 秒内必须收到合法 `register` 信封，否则关闭连接；单条 WebSocket 消息上限 4 MB。
3. **协议版本**：`ProtocolVersion == "1"`。
4. **UUID 合法性**：长度 `8 <= len <= 128`，字符集匹配 `^[A-Za-z0-9_-]+$`。
5. **Tools 安全边界**：
   - 工具总数 `1..64`（必须至少 1 个）；
   - 工具名必须匹配 `^[a-z][a-z0-9_-]{0,63}$` 且不得重名；
   - 每个 `InputSchema` 必须是合法 JSON Object（`"type": "object"`）且大小 `1..16 KB`；
   - 描述长度不超过 `2048` 字节。
6. **连接数上限**：当前在线数不得超过 `-max-clients` / `RMCP_MAX_CLIENTS`（默认 100）；仅对新的 UUID 检查上限。
7. **冲突防抢占与同进程无缝重连**：
   - 若 `SHA-256(uuid)` 已存在活跃连接：仅当 `instance_id` 非空且与旧连接一致（按 SHA-256 常量时间比较）、并且 `reconnect_seq` 严格大于旧连接序号时，允许接管并关闭旧连接（关闭原因 `superseded by reconnect`）；
   - 否则返回 `register_ack{ok:false, error:"uuid already in use by another active agent"}` 并关闭连接，防止第三方用猜测或重复 UUID 顶替在线会话。

校验失败时服务端发送 `register_ack{ok: false, error: ...}` 并关闭连接；成功后返回 `register_ack{ok: true, conn_id, display_label}`，其中 `conn_id` 形如 `conn_<递增序号>`。

### 5.3 心跳、断线清理与幂等

- **服务端**：每 `25s` 发送 WebSocket Ping；读超时/等待 Pong 超时为 `90s`；写超时 `15s`。收到 `heartbeat` 时更新 `active_sessions` 计数。
- **客户端**：每 `25s`（可配置 `ping_interval_sec`）发送 WebSocket Ping 与 `heartbeat{active_sessions}`；等待 Pong 超时默认 `90s`（`pong_timeout_sec`），写超时默认 `15s`（`write_timeout_sec`），握手超时默认 `20s`（`handshake_timeout_sec`）。
- **断线清理**：客户端断线时，服务端立即从 Hub 移除 `SHA-256(uuid)` 条目，并向所有等待中的 `tool_call` channel 广播 `ErrAgentDisconnected`（错误文案明确说明不会重试以防重复执行），避免 MCP 请求永久挂起。
- **服务端不重发**：`Hub.CallTool` 为每次调用生成 16 字节随机 `req_id`，发送一次 `tool_call` 后等待结果；网络失败、断线或超时（默认 `330s`，`-call-timeout` 可配）直接返回错误，**绝不自动重发**。
- **客户端 At-Most-Once 去重**：`DedupCache` 有界容量 `4096`、TTL `15 分钟`，跨 WebSocket 重连持久化：
  - `Begin(req_id)` 原子记录 in-flight；重复请求不会再次执行：已完成返回缓存结果并置 `duplicate: true`，执行中/已中止返回明确错误；
  - 空 `req_id` 直接拒绝执行；
  - 会话取消导致在途执行被中止时标记 `aborted`，之后同 `req_id` 永不重试；
  - 单个 Agent 最多并发执行 `16` 个工具调用，超出返回 `agent busy: max concurrent tool calls reached`。
- **客户端重连**：默认开启（`-reconnect` / TOML `reconnect` / `RMCP_RECONNECT`），指数退避从 `1s` 开始翻倍、上限 `30s`，带 `[0.75, 1.25]` 随机抖动；成功建立过连接后再次断线会重置退避；收到 `401/403`（密钥被拒）或 `register_ack{ok:false}` 等永久错误时不重试，直接退出。每次重连复用同一 UUID、同一 `instance_id` 与递增的 `reconnect_seq`。
- **TLS**：客户端最低 TLS 1.2；支持 `-ca-cert` 追加自定义根 CA，或 `-insecure` 跳过校验。

---

## 6. 服务端 MCP 桥接规范（`server/internal/mcpbridge`）

服务端基于官方 Go SDK `github.com/modelcontextprotocol/go-sdk/mcp`（`v1.9.1`）的低阶 **`server.AddTool`** 实现零工具硬编码透传：

### 6.1 端点与认证矩阵

| 传输协议 | 端点路径 | 认证方式 | 适用客户端 |
|---|---|---|---|
| **Streamable HTTP** (2025-03-26) | `POST/GET/DELETE /mcp` | `Authorization: Bearer <uuid>` | Antigravity / Claude / Cursor / 新版 MCP 客户端（推荐） |
| **Streamable HTTP** (2025-03-26) | `POST/GET/DELETE /mcp/{uuid}` | URL 路径 `{uuid}` | 不便配置自定义 Header 的客户端 |

- **已移除 Legacy SSE（2024-11-05）**：不再注册 `/sse` 与 `/sse/{uuid}`，请求返回 `404`；服务端不再维护 SSE `sessionid` 映射，也不再调用 `mcp.NewSSEHandler`。
- 认证失败统一返回 `401 Unauthorized`（不存在与已离线的 UUID 响应一致，避免状态枚举）；认证失败按 IP 触发限流，超限返回 `429 Too Many Requests`。
- 除上述端点外，服务端还挂载：
  - `GET /ws/agent`：Agent WebSocket 反向连接；
  - `GET /`：内嵌 Web 仪表盘；
  - `GET /api/clients`：脱敏在线客户端 JSON；
  - `GET /healthz`：健康检查，返回 `{"status":"ok","online_clients":N}`。

### 6.2 动态 Per-Agent MCP Server 构建

当 Agent 成功注册时，服务端按其上报的 `Tools []ToolSpec` 即时构建专属 `*mcp.Server` 实例并缓存于 `AgentConn` 中：

```go
mcpSrv := mcp.NewServer(&mcp.Implementation{
    Name:    "remote-mcp-hub",
    Version: hub.ServerVersion, // "0.1.0"
}, nil)

for _, spec := range agent.Tools() {
    toolName := spec.Name
    mcpSrv.AddTool(&mcp.Tool{
        Name:        spec.Name,
        Description: spec.Description,
        InputSchema: spec.InputSchema, // 直接透传客户端按环境生成的 json.RawMessage
        Annotations: convertAnnotations(spec.Annotations),
    }, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
        res, err := h.CallTool(ctx, agent, toolName, req.Params.Arguments)
        if err != nil {
            return &mcp.CallToolResult{
                IsError: true,
                Content: []mcp.Content{&mcp.TextContent{Text: err.Error()}},
            }, nil
        }
        return convertToolResult(res), nil
    })
}
```

- Streamable HTTP 使用：
  ```go
  mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{
      Stateless:    true,
      JSONResponse: true,
  })
  ```
- 每个请求先通过中间件完成 UUID 鉴权（Header 或路径），再把对应 `*hub.AgentConn` 注入请求上下文，`getServer` 据此返回该 Agent 的专属 `*mcp.Server`。
- 工具调用失败（包括 Agent 断线、超时、未重试错误）转换为带 `is_error: true` 的 MCP `CallToolResult` 文本内容，不向 MCP 协议层抛出未处理异常。

---

## 7. 公网安全与 Web 控制台规范

### 7.1 零 UUID 泄露不变量

1. **类型系统隔离**：`PublicClientInfo` 结构体**不包含** `UUID`、内网 IP、Shell 绝对安装路径、主机名、主机敏感路径等字段：
   ```go
   type PublicClientInfo struct {
       ConnID         string    `json:"id"`
       Username       string    `json:"username"`
       DisplayName    string    `json:"display_name"`    // --name 值，或 "****" + uuid后4位
       HasCustomName  bool      `json:"has_custom_name"`
       OS             string    `json:"os"`
       Arch           string    `json:"arch"`
       DefaultShell   string    `json:"default_shell"`
       Shells         []string  `json:"shells"`          // 仅展示名称如 ["pwsh","gitbash","cmd"]
       Capabilities   []string  `json:"capabilities"`    // 如 ["sysinfo","shell","session","fs"]
       ToolCount      int       `json:"tool_count"`
       ReadOnly       bool      `json:"readonly"`
       ConnectedAt    time.Time `json:"connected_at"`
       ActiveSessions int       `json:"active_sessions"`
   }
   ```
2. **内存索引脱敏**：Hub 内部以 `[32]byte`（`sha256.Sum256([]byte(uuid))`）作为 map key，`AgentConn` 只保存 `uuidMask`（`****<后4位>`），服务端内存与日志中**不保存也不打印明文 UUID**（日志统一输出掩码）。
3. **显示名称规则**：
   - 若客户端传入 `--name`（去除首尾空白后非空，按 rune 截断至最长 64 字符）：`DisplayName = name`，`HasCustomName = true`。
   - 否则：`DisplayName = "****" + uuid[len(uuid)-4:]`，`HasCustomName = false`（长度 ≤ 4 时显示 `****`）。
   - 用户名经 `SanitizeUsername`：去除首尾空白，空值显示 `unknown`，按 rune 截断至 64 字符。

### 7.2 公网加固措施

- **认证失败限流**：对 `/mcp*` 的认证失败按客户端 IP 计数（默认每分钟 20 次失败，`-rate-limit` / `RMCP_RATE_LIMIT` 可配，`0` 禁用）；触发阈值当次即返回 `429 Too Many Requests`，窗口期（1 分钟）内持续拒绝。仅当 `-trust-proxy` / `RMCP_TRUST_PROXY=true` 开启时读取 `X-Forwarded-For` 首个地址或 `X-Real-IP`，否则使用 `RemoteAddr` 主机部分。
- **统一错误响应**：不存在的 UUID 与已离线的 UUID 均返回相同 `401 Unauthorized`，附带 `WWW-Authenticate: Bearer realm="remote-mcp-hub"`，避免状态枚举。
- **可选接入密钥（`-secret`）**：公网部署时若不希望陌生人连入占用连接数，可在服务端启用 `-secret <key>`（或 `RMCP_SECRET`），客户端通过 `-secret`（或 `RMCP_SECRET`）在 WebSocket 握手请求头 `X-Agent-Secret` 中认证后方可注册。
- **TLS**：服务端可直接配置 `-tls-cert` + `-tls-key`（或 `RMCP_TLS_CERT` / `RMCP_TLS_KEY`）启用 HTTPS/WSS；两者必须成对提供，否则启动失败。生产环境推荐由 Nginx 终止 TLS。
- **反代友好**：支持 `-public-url`（或 `-trust-proxy` 自动识别 `X-Forwarded-Proto` / `X-Forwarded-Host` / `Host`），Web UI 与健康检查 `/healthz` 开箱适配 Nginx / Caddy / Cloudflare Tunnel。
- **HTTP 服务配置**：`ReadHeaderTimeout = 15s`、`IdleTimeout = 120s`；进程收到 `SIGINT` / `SIGTERM` 时先关闭全部 Agent 连接，再用 10 秒超时优雅关闭 HTTP 服务。

### 7.3 Web 界面（`server/internal/web/static/index.html`）

通过 `//go:embed` 打包进服务端单二进制，零外部 CDN 依赖：

- **顶部概览栏**：在线节点总数、自动刷新开关（5 秒）、立即刷新按钮。
- **在线客户端列表**：展示 `DisplayName`（自定义名或 `****xxxx` 徽章）、用户名、OS/Arch、已探测到的 Shell 标签（默认 Shell 带 `*`）、能力标签（含 `RO` 只读角标）与工具数、活跃持久会话数、已连接时长。
- **安全提示栏**：显式说明“完整 UUID 仅显示在远程客户端终端，Web 页面永不展示或传输 UUID”。
- **MCP 配置模板区**（Tab 切换 + 一键复制）：
  1. Streamable HTTP（Header `Authorization: Bearer <YOUR_UUID>` — 推荐）
  2. Streamable HTTP（路径 `/mcp/<YOUR_UUID>`）
  3. 客户端启动示例（Windows PowerShell / Linux 命令与 TOML 配置片段）
- **纯本地占位符辅助框**：允许用户在浏览器本地粘贴 UUID 实时渲染到模板中一键复制（仅操作浏览器 DOM，零网络请求，带显式“仅本地生效”标注）。
- **`/api/clients` 响应结构**：`server_url`、`server_version`、`online_count`、`clients`（`PublicClientInfo[]`，按 `connected_at` 升序）。

---

## 8. CLI 参数、配置与部署规范

### 8.1 客户端 `rmcp-agent`

配置优先级：**CLI 参数 > 环境变量 (`RMCP_*`) > TOML 配置文件 > 内置默认值**。

默认自动发现与二进制同目录的配置文件：先查找 `<exeBase>.toml`（当可执行文件名不是 `rmcp-agent` 时），再查找 `rmcp-agent.toml`；也可通过 `-config <path>` 显式指定。TOML 中出现未知 key 会直接报错以尽早发现拼写错误。

| 参数 | 短参 | 环境变量 | 默认值 | 说明 |
|---|---|---|---|---|
| `-config` | — | — | 同目录自动发现 | TOML 配置文件路径 |
| `-server` | `-s` | `RMCP_SERVER` | （必填） | 服务端地址；无 scheme 时补 `https://`，支持 `http/https/ws/wss`；规范化 `https://host` -> `wss://host/ws/agent`、`http://host` -> `ws://host/ws/agent`，支持路径前缀与已带 `/ws/agent` 的地址 |
| `-user` | `-u` | `RMCP_USER` | 当前系统用户名（Windows 去掉 `DOMAIN\` 前缀） | 展示在 Web UI 的用户名 |
| `-uuid` | — | `RMCP_UUID` | 自动生成 UUID v4 | 临时授权 UUID（8-128 URL 安全字符；<16 位时打印弱口令提醒） |
| `-name` | `-n` | `RMCP_NAME` | 空（回退 `****后4位`） | 展示在 Web UI 的自定义显示名 |
| `-secret` | — | `RMCP_SECRET` | 空 | 服务端启用 `-secret` 时的接入密钥（请求头 `X-Agent-Secret`） |
| `-caps` | — | `RMCP_CAPS` | `sysinfo,shell,session,fs` | 启用的能力模块（逗号分隔） |
| `-readonly` | — | `RMCP_READONLY` | `false` | 仅暴露只读工具（关闭命令执行与文件写入） |
| `-shells` | — | `RMCP_SHELLS` | 自动探测全部 | 限制暴露的 Shell 白名单（如 `pwsh,gitbash`） |
| `-default-shell` | — | `RMCP_DEFAULT_SHELL` | 按平台优先级自动选 | 覆盖默认 Shell |
| `-root` | — | `RMCP_ROOT` | 空（不限） | 限制 `fs` 模块访问范围，并作为默认工作目录 |
| `-max-sessions` | — | — | `8` | 最大并发持久化 Shell 会话数 |
| `-max-output-kb` | — | — | `128` | 单次工具输出最大 KB |
| `-ca-cert` | — | `RMCP_CA_CERT` | 空 | 自定义根 CA PEM 路径（适配老旧 WinServer 证书链） |
| `-insecure` | — | `RMCP_INSECURE` | `false` | 跳过 TLS 证书校验 |
| `-reconnect` | — | `RMCP_RECONNECT` | `true` | 断线指数退避重连（复用同一 UUID 与 instance_id） |
| `-version` | — | — | — | 打印 `rmcp-agent 0.1.0` 后退出 |

TOML 额外支持跨公网调优项：`handshake_timeout_sec`（默认 20）、`ping_interval_sec`（默认 25）、`pong_timeout_sec`（默认 90，若 ≤ ping 间隔则归一化为 `ping*3+15`）、`write_timeout_sec`（默认 15）。数值参数归一化：`max_sessions` / `max_output_kb` / 超时项 ≤ 0 时回退默认值。

**连接成功终端输出示例**（仅在远程主机终端可见）：

```text
================================================================
  remote-mcp agent connected
  Server       : https://mcp.example.com
  Config       : /path/to/rmcp-agent.toml   (仅加载了 TOML 时显示)
  User         : administrator
  Display Name : WinServer-2012-DB    (or "(none -> shown as ****9f2a)")
  Host Env     : windows/amd64
  Shells       : powershell (4.0, default), cmd
  Capabilities : sysinfo, shell, session, fs (11 tools)
----------------------------------------------------------------
  Auth UUID (KEEP SECRET - NOT shown on Web UI):
    550e8400-e29b-41d4-a716-446655449f2a

  MCP Streamable HTTP (Header Auth - Recommended):
    URL   : https://mcp.example.com/mcp
    Header: Authorization: Bearer 550e8400-e29b-41d4-a716-446655449f2a

  MCP Streamable HTTP (Path Auth):
    https://mcp.example.com/mcp/550e8400-e29b-41d4-a716-446655449f2a
================================================================
Press Ctrl+C to disconnect and revoke temporary access.
```

### 8.2 服务端 `rmcp-server`

| 参数 | 环境变量 | 默认值 | 说明 |
|---|---|---|---|
| `-listen` | `RMCP_LISTEN` | `:8080` | 监听地址 |
| `-public-url` | `RMCP_PUBLIC_URL` | 自动推断 | 公网基础 URL（如 `https://mcp.example.com`），用于 Web UI 配置示例 |
| `-secret` | `RMCP_SECRET` | 空 | 可选 Agent 注册接入密钥（`X-Agent-Secret`） |
| `-tls-cert` / `-tls-key` | `RMCP_TLS_CERT` / `RMCP_TLS_KEY` | 空 | 可选内置 HTTPS/WSS 证书与私钥，必须成对提供 |
| `-trust-proxy` | `RMCP_TRUST_PROXY` | `false` | 是否信任反代 `X-Forwarded-For` / `X-Forwarded-Proto` / `X-Forwarded-Host` |
| `-max-clients` | `RMCP_MAX_CLIENTS` | `100` | 最大同时在线 Agent 数 |
| `-rate-limit` | `RMCP_RATE_LIMIT` | `20` | 单 IP 每分钟最大认证失败次数，`0` 禁用 |
| `-call-timeout` | — | `330s` | 服务端单次工具 RPC 兜底超时 |
| `-version` | — | — | 打印 `rmcp-server 0.1.0` 后退出 |

### 8.3 Docker 部署（推荐方式）

**镜像**：`ghcr.io/jsonsong89/remote-mcp-hub/server:0.1.0`（同时发布 `:latest`），支持 `linux/amd64` 与 `linux/arm64`。

- **`Dockerfile`**：
  - 构建阶段：`golang:1.27-alpine`，`CGO_ENABLED=0`、`GOWORK=off`，仅复制 `protocol/` 与 `server/`，`go mod download` 后执行 `go build -trimpath -ldflags="-s -w" -o /out/rmcp-server ./cmd/rmcp-server`。
  - 运行阶段：`alpine:3.22`，安装 `ca-certificates` 与 `wget`，创建非 root 用户 `rmcp` 并以该用户运行；`EXPOSE 8080`；内置健康检查 `wget -qO- http://127.0.0.1:8080/healthz`；入口 `/usr/local/bin/rmcp-server`。
- **`docker-compose.yml`**：
  - 默认镜像 `ghcr.io/jsonsong89/remote-mcp-hub/server:${RMCP_VERSION:-0.1.0}`，可按需取消注释从本地源码构建；
  - 通过 `env_file: ./deploy/rmcp-server.env` 注入配置（先由 `deploy/rmcp-server.env.example` 复制生成，已加入 `.gitignore`）；
  - 端口默认 `127.0.0.1:8080:8080`（仅本机回环，由宿主机 Nginx 终止 TLS）；
  - 安全加固：`read_only: true`、`tmpfs: /tmp`、`security_opt: no-new-privileges:true`；
  - 容器健康检查：`wget -qO- http://127.0.0.1:8080/healthz`。
- **部署示例配置 `deploy/rmcp-server.env.example`**：包含 `RMCP_LISTEN`、`RMCP_PUBLIC_URL`、`RMCP_SECRET`、`RMCP_TRUST_PROXY`、`RMCP_MAX_CLIENTS`、`RMCP_RATE_LIMIT` 及被注释的 TLS 项。
- **Nginx 示例 `deploy/nginx.conf`**：
  - HTTP 80 跳转 HTTPS 443，TLS 1.2/1.3，`http2 on`，`client_max_body_size 16m`；
  - `map $http_upgrade $connection_upgrade` 处理 WebSocket 升级（`/ws/agent`）；
  - 转发 `Host` / `X-Real-IP` / `X-Forwarded-For` / `X-Forwarded-Proto`；
  - 对 Streamable HTTP 流式响应关闭缓冲：`proxy_buffering off`、`proxy_request_buffering off`、`proxy_cache off`；
  - 读写超时放宽至 `3600s`。
- **直接 `docker run` 示例**见 `deploy/README.md`。

### 8.4 GitHub Actions 与发布流程

工作流：`.github/workflows/release.yml`（名称 `Release`），触发条件：

- 推送 `v*` tag；
- 手动 `workflow_dispatch`，输入版本号（不带前导 `v`，默认 `0.1.0`）。

权限：`contents: write`、`packages: write`。任务：

1. **`test`**：Go `1.27.x`，依次运行 `protocol`、`agent`、`server` 的全部单元测试。
2. **`build-binaries`**：构建 9 个跨平台二进制并上传 artifact：
   - server（Go `1.27.x`）：`linux/amd64`、`linux/arm64`、`windows/amd64`、`darwin/arm64`
   - agent（Go `1.20.14`，确保老旧 WinServer 兼容）：`windows/amd64`、`windows/386`、`linux/amd64`、`linux/arm64`、`darwin/arm64`
3. **`docker`**：QEMU + Buildx 构建 `linux/amd64,linux/arm64` 多架构镜像并推送至 GHCR：
   - `ghcr.io/jsonsong89/remote-mcp-hub/server:<version>`
   - `ghcr.io/jsonsong89/remote-mcp-hub/server:latest`
   - 镜像名由仓库名小写化生成，附带 OCI source/version/revision 标签；使用 GitHub Actions 缓存。
4. **`release`**：仅下载名称匹配 `rmcp-*` 的二进制 artifact（排除 buildx 缓存 artifact），通过 `gh release create` 创建 GitHub Release 并上传全部二进制。

**当前发布状态**：`v0.1.0` 已通过该工作流成功发布，Release 资产包含 9 个二进制，GHCR 镜像 `0.1.0` 与 `latest` 已推送且可匿名拉取 manifest。

---

## 9. 工程目录与兼容构建规划

### 9.1 仓库结构

```text
remote-mcp-hub/
├── go.work                              # Go 1.27 Workspace（protocol / agent / server）
├── build.ps1                            # 本机 / 全平台交叉编译 / Go 1.20 遗留 WinServer 构建入口
├── Dockerfile                           # rmcp-server 多阶段构建镜像
├── docker-compose.yml                   # Docker Compose 部署示例
├── .dockerignore
├── .github/workflows/release.yml        # CI：测试、二进制构建、GHCR 多架构镜像、GitHub Release
├── README.md                            # 部署、Nginx 反代、Docker、快速开始
├── rmcp-agent.example.toml              # 客户端同级 TOML 配置模板
├── doc/
│   └── spec-v1.md                       # 本技术设计规范
├── deploy/
│   ├── README.md                        # Docker / docker run / Nginx 部署步骤
│   ├── rmcp-server.env.example          # 服务端环境变量示例
│   └── nginx.conf                       # Nginx HTTPS + WebSocket + Streamable HTTP 示例
├── protocol/                            # go 1.20 — 零外部依赖
│   ├── go.mod
│   ├── messages.go                      # Envelope、Register、ToolSpec、ToolCall/Result、校验函数
│   └── messages_test.go
├── agent/                               # go 1.20 — protocol + gorilla/websocket + BurntSushi/toml
│   ├── go.mod
│   ├── cmd/rmcp-agent/
│   │   └── main.go                      # CLI 解析、配置合并、能力组装、启动横幅与优雅退出
│   └── internal/
│       ├── env/
│       │   ├── detect.go                # OS/Arch/Hostname/Shell 自动探测入口、白名单与默认 Shell
│       │   ├── detect_windows.go        # pwsh / powershell / gitbash (排除 WSL stub) / cmd 探测
│       │   ├── detect_unix.go           # bash / zsh / sh / pwsh 探测
│       │   └── detect_test.go
│       ├── caps/
│       │   ├── registry.go              # Registry / RegisteredTool、过滤（--caps/--readonly）、工具分发
│       │   ├── sysinfo.go               # get_system_info
│       │   ├── shell_provider.go        # 动态生成 exec_command + shell_* Schema 与调度
│       │   ├── fs_provider.go           # read_file / write_file / edit_file / list_dir / grep_files + --root 沙箱
│       │   └── fs_test.go
│       ├── shell/
│       │   ├── oneshot.go               # 多家族（powershell/cmd/posix）无状态执行器
│       │   ├── session.go               # 双通道哨兵持久化管道会话管理器
│       │   ├── proc_windows.go          # Job Object 进程树清理 + CP_ACP UTF-8 回退解码
│       │   ├── proc_unix.go             # Setpgid 进程组清理
│       │   └── shell_test.go
│       ├── config/
│       │   ├── config.go                # TOML / 环境变量 / 默认值合并与归一化
│       │   └── config_test.go
│       └── client/
│           ├── uuid.go                  # crypto/rand UUID v4 与每进程 instance_id 生成
│           ├── dedup.go                 # 有界 TTL req_id 去重缓存（At-Most-Once）
│           ├── client.go                # WS 连接、注册、心跳、并发 tool_call 调度、指数退避重连
│           └── client_test.go
└── server/                              # go 1.27 — go-sdk v1.9.1 + gorilla/websocket + go:embed
    ├── go.mod
    ├── cmd/rmcp-server/
    │   └── main.go                      # HTTP/TLS 服务启动、路由装配、优雅关闭
    └── internal/
        ├── hub/
        │   ├── ratelimit.go             # 每 IP 认证失败限流器
        │   ├── hub.go                   # SHA-256(UUID) 注册表、Schema 校验、同进程重连接管、RPC 多路复用
        │   └── hub_test.go
        ├── mcpbridge/
        │   ├── bridge.go                # server.AddTool 动态透传 + Streamable HTTP 鉴权路由
│       │   └── bridge_test.go           # 全链路端到端集成测试（模拟 Agent + 真实服务端 + MCP SDK Client）
        └── web/
            ├── web.go                   # GET /、GET /api/clients（严格脱敏）、GET /healthz
            └── static/
                └── index.html           # 内嵌单文件运维 Web UI
```

### 9.2 Windows 兼容性矩阵

| 目标系统 | 适用编译工具链 | 备注 |
|---|---|---|
| Windows Server 2016 / 2019 / 2022 / 2025、Windows 10 / 11 | Go 1.27（`CGO_ENABLED=0`） | 直接 `.\build.ps1` 编译，单文件零 DLL 依赖 |
| Windows Server 2008 R2 / 2012 / 2012 R2、Windows 7 | Go 1.20.14（`.\build.ps1 -LegacyWin`） | `protocol/` 与 `agent/` 严守 Go 1.20 语法与依赖，无需修改一行代码；产出 windows/amd64 与 windows/386 |
| Linux / macOS（`amd64` / `arm64`） | Go 1.27（`CGO_ENABLED=0`） | 直接交叉编译 |

`build.ps1` 行为：

- 无参数：编译当前平台的 `rmcp-server` 与 `rmcp-agent` 到 `dist/`；
- `-All`：交叉编译 server（linux amd64/arm64、windows amd64、darwin arm64）与 agent（windows amd64/386、linux amd64/arm64、darwin arm64）；
- `-LegacyWin`：使用 PATH 中的 `go1.20.14` 编译 agent（windows amd64/386，文件名带 `-legacy`）；
- 构建后复制 `rmcp-agent.example.toml` 到 `dist/`。

---

## 10. 验证与测试计划

### 10.1 当前自动化测试

1. **协议与校验测试**（`protocol/messages_test.go`）：`TestValidateUUIDToken`、`TestMaskAndDisplayLabel`、`TestValidateToolSpecs`，覆盖 UUID 边界/非法字符、显示名截断与脱敏、工具名校验、重复工具名、Schema 非 object、大小与数量上限。
2. **配置测试**（`agent/internal/config/config_test.go`）：`TestLoadTOMLAndPrecedence`、`TestLoadTOMLRejectsUnknownKey`，覆盖 TOML/环境变量优先级与未知 key 拒绝。
3. **环境探测测试**（`agent/internal/env/detect_test.go`）：`TestDetectHostEnv`，验证本机 Shell 探测与默认 Shell 选择。
4. **客户端测试**（`agent/internal/client/client_test.go`）：`TestNormalizeServerURL`、`TestDedupCacheAtMostOnce`、`TestNewUUIDv4`，覆盖 URL 规范化、去重缓存各状态与 UUID 生成。
5. **Shell 测试**（`agent/internal/shell/shell_test.go`）：
   - `TestExecOneShotAcrossDetectedShells`：分别使用本机探测到的 Shell 执行命令（含中文 UTF-8 输出、非零退出码、stderr、多行脚本）；
   - `TestExecOneShotTimeoutAndTruncation`：超时进程树清理与输出截断；
   - `TestPersistentSessionsPreserveState`：持久化管道会话保留 `cd`/变量状态与超时自毁恢复。
6. **能力裁剪与文件系统测试**（`agent/internal/caps/fs_test.go`）：`TestCapabilityFilteringAndDynamicSchema`、`TestFSToolsAndRootSandbox`，验证 `--caps` / `--readonly` / `--shells` 动态 Tool 与 `enum`、FS 工具及 `--root` 路径穿越/符号链接拦截。
7. **Hub 安全与重连测试**（`server/internal/hub/hub_test.go`）：`TestHubRedactionAntiHijackAndReconnectTakeover`、`TestAuthRateLimiter`，验证 `ListPublicClients()` 零 UUID 泄露、重复 UUID 被拒、同实例重连接管、限流器窗口行为。
8. **端到端 MCP 集成测试**（`server/internal/mcpbridge/bridge_test.go`）：`TestEndToEndStreamableHTTP`，启动真实 `rmcp-server` 路由与模拟 Agent（WebSocket 上报动态工具），使用 MCP SDK Client 经 **Streamable HTTP（Header & Path）** 调用 `tools/list` 与动态工具，验证 `/api/clients` 脱敏、Agent 断线后 UUID 立即返回 `401`、以及已移除的 `/sse` 与 `/sse/{uuid}` 返回 `404`。
9. **CI 验证**：`.github/workflows/release.yml` 在 `v0.1.0` 上执行全部测试、9 个二进制构建、多架构镜像构建推送与 Release 创建，全部成功。

本地验证命令：

```powershell
cd protocol; go test ./...
cd ../agent; go test ./...
cd ../server; go test ./...
```

### 10.2 手动验收清单

1. 启动 `rmcp-server`（或 `docker compose up -d`），分别启动两个 `rmcp-agent`（一个指定 `-name` + 默认全能力，一个不指定 `-name` + `-readonly`）。
2. 浏览器访问 Web 页面，核对：在线列表正确展示自定义名与 `****后4位`、各节点实际探测到的 Shell 标签与能力数，页面源码与 `/api/clients` 中无任何完整 UUID；确认页面配置示例仅包含 Streamable HTTP（Header / Path）与客户端启动示例。
3. 复制客户端终端的 UUID 接入本地 MCP 客户端，分别测试 `get_system_info`、`exec_command`（切换 `pwsh`/`gitbash`/`cmd`）、`shell_start/exec/list/close` 及 `read_file`/`write_file`/`edit_file`/`list_dir`/`grep_files`。
4. 确认旧客户端访问 `/sse` 或 `/sse/{uuid}` 得到 `404`。
5. 终止客户端进程，确认 Web 列表实时移除且原 UUID 立即返回 `401`；重启同一 Agent 进程模拟网络抖动，确认同 `instance_id` + 递增 `reconnect_seq` 可无缝接管，不同实例复用同一 UUID 被拒绝。
6. 通过 `docker compose up -d` 验证容器健康检查、`/healthz`、非 root 运行与只读根文件系统；通过 `deploy/nginx.conf` 验证 HTTPS、WebSocket `/ws/agent` 与 `/mcp` 流式调用。

---

## 附录：已落地的设计决策

1. **传输协议**：仅保留 MCP Streamable HTTP（2025-03-26），不再提供 Legacy SSE（2024-11-05）。
2. **能力模块默认集**：默认启用 `sysinfo,shell,session,fs`，均可通过 `--caps` / `--readonly` / `--shells` / `--root` / `--max-sessions` / `--max-output-kb` 裁剪与约束；若无任何工具则回退 `sysinfo`。
3. **Shell 探测范围**：Windows 探测 `pwsh`、`powershell`、`gitbash`、`cmd`（排除 WSL stub）；Linux/macOS 探测 `bash`、`zsh`、`sh`、`pwsh`。暂不显式支持 `wsl` / `cygwin`。
4. **服务端交付**：Docker / Docker Compose 为推荐部署方式，提供环境变量示例与 Nginx 示例；同时保留单文件二进制运行方式。
5. **版本与制品**：当前版本 `0.1.0`；GHCR 镜像 `ghcr.io/jsonsong89/remote-mcp-hub/server:0.1.0`（含 `latest`）与 GitHub Release 跨平台二进制均由 GitHub Actions 自动构建发布。
