#!/usr/bin/env bash
# =============================================================================
# Sub2API 一键部署（Docker Compose + Simple 模式 + nginx/HTTPS）
#
# 用法：
#   bash install.sh                     # 仅部署，只监听 127.0.0.1:8080
#   bash install.sh api.example.com     # 部署 + nginx 反代 + certbot 申请证书
#   bash install.sh api.example.com you@example.com   # 指定证书通知邮箱
#
# 特性：
#   - 内嵌 compose 文件，不依赖 GitHub 可达性（国内服务器也能跑）
#   - 自动生成 PostgreSQL / Redis / JWT / TOTP 密钥
#   - RUN_MODE=simple，SIMPLE_MODE_CONFIRM=true
#   - 只监听 127.0.0.1，公网访问走宿主机 nginx
#   - 幂等：重复执行不会覆盖已有 .env 和数据
# =============================================================================
set -euo pipefail

DOMAIN="${1:-}"
EMAIL="${2:-}"
APP_DIR="${APP_DIR:-/opt/sub2api}"
IMAGE_TAG="${IMAGE_TAG:-0.2.28}"
SERVICE_PORT="${SERVICE_PORT:-8080}"

log()  { printf '\033[1;32m==>\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[!]\033[0m %s\n' "$*"; }
die()  { printf '\033[1;31m[x]\033[0m %s\n' "$*" >&2; exit 1; }

# ---------------------------------------------------------------- 前置检查
[ "$(id -u)" -eq 0 ] || die "请用 root 执行（或 sudo bash $0）"

if ! command -v docker >/dev/null 2>&1; then
  log "未检测到 Docker，开始安装..."
  if command -v dnf >/dev/null 2>&1; then
    dnf install -y dnf-plugins-core >/dev/null 2>&1 || true
    dnf config-manager --add-repo https://download.docker.com/linux/centos/docker-ce.repo >/dev/null 2>&1 || true
    dnf install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin \
      || die "Docker 安装失败，请手动安装后重试"
  elif command -v apt-get >/dev/null 2>&1; then
    apt-get update -qq && apt-get install -y ca-certificates curl gnupg
    install -m 0755 -d /etc/apt/keyrings
    curl -fsSL https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc
    chmod a+r /etc/apt/keyrings/docker.asc
    echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] \
https://download.docker.com/linux/$(. /etc/os-release && echo "$ID") $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
      > /etc/apt/sources.list.d/docker.list
    apt-get update -qq
    apt-get install -y docker-ce docker-ce-cli containerd.io docker-compose-plugin \
      || die "Docker 安装失败，请手动安装后重试"
  else
    curl -fsSL https://get.docker.com | sh || die "Docker 安装失败，请手动安装后重试"
  fi
fi

systemctl enable --now docker >/dev/null 2>&1 || true
docker info >/dev/null 2>&1 || die "Docker 守护进程未运行，请先启动：systemctl start docker"
docker compose version >/dev/null 2>&1 || die "缺少 docker compose v2 插件"

# ---------------------------------------------------------------- 目录与密钥
mkdir -p "$APP_DIR"
cd "$APP_DIR"
umask 077

if [ -f .env ]; then
  warn ".env 已存在，保留原有配置（如需重置请先备份并删除）"
else
  log "生成 .env（随机密钥）"
  cat > .env <<EOF
# ---- 网络 ----
BIND_HOST=127.0.0.1
SERVER_PORT=${SERVICE_PORT}

# ---- 运行模式：simple 跳过计费，SIMPLE_MODE_CONFIRM 生产必须为 true ----
RUN_MODE=simple
SIMPLE_MODE_CONFIRM=true
TZ=Asia/Shanghai

# ---- 数据库 ----
POSTGRES_USER=sub2api
POSTGRES_PASSWORD=$(openssl rand -hex 24)
POSTGRES_DB=sub2api

# ---- Redis ----
REDIS_PASSWORD=$(openssl rand -hex 24)

# ---- 会话与 2FA（不固定会导致重启后登录态/2FA 失效）----
JWT_SECRET=$(openssl rand -hex 32)
TOTP_ENCRYPTION_KEY=$(openssl rand -hex 32)

# ---- 管理员：留空则由程序随机生成并打印到日志 ----
ADMIN_EMAIL=
ADMIN_PASSWORD=

# ---- 镜像 ----
IMAGE_TAG=${IMAGE_TAG}
EOF
  chmod 600 .env
