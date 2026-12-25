# remote-mcp-hub

基于 **C/S 反向连接 + 客户端能力动态上报** 的临时远程控制台 MCP 接管服务（Go 单文件零依赖实现）。

在远程主机（例如老旧 Windows Server、无桌面环境或位于 NAT 后的 Linux/Windows 主机）上运行单个 `rmcp-agent` 二进制主动回连公网 `rmcp-server`，即可在本地通过任意 MCP 客户端（Antigravity / Claude / Cursor 等）凭临时 UUID 安全接管远程控制台与文件系统；客户端退出后临时授权立即失效。

---

## 核心特性

- **环境自适应与选择性能力上报**：
  - 自动探测本机可用 Shell：Windows 支持 `pwsh`、`powershell`、`gitbash`（自动避开 WSL `System32\bash.exe` stub）、`cmd`；Linux/macOS 支持 `bash`、`zsh`、`sh`、`pwsh`。
  - 启动时按本机真实环境与 `--caps` / `--readonly` / `--shells` / `--root` 参数**动态构造 MCP Tool Schema（含精确的 `shell` 枚举）**上报给服务端，服务端透明中继、不硬编码工具。
- **工具层 AI-native，远端零模型零密钥**：
  - `sysinfo`：`get_system_info`
  - `shell`：`exec_command`（PowerShell 采用 UTF-16LE `-EncodedCommand` + UTF-8 强制输出；老旧中文 Windows 自动回退 `CP_ACP` 解码；Windows Job Object / Unix PGID 超时清理完整进程树）
  - `session`：`shell_start` / `shell_exec` / `shell_list` / `shell_close`（纯 stdin/stdout/stderr 管道 + 双通道随机哨兵帧同步，**无需 ConPTY**，完整兼容老旧 WinServer）
  - `fs`：`read_file` / `write_file` / `edit_file` / `list_dir` / `grep_files`（纯 Go 实现，支持 `--root` 沙箱约束）
- **MCP Streamable HTTP（2025-03-26）**：
  - `/mcp`（`Authorization: Bearer <uuid>`）与 `/mcp/{uuid}`
  - 不再提供 Legacy SSE（2024-11-05）端点
- **公网安全与零 UUID 泄露**：
  - Web 仪表盘与 `/api/clients` **永不展示或下发完整 UUID**；指定 `-name` 时展示自定义名称，否则仅展示 `****<UUID后4位>`；完整 UUID 仅在远程客户端终端可见。
  - 服务端内存以 `SHA-256(UUID)` 索引，内置每 IP 认证失败限流（`429`）、同进程 `instance_id` 断线重连无缝接管 + 第三方劫持拒绝、可选接入密钥 `-secret`。
- **跨公网高延迟容错与严格幂等（允许失败，不允许重复消费指令）**：
  - 服务端对单次 `tool_call` **绝不自动重发**，网络抖动/超时直接返回明确错误；
  - 客户端内置跨重连持久化的有界 TTL `req_id` 去重缓存（`DedupCache`），同一指令 ID 严格 **At-Most-Once** 执行，杜绝重复消费。
- **客户端同级 TOML 配置**：默认自动读取与二进制同目录的 `rmcp-agent.toml`，优先级：`CLI 参数 > 环境变量 (RMCP_*) > TOML 配置文件 > 默认值`。
- **老旧 WinServer 极限兼容**：`server/` 采用最新 **Go 1.27**；`protocol/` 与 `agent/` 严格保持 **Go 1.20** 语法与极简依赖，可直接用 Go 1.20 编译兼容 **Windows Server 2008 R2 / 2012 / 2012 R2**。

---

## 快速开始

### 1. 编译

```powershell
# 编译当前平台（产出 dist/rmcp-server.exe 与 dist/rmcp-agent.exe）
.\build.ps1

# 交叉编译 Windows / Linux / macOS 全平台单文件二进制
.\build.ps1 -All

# 可选：使用 Go 1.20.14 编译支持 WinServer 2008 R2 / 2012 / 2012 R2 的客户端
.\build.ps1 -LegacyWin
```

### 2. 部署服务端（公网服务器）

#### 方式 A：Docker Compose（推荐）

