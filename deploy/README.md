# 服务端部署示例（Docker 优先）

本目录提供 `rmcp-server` 的示例部署配置：

| 文件 | 说明 |
| --- | --- |
| `../Dockerfile` | `rmcp-server` 多阶段构建镜像（非 root 运行，内置 `/healthz` 健康检查） |
| `../docker-compose.yml` | Docker Compose 部署示例（仅绑定 `127.0.0.1:8080`） |
| `rmcp-server.env.example` | 服务端环境变量配置示例 |
| `nginx.conf` | Nginx HTTPS + WebSocket + Streamable HTTP 反向代理示例 |

## 1. Docker Compose 部署（推荐）

```bash
# 1) 准备配置
cp deploy/rmcp-server.env.example deploy/rmcp-server.env
# 编辑 deploy/rmcp-server.env：至少修改 RMCP_PUBLIC_URL 与 RMCP_SECRET

# 2) 拉取并启动（默认使用 ghcr.io/jsonsong89/remote-mcp-hub/server:0.1.0）
docker compose up -d

# 3) 查看状态与日志
docker compose ps
docker compose logs -f rmcp-server
curl http://127.0.0.1:8080/healthz
```

如需指定其他镜像版本：

```bash
RMCP_VERSION=0.1.0 docker compose up -d
```

如需本地从源码构建镜像，取消 `docker-compose.yml` 中 `build:` 段的注释后执行：

```bash
docker compose up -d --build
```

## 2. 直接使用 docker run

```bash
docker run -d \
  --name rmcp-server \
  --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -e RMCP_PUBLIC_URL=https://mcp.example.com \
  -e RMCP_TRUST_PROXY=true \
  -e RMCP_SECRET=change-me-to-a-long-random-secret \
  --read-only \
  --security-opt no-new-privileges:true \
  ghcr.io/jsonsong89/remote-mcp-hub/server:0.1.0
```

## 3. Nginx 反向代理

```bash
sudo cp deploy/nginx.conf /etc/nginx/conf.d/rmcp.conf
# 修改 server_name 与证书路径
sudo nginx -t && sudo nginx -s reload
```

要点：

- `/ws/agent` 需要 WebSocket 升级头；
- `/mcp` 使用 Streamable HTTP，可能返回流式响应，需要关闭 `proxy_buffering` 并放宽读写超时；
- 服务端位于反向代理后时应设置 `RMCP_TRUST_PROXY=true`（并仅信任可信代理来源）；
- 浏览器访问 `https://mcp.example.com` 可看到只读在线状态面板，不泄露完整 UUID。