fi

# ---------------------------------------------------------------- compose
if [ -f docker-compose.yml ]; then
  warn "docker-compose.yml 已存在，跳过写入"
else
  log "写入 docker-compose.yml"
  cat > docker-compose.yml <<'YAML'
services:
  sub2api:
    image: weishaw/sub2api:${IMAGE_TAG:-0.2.28}
    container_name: sub2api
    restart: unless-stopped
    security_opt:
      - no-new-privileges:true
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
      - SIMPLE_MODE_KEY_RATE_LIMIT_ENABLED=${SIMPLE_MODE_KEY_RATE_LIMIT_ENABLED:-false}
      - DATABASE_HOST=postgres
      - DATABASE_PORT=5432
      - DATABASE_USER=${POSTGRES_USER:-sub2api}
      - DATABASE_PASSWORD=${POSTGRES_PASSWORD:?POSTGRES_PASSWORD is required}
      - DATABASE_DBNAME=${POSTGRES_DB:-sub2api}
      - DATABASE_SSLMODE=disable
      - DATABASE_MAX_OPEN_CONNS=${DATABASE_MAX_OPEN_CONNS:-50}
      - DATABASE_MAX_IDLE_CONNS=${DATABASE_MAX_IDLE_CONNS:-10}
      - REDIS_HOST=redis
      - REDIS_PORT=6379
      - REDIS_PASSWORD=${REDIS_PASSWORD:-}
      - REDIS_DB=0
      - REDIS_POOL_SIZE=${REDIS_POOL_SIZE:-1024}
      - ADMIN_EMAIL=${ADMIN_EMAIL:-}
      - ADMIN_PASSWORD=${ADMIN_PASSWORD:-}
      - JWT_SECRET=${JWT_SECRET:?JWT_SECRET is required}
      - JWT_EXPIRE_HOUR=${JWT_EXPIRE_HOUR:-24}
      - TOTP_ENCRYPTION_KEY=${TOTP_ENCRYPTION_KEY:-}
      - TZ=${TZ:-Asia/Shanghai}
      - SECURITY_URL_ALLOWLIST_ENABLED=false
      - GATEWAY_MAX_BODY_SIZE=${GATEWAY_MAX_BODY_SIZE:-268435456}
      - UPDATE_PROXY_URL=${UPDATE_PROXY_URL:-}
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
    command: ["redis-server","--save","60","1","--appendonly","yes","--appendfsync","everysec","--requirepass","${REDIS_PASSWORD:-}"]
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
YAML
fi

mkdir -p data postgres_data redis_data

# ---------------------------------------------------------------- 拉镜像并启动
log "拉取镜像 weishaw/sub2api:${IMAGE_TAG}（首次较慢）"
docker compose pull || warn "拉取失败，可配置国内镜像加速后重试：/etc/docker/daemon.json"

log "启动容器"
docker compose up -d

log "等待健康检查（最多 150 秒）"
for i in $(seq 1 30); do
  if curl -fsS "http://127.0.0.1:${SERVICE_PORT}/health" >/dev/null 2>&1; then
    log "服务已就绪 (${i}0s 内)"; break
  fi
  [ "$i" -eq 30 ] && die "服务未在 150 秒内就绪，请查看：cd $APP_DIR && docker compose logs --tail=200 sub2api"
  sleep 5
done

# ---------------------------------------------------------------- 管理员账号
log "管理员账号信息"
if grep -qE '^ADMIN_EMAIL=.+' .env; then
  printf '  邮箱: %s\n  密码: 见 .env 中 ADMIN_PASSWORD\n' "$(sed -n 's/^ADMIN_EMAIL=//p' .env)"
else
  docker compose logs sub2api 2>/dev/null \
    | grep -iE 'admin|initial|random password' \
    | grep -viE 'ADMIN_EMAIL=|ADMIN_PASSWORD=' | tail -6 | sed 's/^/  /' \
    || warn "未从日志找到管理员凭据，请执行：cd $APP_DIR && docker compose logs sub2api | grep -i admin"
fi

# ---------------------------------------------------------------- nginx + HTTPS
if [ -z "$DOMAIN" ]; then
  warn "未提供域名，仅本机可访问。"
  printf '  临时访问（本机）：http://127.0.0.1:%s\n' "$SERVICE_PORT"
  printf '  如需公网访问，重跑：bash %s <你的域名> <邮箱>\n' "$0"
  exit 0
