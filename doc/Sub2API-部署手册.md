# Sub2API 部署手册（Docker Compose + Nginx）

> 适用版本：`weishaw/sub2api:0.2.28`
> 本文档基于一次真实部署整理（京东云 Ubuntu 22.04，国内网络），包含拉取、部署、反代、HTTPS、运维与踩坑记录。
> **适用范围（2026-12-14 更新）：仅适用于京东云 Docker 测试环境。** 生产机（阿里云东京 `8.216.38.4`）是非 Docker 的 systemd 单二进制部署，请以 `doc/DEPLOYED-8.216.38.4.md` 为准，本文的 Compose/容器命令与路径不可照搬到生产。

---

## 目录

1. [项目速览](#1-项目速览)
2. [准备工作](#2-准备工作)
3. [第一步：拉取项目](#3-第一步拉取项目)
4. [第二步：安装 Docker](#4-第二步安装-docker)
5. [第三步：写配置](#5-第三步写配置)
6. [第四步：启动与验证](#6-第四步启动与验证)
7. [第五步：Nginx 反向代理](#7-第五步nginx-反向代理)
8. [第六步：HTTPS 证书](#8-第六步https-证书)
9. [日常运维](#9-日常运维)
10. [常见问题排查](#10-常见问题排查)
11. [附录：本次部署记录](#11-附录本次部署记录)

---

## 1. 项目速览

**Sub2API** 是一个 AI API 网关：把 Claude / OpenAI / Gemini / Grok 等订阅账号（OAuth 或 API Key）聚合成账号池，对外签发自己的 API Key，负责鉴权、计费、限流、负载均衡和协议转发（Anthropic Messages / OpenAI Chat Completions / Responses / Gemini v1beta 之间可互转）。

- 技术栈：Go 1.27 + Gin + Ent；Vue 3 + Vite + Tailwind；PostgreSQL 15+；Redis 7+
- 镜像：`weishaw/sub2api`（Docker Hub，多架构 amd64/arm64）
- 许可证：LGPL-3.0
- 文档：中文 `README_CN.md`，仓库根目录

**两种运行模式**（关键选择）：

| 模式 | 开启方式 | 适用场景 |
|---|---|---|
| `standard` | 默认 | 完整 SaaS：多用户注册、余额/订阅扣费、支付渠道、分组权限 |
| `simple` | `RUN_MODE=simple` | 个人或内部团队：隐藏 SaaS 功能、**跳过计费**、只发 API Key |

> `simple` 模式在 `SERVER_MODE=release` 下必须同时设置 `SIMPLE_MODE_CONFIRM=true`，否则拒绝启动。这是防误上线的保护。

---

## 2. 准备工作

### 2.1 服务器要求

| 项 | 最低 | 建议 |
|---|---|---|
| CPU | 1 核 | 2 核 |
| 内存 | 2 GB | 4 GB（本次 3.8 GB 实测占用 <150 MB） |
| 磁盘 | 20 GB | 40 GB+（长上下文与日志会增长） |
| 系统 | 任意能跑 Docker 的 Linux | Ubuntu 22.04 / Debian 12 |

### 2.2 网络前提

- 服务器能出网（拉镜像、更新定价数据）。国内机器访问 Docker Hub 通常不通，需要在第 4 步配镜像加速。
- 入站需要 80/443（走域名）或一个自定义端口（走 IP）。

### 2.3 端口占用检查

```bash
ss -ltnp | grep -E ':(80|443|8080)\s' || echo "端口空闲"
```

---

## 3. 第一步：拉取项目

有两条路：**只取部署文件**（推荐，够用且快）或**克隆整个仓库**（需要改源码/看实现时）。

### 3.1 方式 A：只取 deploy 目录（推荐）

```bash
mkdir -p /opt/sub2api-deploy && cd /opt/sub2api-deploy

# 官方交互式准备脚本：下载 compose、生成密钥、建目录
curl -sSL https://raw.githubusercontent.com/Wei-Shaw/sub2api/main/deploy/docker-deploy.sh | bash

# 或者手动只取需要的两个文件
curl -fsSLO https://raw.githubusercontent.com/Wei-Shaw/sub2api/main/deploy/docker-compose.local.yml
curl -fsSLO https://raw.githubusercontent.com/Wei-Shaw/sub2api/main/deploy/.env.example
mv docker-compose.local.yml docker-compose.yml
cp .env.example .env
```

`deploy/` 目录里各文件的用途：

| 文件 | 用途 |
|---|---|
| `docker-compose.local.yml` | **推荐**。数据落本地目录（`./data`、`./postgres_data`、`./redis_data`），整个目录打包即可迁移 |
| `docker-compose.yml` | 使用命名卷，迁移需 `docker volume` 导出，不推荐新装 |
| `.env.example` | 全部可配置环境变量的清单，带注释，是查参数的第一手资料 |
| `docker-deploy.sh` | 一键准备：生成 `JWT_SECRET`/`TOTP_ENCRYPTION_KEY`/`POSTGRES_PASSWORD` 并写入 `.env` |
| `install.sh` | 二进制部署（systemd）用的一键脚本，非 Docker 路线 |

### 3.2 方式 B：克隆整个仓库

```bash
git clone --depth 1 https://github.com/Wei-Shaw/sub2api.git
cd sub2api/deploy
cp .env.example .env
chmod 600 .env
```

> 仓库默认分支是 `master`，但 `deploy/` 下的文件在 `main` 上也能取到（本文档使用的是 `main` 路径）。

### 3.3 国内网络拉不动怎么办

`raw.githubusercontent.com` / `github.com` 在国内经常超时。按可用性从高到低试：

```bash
# 1) 换域名镜像
curl -fsSL https://raw.githubusercontent.com/Wei-Shaw/sub2api/main/deploy/docker-compose.local.yml

# 2) 公共加速前缀（任选其一，可能失效）
curl -fsSL https://ghproxy.net/https://raw.githubusercontent.com/Wei-Shaw/sub2api/main/deploy/docker-compose.local.yml
curl -fsSL https://raw.gitmirror.com/Wei-Shaw/sub2api/main/deploy/docker-compose.local.yml
curl -fsSL https://cdn.jsdelivr.net/gh/Wei-Shaw/sub2api@main/deploy/docker-compose.local.yml

# 3) git 加速克隆
git clone --depth 1 https://ghproxy.net/https://github.com/Wei-Shaw/sub2api.git

# 4) 本机下载后 scp 上传（最稳）
scp docker-compose.yml .env root@<服务器IP>:/opt/sub2api/
```

**兜底方案**：仓库里的 `docker-compose.yml` 只有 300 行、结构固定，可以直接照第 5.2 节的精简版手写，不依赖任何下载。

---

## 4. 第二步：安装 Docker

### 4.1 优先用发行版仓库（国内可用性最好）

Ubuntu / Debian：

```bash
apt-get update
apt-get install -y docker.io docker-compose-v2
docker --version && docker compose version
```

CentOS / RHEL / Rocky：

```bash
dnf install -y dnf-plugins-core
dnf config-manager --add-repo https://download.docker.com/linux/centos/docker-ce.repo
dnf install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin
```

> 注意：官方 `get.docker.com` 脚本和 `download.docker.com` 在国内常被重置。**Ubuntu 的 `docker.io` 包就是官方 Docker 29.x**，版本完全够用，优先选它。

启动并设置开机自启：

```bash
systemctl enable --now docker
systemctl is-enabled docker   # 应输出 enabled
```

### 4.2 配置镜像加速（国内必需）

```bash
mkdir -p /etc/docker
cat > /etc/docker/daemon.json <<'EOF'
{
  "registry-mirrors": [
    "https://docker.m.daocloud.io",
    "https://docker.1ms.run",
    "https://docker.1panel.live"
  ],
  "log-driver": "json-file",
  "log-opts": { "max-size": "50m", "max-file": "3" }
}
EOF
systemctl restart docker
docker info | grep -A4 'Registry Mirrors'
```

**实测结论**（2026-12）：`docker.1ms.run` 明显最快，`docker.m.daocloud.io` 可用但会卡在部分层不动，`hub-mirror.c.163.com` 与官方源均不可达。若 `docker pull` 长时间停在某个 layer：

```bash
# 直连某个镜像源拉取，再打回原名
docker pull docker.1ms.run/weishaw/sub2api:0.2.28
docker tag  docker.1ms.run/weishaw/sub2api:0.2.28 weishaw/sub2api:0.2.28
```

### 4.3 验证镜像源可达（可选）

```bash
for u in https://docker.m.daocloud.io/v2/ https://docker.1ms.run/v2/ https://docker.1panel.live/v2/; do
  printf '%-40s ' "$u"; curl -sS --max-time 8 -o /dev/null -w '%{http_code}\n' "$u"
done
# 401 或 200 都算通（401 是正常的鉴权挑战），000 表示不通
```

---

## 5. 第三步：写配置

### 5.1 `.env` 关键项

```bash
cd /opt/sub2api
umask 077

cat > .env <<EOF
# ---- 网络 ----
BIND_HOST=127.0.0.1          # 只监听本地，公网走 Nginx；不打算用 Nginx 才改 0.0.0.0
SERVER_PORT=8080

# ---- 运行模式 ----
RUN_MODE=simple
SIMPLE_MODE_CONFIRM=true     # simple + release 必填
TZ=Asia/Shanghai             # 影响数据库时间戳、"今天"统计边界

# ---- 数据库 ----
POSTGRES_USER=sub2api
POSTGRES_PASSWORD=$(openssl rand -hex 24)
POSTGRES_DB=sub2api

# ---- Redis ----
REDIS_PASSWORD=$(openssl rand -hex 24)

# ---- 会话与 2FA（必须固定，否则重启后登录态/2FA 全部失效）----
JWT_SECRET=$(openssl rand -hex 32)
TOTP_ENCRYPTION_KEY=$(openssl rand -hex 32)

# ---- 管理员（留空则程序随机生成，仅打印一次到日志）----
ADMIN_EMAIL=
ADMIN_PASSWORD=

# ---- 镜像版本（务必固定 tag，别用 latest）----
IMAGE_TAG=0.2.28
EOF
chmod 600 .env
```

必填项速查：

| 变量 | 必填 | 说明 |
|---|---|---|
| `POSTGRES_PASSWORD` | ✅ | 缺失会导致 compose 直接报错退出 |
| `JWT_SECRET` | ✅ 强烈建议 | 不固定则每次重启签发新签，用户全部掉线 |
| `TOTP_ENCRYPTION_KEY` | ✅ 强烈建议 | 不固定则已有 2FA 配置全部失效 |
| `BIND_HOST` | — | 默认 `0.0.0.0`；有反代就改 `127.0.0.1` |
| `RUN_MODE` | — | `standard`（默认）/ `simple` |
| `TZ` | — | 建议显式设为 `Asia/Shanghai` |
| `ADMIN_EMAIL` / `ADMIN_PASSWORD` | — | 留空自动生成；不要用 `admin@example.com` 这种可猜账号 |

> 如果没设 `ADMIN_EMAIL`，首次启动日志里会有：
> `Generated admin email (login username): admin-xxxx@sub2api.local`
> `Generated admin password (one-time): ...`
> **这行密码只打印一次**，务必当场记录。

### 5.2 `docker-compose.yml`

下面是精简可用版（内嵌环境变量，不依赖官方文件，含健康检查与依赖顺序）：

```yaml
services:
  sub2api:
    image: weishaw/sub2api:${IMAGE_TAG:-0.2.28}
    container_name: sub2api
    restart: unless-stopped
    security_opt: ["no-new-privileges:true"]
    ulimits:
      nofile: { soft: 100000, hard: 100000 }
    ports:
      - "${BIND_HOST:-127.0.0.1}:${SERVER_PORT:-8080}:8080"
    volumes:
      - ./data:/app/data:Z
    environment:
      - AUTO_SETUP=true
      - SERVER_HOST=0.0.0.0
      - SERVER_PORT=8080
      - SERVER_MODE=release
      - RUN_MODE=${RUN_MODE:-simple}
      - SIMPLE_MODE_CONFIRM=${SIMPLE_MODE_CONFIRM:-true}
      - DATABASE_HOST=postgres
      - DATABASE_PORT=5432
      - DATABASE_USER=${POSTGRES_USER:-sub2api}
      - DATABASE_PASSWORD=${POSTGRES_PASSWORD:?POSTGRES_PASSWORD is required}
      - DATABASE_DBNAME=${POSTGRES_DB:-sub2api}
      - DATABASE_SSLMODE=disable
      - REDIS_HOST=redis
      - REDIS_PORT=6379
      - REDIS_PASSWORD=${REDIS_PASSWORD:-}
      - ADMIN_EMAIL=${ADMIN_EMAIL:-}
      - ADMIN_PASSWORD=${ADMIN_PASSWORD:-}
      - JWT_SECRET=${JWT_SECRET:?JWT_SECRET is required}
      - TOTP_ENCRYPTION_KEY=${TOTP_ENCRYPTION_KEY:-}
      - TZ=${TZ:-Asia/Shanghai}
      - SECURITY_URL_ALLOWLIST_ENABLED=false
      - GATEWAY_MAX_BODY_SIZE=${GATEWAY_MAX_BODY_SIZE:-268435456}
    depends_on:
      postgres: { condition: service_healthy }
      redis:    { condition: service_healthy }
    networks: [sub2api-network]
    healthcheck:
      test: ["CMD", "wget", "-q", "-T", "5", "-O", "/dev/null", "http://localhost:8080/health"]
      interval: 30s
      timeout: 10s
      retries: 3
      start_period: 40s

  postgres:
    image: postgres:18-alpine
    container_name: sub2api-postgres
    restart: unless-stopped
    ulimits:
      nofile: { soft: 100000, hard: 100000 }
    volumes:
      - ./postgres_data:/var/lib/postgresql/data:Z
    environment:
      - POSTGRES_USER=${POSTGRES_USER:-sub2api}
      - POSTGRES_PASSWORD=${POSTGRES_PASSWORD:?POSTGRES_PASSWORD is required}
      - POSTGRES_DB=${POSTGRES_DB:-sub2api}
      - PGDATA=/var/lib/postgresql/data
      - TZ=${TZ:-Asia/Shanghai}
    networks: [sub2api-network]
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U ${POSTGRES_USER:-sub2api} -d ${POSTGRES_DB:-sub2api}"]
      interval: 10s
      timeout: 5s
      retries: 5
      start_period: 10s

  redis:
    image: redis:8-alpine
    container_name: sub2api-redis
    restart: unless-stopped
    ulimits:
      nofile: { soft: 100000, hard: 100000 }
    volumes:
      - ./redis_data:/data:Z
    command: ["redis-server", "--save", "60", "1", "--appendonly", "yes", "--appendfsync", "everysec", "--requirepass", "${REDIS_PASSWORD:-}"]
    environment:
      - TZ=${TZ:-Asia/Shanghai}
      - REDISCLI_AUTH=${REDIS_PASSWORD:-}
    networks: [sub2api-network]
    healthcheck:
      test: ["CMD", "redis-cli", "ping"]
      interval: 10s
      timeout: 5s
      retries: 5
      start_period: 5s

networks:
  sub2api-network:
    driver: bridge
```

几个容易写错的点：

- `${POSTGRES_PASSWORD:?}` 是 compose 的必填校验，缺了直接报错而不是起一个空密码数据库。
- `postgres`/`redis` **不要** `ports:` 映射到宿主机，应用走内部网络即可，少暴露两个端口。
- `:Z` 后缀是 SELinux 机器（CentOS/Rocky）需要的，Ubuntu 上无害。
- `depends_on` 必须带 `condition: service_healthy`，否则应用会比数据库先起来然后连不上。
- `GATEWAY_MAX_BODY_SIZE` 默认 256 MB，对应 Nginx 侧要同步放大 `client_max_body_size`。

### 5.3 建数据目录

```bash
mkdir -p data postgres_data redis_data
```

---

## 6. 第四步：启动与验证

### 6.1 启动

```bash
cd /opt/sub2api
docker compose pull      # 首次拉镜像，国内建议先按 4.2 配好加速
docker compose up -d
docker compose ps
```

期望输出三个容器，`sub2api` 先是 `health: starting`，约 30–40 秒后变 `healthy`。

### 6.2 验证

```bash
# 1) 健康检查
curl -s http://127.0.0.1:8080/health
# {"status":"ok"}

# 2) 容器状态与重启策略
docker inspect -f '{{.Name}} {{.HostConfig.RestartPolicy.Name}}' sub2api sub2api-postgres sub2api-redis

# 3) 管理员凭据（首次启动）
docker logs sub2api 2>&1 | grep -iE 'admin|password' | tail -8

# 4) 密码只显示一次，确认已入库
docker logs sub2api 2>&1 | grep -c 'Admin user created'   # 应为 1
```

### 6.3 启动失败怎么办

```bash
docker compose logs --tail=100 sub2api
```

常见原因：

| 日志特征 | 原因 |
|---|---|
| `POSTGRES_PASSWORD is required` | `.env` 缺 `POSTGRES_PASSWORD`，或 compose 没在 `.env` 同目录执行 |
| `refusing to run in simple mode` / simple 相关报错 | 缺 `SIMPLE_MODE_CONFIRM=true` |
| `connection refused` 连 postgres | `depends_on` 没写 healthy 条件，或 postgres 起不来（看它的日志） |
| `database "sub2api" does not exist` | 改过 `POSTGRES_DB` 但旧数据卷还在，属配置漂移 |

---

## 7. 第五步：Nginx 反向代理

即使暂时用 IP 直连，也建议前面挂 Nginx：统一入口、方便后续上 HTTPS、能改超时和缓冲。

### 7.1 安装

```bash
apt-get install -y nginx
nginx -v
```

### 7.2 WebSocket 映射（必需）

Sub2API 的 Codex / Responses 链路会走 WebSocket，Nginx 需要 `Connection` 头的 map：

```bash
cat > /etc/nginx/conf.d/00-upgrade-map.conf <<'EOF'
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}
EOF
```

### 7.3 域名入口

```bash
cat > /etc/nginx/conf.d/sub2api.conf <<'EOF'
server {
    listen 80;
    listen [::]:80;
    server_name api.example.com;

    # 关键：Nginx 默认丢弃下划线请求头，会导致粘性会话（session_id）失效
    underscores_in_headers on;

    client_max_body_size 256m;      # 与 GATEWAY_MAX_BODY_SIZE 对齐
    client_body_timeout 600s;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;

        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header X-Forwarded-Host  $host;

        proxy_set_header Upgrade    $http_upgrade;
        proxy_set_header Connection $connection_upgrade;

        # 流式（SSE）必需：关闭缓冲，拉长超时
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
        chunked_transfer_encoding on;
    }
}
EOF
nginx -t && systemctl reload nginx
```

### 7.4 IP 直连入口（无域名时）

没有可用域名时，把默认站点指向应用即可。注意要处理掉发行版自带的 `default` 站点，否则 `default_server` 冲突：

```bash
# Ubuntu 自带默认站点会占用 default_server，先备份再禁用
cp -a /etc/nginx/sites-enabled/default /root/nginx-default-site.bak 2>/dev/null || true
rm -f /etc/nginx/sites-enabled/default

cat > /etc/nginx/sites-available/sub2api-ip <<'EOF'
server {
    listen 80 default_server;
    listen [::]:80 default_server;
    server_name _;

    underscores_in_headers on;
    client_max_body_size 256m;
    client_body_timeout 600s;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host              $host;
        proxy_set_header X-Real-IP         $remote_addr;
        proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade           $http_upgrade;
        proxy_set_header Connection        $connection_upgrade;
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }
}
EOF
ln -sfn /etc/nginx/sites-available/sub2api-ip /etc/nginx/sites-enabled/sub2api-ip
nginx -t && systemctl reload nginx
```

两种入口（域名 + IP 默认站点）可以共存，域名没解析好之前 IP 照常能用。

### 7.5 反代后把应用收回本地

```bash
cd /opt/sub2api
sed -i 's/^BIND_HOST=.*/BIND_HOST=127.0.0.1/' .env
docker compose up -d     # 端口配置变了会自动重建容器
ss -ltn | grep 8080      # 应显示 127.0.0.1:8080，而不是 0.0.0.0:8080
```

### 7.6 防火墙

```bash
# firewalld（CentOS 系）
firewall-cmd --permanent --add-service=http --add-service=https && firewall-cmd --reload
# ufw（Ubuntu）
ufw allow 80/tcp && ufw allow 443/tcp
```

**云服务器还要单独放行安全组**，这一步经常被忘（见 10.5）。

---

## 8. 第六步：HTTPS 证书

### 8.1 前提

- 域名的 A 记录**已指向本机公网 IP**
- 80 端口从公网可达（HTTP-01 校验需要）
- 能接受 Let's Encrypt 的 90 天有效期（certbot 会自动续）

### 8.2 申请

```bash
apt-get install -y certbot python3-certbot-nginx
certbot --nginx -d api.example.com \
  --non-interactive --agree-tos --redirect \
  -m you@example.com
```

`--redirect` 会自动加 301 跳转，certbot 还会往 `nginx.conf` 里塞续期用的临时 server 块。

### 8.3 验证与续期

```bash
curl -sI https://api.example.com | head -3
certbot renew --dry-run          # 续期演练
systemctl list-timers | grep certbot
```

### 8.4 DNS-01 备选（80 被占用或无法对外开放时）

```bash
apt-get install -y python3-certbot-dns-cloudflare
cat > /root/.secrets/cloudflare.ini <<'EOF'
dns_cloudflare_api_token = <你的 CF Token>
EOF
chmod 600 /root/.secrets/cloudflare.ini

certbot certonly --dns-cloudflare \
  --dns-cloudflare-credentials /root/.secrets/cloudflare.ini \
  -d api.example.com --agree-tos -m you@example.com --non-interactive
```

用 DNS-01 时 Nginx 里的 `ssl_certificate` 要手动指向 `/etc/letsencrypt/live/<域名>/fullchain.pem`。

### 8.5 常见拦截：云厂商"未备案域名"

中国大陆服务器接入未备案域名时，云厂商会在边缘拦截。**现象很有特征**：

```bash
curl -sI http://你的域名
# HTTP/1.1 403 Forbidden
# Server: JDTP            ← 京东云；阿里云类似（返回其拦截页）
# <title>网页禁止访问</title>

curl -skI https://你的域名
# curl: (35) SSL_ERROR_SYSCALL   ← 443 按 SNI 直接重置连接

curl -sI http://<服务器IP>        # 用 IP 访问则正常
# HTTP/1.1 404 Not Found
# Server: nginx/...
```

判断方法（重要）：拿一个**已知已备案**的域名做对照，例如把 `www.qq.com` 的 Host/SNI 打到你的 IP 上：

```bash
curl -skI --resolve www.qq.com:443:<你的IP> https://www.qq.com/
```

如果连它也重置，说明云厂商是**按"是否在本平台接入备案"做白名单**，而不是判断域名本身有没有备案——此时在阿里云/其他云已有的备案**不生效**，必须在当前云厂商做**接入备案**。

临时可用方案：

| 方案 | 说明 |
|---|---|
| IP 直连 + HTTP | 立刻可用，但明文，仅适合临时验证 |
| IP + 自签证书 | 浏览器/客户端会告警，不适合生产 |
| Cloudflare Tunnel | 纯出站连接，绕开入站拦截，边缘终止 TLS，免备案；国内回程延迟略高 |
| 换境外/香港服务器 | 无备案要求，可直接用 LE 证书 |
| 接入备案 | 长期正解，几个工作日 |

---

## 9. 日常运维

### 9.1 常用命令

```bash
cd /opt/sub2api

docker compose ps                        # 状态
docker compose logs -f --tail=100 sub2api
docker compose restart sub2api
docker compose down && docker compose up -d

docker stats --no-stream                 # 资源占用
```

### 9.2 升级

```bash
cd /opt/sub2api
sed -i 's/^IMAGE_TAG=.*/IMAGE_TAG=0.2.29/' .env
docker compose pull
docker compose up -d
docker compose ps
```

升级前先备份（见 9.3）。注意版本升级可能带**破坏性变更**，`latest` 与具体 tag 的行为差异要看 release notes；生产环境建议先看 changelog 再动。

### 9.3 备份

```bash
# 全量（应用数据 + 数据库 + Redis + 配置）
tar czf /root/sub2api-$(date +%F).tar.gz \
  -C /opt/sub2api data postgres_data redis_data .env

# 只备份数据库（逻辑备份，更稳）
docker exec sub2api-postgres pg_dump -U sub2api sub2api | gzip > /root/sub2api-db-$(date +%F).sql.gz
```

恢复数据库：

```bash
gunzip -c /root/sub2api-db-2026-12-10.sql.gz | docker exec -i sub2api-postgres psql -U sub2api -d sub2api
```

### 9.4 迁移到新服务器

```bash
# 源
docker compose down
tar czf sub2api-migrate.tar.gz -C /opt sub2api
# 目标
tar xzf sub2api-migrate.tar.gz -C /opt
cd /opt/sub2api && docker compose up -d
```

因为数据落的是本地目录（`docker-compose.local.yml` 的设计意图），迁移不需要导出 Docker volume。

### 9.5 模式切换

```bash
# simple → standard（开启多用户计费）
sed -i 's/^RUN_MODE=.*/RUN_MODE=standard/' .env
sed -i '/^SIMPLE_MODE_CONFIRM=/d' .env
docker compose up -d
```

数据不会丢，但要注意：simple 模式下的用量记录没有走过扣费流程，切到 standard 后历史账单不会自动补。

### 9.6 安全加固清单

- [ ] 管理员改成强密码，开启 2FA（TOTP）
- [ ] `.env` 权限 `600`，不要提交到任何仓库
- [ ] `BIND_HOST=127.0.0.1`，应用不直接对公网
- [ ] postgres/redis 不做端口映射
- [ ] 安全组只放行 80/443（或限制来源 IP）
- [ ] 镜像固定 tag，不用 `latest`
- [ ] 定期 `pg_dump` 备份并异地保存
- [ ] 面板里给 API Key 设限额（额度 / 5h / 1d / 7d 窗口）

---

## 10. 常见问题排查

### 10.1 拉镜像卡住不动

现象：`docker pull` 停在某个 layer，`docker system df` 显示的体积不再增长。

```bash
docker pull docker.1ms.run/weishaw/sub2api:0.2.28   # 换源直拉
docker tag  docker.1ms.run/weishaw/sub2api:0.2.28 weishaw/sub2api:0.2.28
```

### 10.2 粘性会话失效（多账号场景）

Codex 客户端靠 `session_id` 这类**带下划线**的请求头维持会话，Nginx 默认会丢掉它们：

```nginx
underscores_in_headers on;
```

### 10.3 流式响应被截断 / 长时间无输出

```nginx
proxy_buffering off;
proxy_request_buffering off;
proxy_read_timeout 3600s;
proxy_send_timeout 3600s;
```

同时确认 `proxy_http_version 1.1;`（否则 SSE 走不了）。

### 10.4 WebSocket 握手失败

报 `unknown "connection_upgrade" variable` → 缺少 7.2 的 `map` 块；报 400 → `Connection` 头没设成 `$connection_upgrade`。

### 10.5 端口从外网连不上（安全组）

诊断顺序：

```bash
# 1) 服务在听吗
ss -ltnp | grep :8080

# 2) 本机能访问吗
curl -sS http://127.0.0.1:8080/health

# 3) 外网 TCP 能握手吗
nc -vz <公网IP> 8080

# 4) 关键：包到底到了没（在服务器上抓）
tcpdump -i any -n -c 20 "tcp port 8080"
```

若第 3 步"握手成功"但第 4 步**抓不到任何包**，且 HTTP 返回 `Empty reply from server`，就是云安全组未放行——有些云的网关会代答 SYN，让人误以为端口通了。去控制台加规则，别在服务器上找问题。

### 10.6 重启后要重新登录 / 2FA 全失效

`.env` 里 `JWT_SECRET` 或 `TOTP_ENCRYPTION_KEY` 为空，程序每次启动随机生成。补上固定值再重启（注意：换新 `JWT_SECRET` 会让当前会话失效一次，属正常）。

### 10.7 管理员密码忘了

管理员密码是 bcrypt 存储的，**无法反查**，只能重置。按风险从低到高：

1. **从日志里找首次生成的密码**（仅第一次启动打印过一次，容器日志未被清空时还在）：

   ```bash
   docker logs sub2api 2>&1 | grep -A1 'Generated admin'
   ```

   如果容器重建过，日志已丢，跳到 2。

2. **用 `ADMIN_*` 环境变量重启**，然后看日志有没有重新生成：

   ```bash
   cd /opt/sub2api
   # 先备份
   tar czf /root/sub2api-before-reset.tar.gz -C /opt/sub2api data postgres_data .env
   # 写入固定账号后重建
   sed -i '/^ADMIN_EMAIL=/d;/^ADMIN_PASSWORD=/d' .env
   printf 'ADMIN_EMAIL=admin@your.local\nADMIN_PASSWORD=%s\n' "$(openssl rand -hex 16)" >> .env
   docker compose up -d && docker compose logs -f --tail=50 sub2api
   ```

   注意：该逻辑通常只在**管理员不存在时创建**，已有账号未必被覆盖。若日志里出现的是 `Admin user already exists` 之类的信息，说明没有重置，需要走第 3 步。

3. **数据库层重置**（有风险，必须先备份）：把新密码用 bcrypt 算成 hash 再更新，不要直接删用户行——用户可能被 API Key、用量等表外键引用。

   ```bash
   # 生成 bcrypt hash（任选一种环境）
   htpasswd -nbBC 10 "" '你的新密码' | tr -d ':\n' | sed 's/^\$2y/$2a/'
   python3 -c "import bcrypt;print(bcrypt.hashpw(b'你的新密码', bcrypt.gensalt()).decode())" 2>/dev/null

   # 更新（确认表名/列名后再执行）
   docker exec -it sub2api-postgres psql -U sub2api -d sub2api \
     -c "UPDATE users SET password_hash='<上一步的hash>' WHERE email='admin-xxxx@sub2api.local';"
   ```

   `users` 表名与密码列名以实际 schema 为准，先 `\d users` 确认再动手。

### 10.8 内存占用看着很小，正常吗

正常。空载实测：应用约 29 MB、PostgreSQL 约 76 MB、Redis 约 6 MB。压力主要来自长上下文请求体（`GATEWAY_MAX_BODY_SIZE`）和并发连接数，不来自容器基础开销。

---

## 11. 附录：本次部署记录

环境：京东云 Ubuntu 22.04.3 LTS / 2 vCPU / 3.8 GB / 59 GB
域名：`token.llmplatform.cn`（Cloudflare DNS only）
模式：`simple`

实际执行顺序（时间线）：

| 时间 | 操作 | 结果 |
|---|---|---|
| 21:03 | 探测服务器 | 无 Docker，apt 源指向 `mirrors.jdcloudcs.com` |
| 21:07 | `apt install docker.io docker-compose-v2` | Docker 29.1.3 / Compose 2.40.3 |
| 21:08 | 探镜像源 | `docker.1ms.run` 最快；官方源与 163 不可达 |
| 21:10 | 配 `daemon.json` + 重启 docker | 镜像加速生效 |
| 21:16 | 写 `/opt/sub2api/{.env,docker-compose.yml}` | 密钥随机生成，`600` 权限 |
| 21:32 | `docker compose up -d` | 三容器 healthy，`/health` = `{"status":"ok"}` |
| 21:32 | 读取首启日志 | 自动生成管理员 `admin-cc604e899999@sub2api.local` |
| 21:33 | 装 nginx + certbot | nginx 1.18.0 / certbot 1.21.0 |
| 21:34 | 配域名 vhost | 本机经 nginx 返回 200 |
| 21:35 | 公网测域名 | **403 `Server: JDTP`**，京东云未备案拦截 |
| 21:36 | 用 `www.qq.com` SNI 对照 | 同样被重置 → 确认为"仅放行本平台接入备案域名" |
| 21:43 | 改走 IP 直连 | nginx `default_server` 反代 8080，`BIND_HOST` 收回 `127.0.0.1` |
| 21:44 | 公网验证 | `http://<IP>/health` 200，登录接口返回 admin token |

踩过的三个坑：

1. **`download.docker.com` / `registry-1.docker.io` 均不通** → 改用 Ubuntu 仓库的 `docker.io` + 国内镜像加速，`docker.1ms.run` 直拉再 `docker tag`。
2. **镜像拉取卡在 151.8 MB 不动** → 换源直拉成功，说明是镜像源限速/断流，不是本地网络问题。
3. **域名被云厂商拦截**，且 443 按 SNI 重置、80 返回 `JDTP` 拦截页 → 属备案接入问题，非配置错误；临时改 IP 直连，长期做接入备案后切回域名 + Let's Encrypt。

---

## 12. 出站代理（国内服务器必读）

部署在本体无法访问 OpenAI / Gemini 的服务器上时，Sub2API 虽然能跑、面板能开，但**网关发往上游的请求会全部失败**。这不是应用的问题，是出口问题。

判断方法：

```bash
for u in https://api.openai.com/v1/models https://api.anthropic.com/v1/models \
         https://generativelanguage.googleapis.com/v1beta/models; do
  printf '%-52s ' "$u"; curl -s -o /dev/null --max-time 10 -w '%{http_code}\n' "$u"
done
```

出现 `000`（超时）或 `403`（Cloudflare 地区拦截）即需要代理。

服务器上**不要装 Clash Verge Rev 这类桌面 GUI 客户端**（Tauri 应用，没有 headless 模式），直接装它内部的 mihomo 内核即可。完整步骤、安全覆盖、占位节点坑、与 Sub2API 的对接方式见：

→ **[mihomo 出站代理手册](./mihomo-出站代理手册.md)**

要点速览：

| 事项 | 做法 |
|---|---|
| 监听 | `127.0.0.1:7890`（宿主机）+ `172.17.0.1:7891`（容器） |
| 订阅 | `proxy-providers` 或定期拉取后本地生成配置 |
| 容器对接 | Sub2API 后台 → 代理管理 → 主机 `172.17.0.1`、端口 `7891`、协议 `http` |
| 生效前提 | 代理建好后还要**在账号上选用它**（或 `POST /admin/accounts/bulk-update` 批量绑定），只建不绑不生效 |
| 换节点 | 网页面板 `http://<IP>/clash/ui/` → `AI` 策略组 → 点节点；容器监听已绑定该组，改一处即全局生效 |
| 判断是否走了代理 | 报错是 `dial tcp ... i/o timeout` = 直连；能返回 400/401/429/`overloaded` = 已到上游 |

---

*文档生成于 2026-12-10，对应 `weishaw/sub2api:0.2.28`。*
