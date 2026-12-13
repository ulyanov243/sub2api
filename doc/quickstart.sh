#!/usr/bin/env bash
# Sub2API 精简部署（可直接粘贴到服务器终端执行）
# 改下面两行即可；DOMAIN 留空则只部署、不配 nginx。
set -euo pipefail
DOMAIN="api.example.com"
EMAIL="you@example.com"

APP=/opt/sub2api; PORT=8080; TAG=0.2.28
mkdir -p "$APP" && cd "$APP" && umask 077

[ -f .env ] || cat > .env <<EOF
BIND_HOST=127.0.0.1
SERVER_PORT=$PORT
RUN_MODE=simple
SIMPLE_MODE_CONFIRM=true
TZ=Asia/Shanghai
POSTGRES_USER=sub2api
POSTGRES_PASSWORD=$(openssl rand -hex 24)
POSTGRES_DB=sub2api
REDIS_PASSWORD=$(openssl rand -hex 24)
JWT_SECRET=$(openssl rand -hex 32)
TOTP_ENCRYPTION_KEY=$(openssl rand -hex 32)
IMAGE_TAG=$TAG
EOF

cat > docker-compose.yml <<'YAML'
services:
  sub2api:
    image: weishaw/sub2api:${IMAGE_TAG:-0.2.28}
    container_name: sub2api
    restart: unless-stopped
    security_opt: ["no-new-privileges:true"]
    ulimits:
      nofile: { soft: 100000, hard: 100000 }
    ports: ["${BIND_HOST:-127.0.0.1}:${SERVER_PORT:-8080}:8080"]
    volumes: ["./data:/app/data:Z"]
    environment:
      - AUTO_SETUP=true
      - SERVER_HOST=0.0.0.0
      - SERVER_PORT=8080
      - SERVER_MODE=release
      - RUN_MODE=${RUN_MODE:-simple}
      - SIMPLE_MODE_CONFIRM=${SIMPLE_MODE_CONFIRM:-true}
      - DATABASE_HOST=postgres
      - DATABASE_PORT=5432
      - DATABASE_USER=${POSTGRES_USER}
      - DATABASE_PASSWORD=${POSTGRES_PASSWORD:?required}
      - DATABASE_DBNAME=${POSTGRES_DB}
      - DATABASE_SSLMODE=disable
      - REDIS_HOST=redis
      - REDIS_PORT=6379
      - REDIS_PASSWORD=${REDIS_PASSWORD:-}
      - ADMIN_EMAIL=${ADMIN_EMAIL:-}
      - ADMIN_PASSWORD=${ADMIN_PASSWORD:-}
      - JWT_SECRET=${JWT_SECRET:?required}
      - TOTP_ENCRYPTION_KEY=${TOTP_ENCRYPTION_KEY:-}
      - TZ=${TZ:-Asia/Shanghai}
      - SECURITY_URL_ALLOWLIST_ENABLED=false
      - GATEWAY_MAX_BODY_SIZE=268435456
    depends_on:
      postgres: { condition: service_healthy }
      redis: { condition: service_healthy }
    networks: [net]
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
    volumes: ["./postgres_data:/var/lib/postgresql/data:Z"]
    environment:
      - POSTGRES_USER=${POSTGRES_USER}
      - POSTGRES_PASSWORD=${POSTGRES_PASSWORD:?required}
      - POSTGRES_DB=${POSTGRES_DB}
      - PGDATA=/var/lib/postgresql/data
      - TZ=${TZ:-Asia/Shanghai}
    networks: [net]
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U ${POSTGRES_USER} -d ${POSTGRES_DB}"]
      interval: 10s
      timeout: 5s
      retries: 5
  redis:
    image: redis:8-alpine
    container_name: sub2api-redis
    restart: unless-stopped
    ulimits:
      nofile: { soft: 100000, hard: 100000 }
    volumes: ["./redis_data:/data:Z"]
    command: ["redis-server", "--appendonly", "yes", "--requirepass", "${REDIS_PASSWORD:-}"]
    environment:
      - TZ=${TZ:-Asia/Shanghai}
      - REDISCLI_AUTH=${REDIS_PASSWORD:-}
    networks: [net]
    healthcheck:
      test: ["CMD", "redis-cli", "ping"]
      interval: 10s
      timeout: 5s
      retries: 5
networks:
  net:
    driver: bridge
YAML

mkdir -p data postgres_data redis_data
docker compose up -d
sleep 20
docker compose ps
curl -fsS "http://127.0.0.1:$PORT/health" && echo " <- health OK"
docker compose logs sub2api | grep -iE 'admin|password' | tail -5 || true

if [ -n "$DOMAIN" ]; then
  grep -q 'connection_upgrade' /etc/nginx/nginx.conf /etc/nginx/conf.d/*.conf 2>/dev/null || \
    printf 'map $http_upgrade $connection_upgrade { default upgrade; "" close; }\n' > /etc/nginx/conf.d/00-upgrade-map.conf
  cat > /etc/nginx/conf.d/sub2api.conf <<EOF
server {
    listen 80;
    server_name $DOMAIN;
    underscores_in_headers on;
    client_max_body_size 256m;
    location / {
        proxy_pass http://127.0.0.1:$PORT;
        proxy_http_version 1.1;
        proxy_set_header Host \$host;
        proxy_set_header X-Real-IP \$remote_addr;
        proxy_set_header X-Forwarded-For \$proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto \$scheme;
        proxy_set_header Upgrade \$http_upgrade;
        proxy_set_header Connection \$connection_upgrade;
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_read_timeout 3600s;
        proxy_send_timeout 3600s;
    }
}
EOF
  nginx -t && systemctl reload nginx
  certbot --nginx -d "$DOMAIN" --non-interactive --agree-tos --redirect --email "$EMAIL" || \
    echo "证书申请失败，请检查 DNS/80 端口后手动执行 certbot --nginx -d $DOMAIN"
fi
echo "完成。面板：https://$DOMAIN   （或本机 http://127.0.0.1:$PORT）"