fi

command -v nginx >/dev/null 2>&1 || die "未安装 nginx，请先安装后再执行（或用 Caddy 反代到 127.0.0.1:${SERVICE_PORT}）"

log "配置 nginx 反代 $DOMAIN -> 127.0.0.1:${SERVICE_PORT}"
CONF_DIR="$([ -d /etc/nginx/conf.d ] && echo /etc/nginx/conf.d || echo /etc/nginx/sites-enabled)"
cat > "$CONF_DIR/sub2api.conf" <<EOF
# Sub2API — managed by install.sh
server {
    listen 80;
    listen [::]:80;
    server_name ${DOMAIN};

    # 关键：Nginx 默认丢弃下划线请求头，会导致粘性会话失效
    underscores_in_headers on;

    # 大请求体（长上下文 / 图片）
    client_max_body_size 256m;
    client_body_timeout 600s;

    location / {
        proxy_pass http://127.0.0.1:${SERVICE_PORT};
        proxy_http_version 1.1;

        proxy_set_header Host              \$host;
        proxy_set_header X-Real-IP         \$remote_addr;
        proxy_set_header X-Forwarded-For   \$proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_set_header X-Forwarded-Host  \$host;

        # WebSocket / SSE
        proxy_set_header Upgrade    \$http_upgrade;
        proxy_set_header Connection \$connection_upgrade;

        # 流式响应：关闭缓冲，延长超时
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_cache off;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
        chunked_transfer_encoding on;
    }
}
EOF

# Connection 头映射（重复写入会冲突，先判重）
if ! grep -q 'map \$http_upgrade \$connection_upgrade' /etc/nginx/nginx.conf /etc/nginx/conf.d/*.conf 2>/dev/null; then
  cat > /etc/nginx/conf.d/00-websocket-upgrade.conf <<'EOF'
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}
EOF
fi

nginx -t || die "nginx 配置校验失败"
systemctl reload nginx
log "nginx 已重载"

# 防火墙
if command -v firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld; then
  firewall-cmd --permanent --add-service=http --add-service=https >/dev/null && firewall-cmd --reload >/dev/null
  log "firewalld 已放行 80/443"
fi

# 证书
if [ -f "/etc/letsencrypt/live/${DOMAIN}/fullchain.pem" ]; then
  log "已存在证书，跳过申请"
else
  command -v certbot >/dev/null 2>&1 || {
    log "安装 certbot"
    if command -v dnf >/dev/null 2>&1; then
      dnf install -y epel-release >/dev/null 2>&1 || true
      dnf install -y certbot python3-certbot-nginx >/dev/null 2>&1 || true
    else
      apt-get install -y certbot python3-certbot-nginx >/dev/null 2>&1 || true
    fi
  }
  command -v certbot >/dev/null 2>&1 || die "certbot 未安装成功，请手动申请证书"

  log "申请 HTTPS 证书（需 DNS 已解析到本机且 80 端口可达）"
  certbot --nginx -d "$DOMAIN" \
    --non-interactive --agree-tos --redirect \
    --email "${EMAIL:-admin@${DOMAIN}}" \
    || die "证书申请失败：请确认 DNS 解析与 80 端口放行后重试 certbot --nginx -d $DOMAIN"
fi

# ---------------------------------------------------------------- 汇总
IP="$(curl -fsS --max-time 5 https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}')"
cat <<EOF

============================================================
 部署完成
============================================================
 访问地址   https://${DOMAIN}
 API 基地址  https://${DOMAIN}/v1
 部署目录   ${APP_DIR}
 运行模式   simple（跳过计费，隐藏 SaaS 功能）
 仅监听     127.0.0.1:${SERVICE_PORT}（公网经 nginx）

 管理员账号  : 见上方输出，或 .env / 日志
 常用命令    :
   cd ${APP_DIR}
   docker compose ps
   docker compose logs -f sub2api
   docker compose restart sub2api
   升级：IMAGE_TAG=<新版本> docker compose pull && docker compose up -d

 Claude Code 接入：
   export ANTHROPIC_BASE_URL="https://${DOMAIN}"
   export ANTHROPIC_AUTH_TOKEN="sk-你在面板里创建的Key"

 备份：tar czf sub2api-\$(date +%F).tar.gz -C ${APP_DIR} data postgres_data redis_data .env
============================================================
EOF