GitHub Container Registry 镜像：`ghcr.io/jsonsong89/remote-mcp-hub/server:0.1.0`（同时提供 `linux/amd64` 与 `linux/arm64`）。

```bash
# 准备部署配置
cp deploy/rmcp-server.env.example deploy/rmcp-server.env
# 编辑 deploy/rmcp-server.env：修改 RMCP_PUBLIC_URL 与 RMCP_SECRET

# 启动服务（仅监听宿主机 127.0.0.1:8080，由 Nginx 提供 HTTPS）
docker compose up -d

# 检查状态
curl http://127.0.0.1:8080/healthz
```

`docker-compose.yml` 与配置示例见仓库根目录和 [`deploy/`](./deploy/)：
- [`docker-compose.yml`](./docker-compose.yml)
- [`deploy/rmcp-server.env.example`](./deploy/rmcp-server.env.example)
- [`deploy/nginx.conf`](./deploy/nginx.conf)
- [`deploy/README.md`](./deploy/README.md)

#### 方式 B：直接运行二进制

```bash
./rmcp-server \
  -listen :8080 \
  -public-url https://mcp.example.com \
  -trust-proxy \
  -rate-limit 20
```

浏览器访问 `https://mcp.example.com` 即可查看当前在线连接与 MCP 配置示例（页面不暴露任何完整 UUID）。

### 3. 启动客户端（远程 WinServer / Linux）

**方式 A：命令行启动**
```powershell
.\rmcp-agent.exe -server https://mcp.example.com -user administrator -name WinServer-Prod
```

**方式 B：同目录 TOML 配置文件**
将 [rmcp-agent.example.toml](./rmcp-agent.example.toml) 复制为 `rmcp-agent.toml` 放在 `rmcp-agent.exe` 同级目录，直接双击或执行：
```powershell
.\rmcp-agent.exe
```

连接成功后，远程终端会打印本次临时授权 UUID 及可直接使用的 MCP 地址。按 `Ctrl+C` 退出即刻撤销授权。

### 4. 本地 MCP 客户端配置示例

**Streamable HTTP（Header 认证，推荐）：**
```json
{
  "mcpServers": {
    "remote-console": {
      "type": "streamable-http",
      "url": "https://mcp.example.com/mcp",
      "headers": {
        "Authorization": "Bearer <CLIENT_TERMINAL_UUID>"
      }
    }
  }
}
```

**Streamable HTTP（路径认证）：**
```json
{
  "mcpServers": {
    "remote-console": {
      "type": "streamable-http",
      "url": "https://mcp.example.com/mcp/<CLIENT_TERMINAL_UUID>"
    }
  }
}
```

---

## 反向代理配置要点（Nginx）

完整示例见 [`deploy/nginx.conf`](./deploy/nginx.conf)。若将 `rmcp-server` 部署在 Nginx 后方，需同时开启 WebSocket 升级并关闭缓冲（同时服务端传入 `-trust-proxy` 或设置 `RMCP_TRUST_PROXY=true`）：

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl;
    http2 on;
    server_name mcp.example.com;

    ssl_certificate     /etc/nginx/certs/fullchain.pem;
    ssl_certificate_key /etc/nginx/certs/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;

        # WebSocket (/ws/agent)
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;

        # Streamable HTTP (/mcp) 流式响应禁缓冲与长连接超时
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }
}
```

---

## 模块结构

```text
remote-mcp-hub/
├── go.work                    # Go 1.27 Workspace
├── build.ps1                  # 本机 / 全平台交叉编译 / Go 1.20 遗留 WinServer 构建脚本
├── Dockerfile                 # rmcp-server 多阶段构建镜像
├── docker-compose.yml         # Docker Compose 部署示例
├── deploy/                    # 部署配置示例（env / nginx / README）
├── .github/workflows/         # GitHub Actions：测试、二进制构建、GHCR 镜像发布、Release
├── rmcp-agent.example.toml    # 客户端同级 TOML 配置模板
├── protocol/                  # Go 1.20，零外部依赖，共享 WebSocket 帧与校验逻辑
├── agent/                     # Go 1.20，客户端（环境探测、多 Shell 执行、持久化会话、FS 工具、TOML 配置、幂等去重）
└── server/                    # Go 1.27，服务端（SHA-256 Hub、限流、动态 MCP 桥接、内嵌 Web UI）
```
