# Sub2API 部署记录 — 117.72.221.43

> 环境：**测试环境**（京东云）。生产环境（阿里云东京 `8.216.38.4`）为非 Docker 的 systemd 部署，见 `doc/DEPLOYED-8.216.38.4.md`；两者形态不同，命令与路径不可混用。

部署时间：2026-12-10 21:32（Asia/Shanghai）
版本：`weishaw/sub2api:0.2.28`

## 访问入口

| 用途 | 地址 |
|---|---|
| 管理面板 | http://117.72.221.43 |
| API 基地址 | http://117.72.221.43/v1 |
| 健康检查 | http://117.72.221.43/health |

管理员：`ulyanov243@gmail.com`（2026-12-11 由用户要求将预设超管 id=1 的邮箱/密码替换为自设凭据，旧预设邮箱已失效；新密码由用户自设，**本文档不记录明文密码**，变更前数据库备份在服务器 `/opt/sub2api/backups/pre-admin-email-change-20261211-2218.sql`）

## 架构

```
公网 :80  →  nginx (default_server, IP 直连)
              └─ proxy_pass → 127.0.0.1:8080
                                └─ docker: sub2api (simple 模式)
                                     ├─ postgres:18-alpine  (内部网络)
                                     └─ redis:8-alpine      (内部网络)
```

- 应用**只监听 127.0.0.1:8080**，公网只能经 nginx 进入。
- 8080 在京东云安全组**未放行**（抓包确认入站包不到达），所以不构成额外暴露面。
- 域名 `token.llmplatform.cn` 的 vhost（`/etc/nginx/conf.d/sub2api.conf`）已就位但暂不可用，原因见"已知约束"。

## 服务器

- 京东云，Ubuntu 22.04.3 LTS，2 vCPU / 3.8 GB / 59 GB
- Docker 29.1.3（Ubuntu 官方包 `docker.io`）、Compose 2.40.3
- Docker 镜像加速：`/etc/docker/daemon.json` 配了 `docker.m.daocloud.io` / `docker.1ms.run` / `docker.1panel.live`；实际最快的是 `docker.1ms.run`（拉镜像卡住时可用 `docker pull docker.1ms.run/weishaw/sub2api:<tag>` 再 `docker tag`）
- `docker`、`nginx` 均 `enabled`，容器 `restart: unless-stopped`，重启机器自动恢复

## 文件位置

```
/opt/sub2api/
├── .env                  # 600，密钥与运行模式
├── docker-compose.yml
├── data/                 # 应用数据
├── postgres_data/
└── redis_data/

/etc/nginx/sites-available/sub2api-ip    # IP 直连入口（default_server）
/etc/nginx/conf.d/sub2api.conf           # 域名 vhost（待备案）
/etc/nginx/conf.d/00-upgrade-map.conf    # WebSocket $connection_upgrade
/root/nginx-default-site.bak             # 原 Ubuntu 默认站点备份
```

## 常用运维

```bash
cd /opt/sub2api

docker compose ps                        # 状态
docker compose logs -f sub2api           # 日志
docker compose restart sub2api           # 重启应用
docker compose down && docker compose up -d   # 整体重建

# 升级版本
sed -i 's/^IMAGE_TAG=.*/IMAGE_TAG=0.2.29/' .env
docker compose pull && docker compose up -d

# 备份（含数据库与 Redis）
tar czf /root/sub2api-$(date +%F).tar.gz -C /opt/sub2api data postgres_data redis_data .env

# nginx
nginx -t && systemctl reload nginx
```

## 已知约束与后续

1. **域名暂不可用**：京东云按 Host/SNI 做未备案拦截，连 `www.qq.com` 的 SNI 打进来都会被重置，说明它只放行"在京东云完成接入备案"的域名。阿里云的已有备案不等于京东云可用，需在京东云做**接入备案**。
2. **接入备案完成后**开启 HTTPS（配置已备好）：
   ```bash
   certbot --nginx -d token.llmplatform.cn --agree-tos --redirect -m 你的邮箱
   ```
   然后把客户端 BaseURL 从 `http://117.72.221.43` 换成 `https://token.llmplatform.cn`。
   ⚠️ 注意：启用域名后，IP 直连入口仍是 default_server，两者共存，不需要额外改动。
3. **明文 HTTP 风险**：面板密码、`sk-` Key、`Authorization` 头全部明文过公网。缓解措施：面板开 2FA、Key 设用量限额、必要时把 nginx 80 的来源 IP 在安全组收紧。
4. **simple 模式**跳过计费、隐藏 SaaS 功能（用户注册/支付/订阅）。若要多用户计费，改 `.env` 的 `RUN_MODE=standard` 后 `docker compose up -d`，数据不丢。
5. 容器内时区 `Asia/Shanghai`，与用量统计的"今天"边界一致。

## 出站代理（mihomo）

服务器直连 AI 上游不通，已加装 mihomo 内核作为出站代理。详见 [mihomo-出站代理手册](<mihomo-出站代理手册.md>)。

```
Sub2API 容器 → http://172.17.0.1:7891 → mihomo → 机场节点（HK/JP/US）→ 上游
```

| 端口 | 绑定 | 用途 |
|---|---|---|
| 7890 | 127.0.0.1 | HTTP+SOCKS 混合口（宿主机工具） |
| 7891 | 172.17.0.1 | 同上，供 Docker 容器使用 |
| 9090 | 127.0.0.1 | 控制 API + 网页面板（`/ui/`） |
| 1053 | 127.0.0.1 | 内置 DNS |

- 版本 `v1.19.34`，RSS 约 56 MB
- 订阅 35 个节点（已剔除 4 个机场占位假节点）、21 个策略组、8667 条规则
- `mihomo-refresh.timer` 每 6 小时自动更新订阅，失败保留旧配置
- Sub2API 中已登记代理 `mihomo-local`（id=1）
- **11 个账号已绑定该代理**（跳过国内直连的「硅基流动」）；未绑定时业务请求会直连并报 `dial tcp i/o timeout`
- 容器监听绑定 `AI` 策略组 → **面板里切 `AI` 组即切 Sub2API 出口**

### 换节点面板

```
http://117.72.221.43/clash/ui/
后端地址填：http://117.72.221.43/clash
密钥：cat /etc/mihomo/secret
```

面板是第三方 **zashboard**（不是 mihomo 自带，也不是 Sub2API 自带），内核只负责托管静态文件与提供 API。访问限制为 IP 白名单（`139.226.66.203` + 本机），**没有 basic auth**——因为它会和 mihomo 的 `Authorization: Bearer` 抢同一个头。

**验证命令**：

```bash
curl -s -x http://127.0.0.1:7890 https://api.ipify.org        # 出口 IP（应为香港等境外地址）
docker exec sub2api sh -c 'curl -s -o /dev/null -w "%{http_code}\n" -x http://172.17.0.1:7891 https://api.openai.com/v1/models'
```

> 代理建好后还需在 Sub2API 的**账号**上选用它，只建不绑不生效。

## 客户端接入

```bash
# Claude Code / Anthropic SDK
export ANTHROPIC_BASE_URL="http://117.72.221.43"
export ANTHROPIC_AUTH_TOKEN="sk-在面板创建的Key"

# OpenAI 兼容
export OPENAI_BASE_URL="http://117.72.221.43/v1"
export OPENAI_API_KEY="sk-同上"
```
