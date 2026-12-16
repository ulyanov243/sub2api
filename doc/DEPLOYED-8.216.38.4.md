# Sub2API 生产部署记录 — 8.216.38.4（阿里云东京）

> 记录时间：2026-12-14 17:30（Asia/Shanghai），基于当日实机只读核查。
> 适用范围：**生产环境**。测试环境（京东云 `117.72.221.43`，Docker 部署）见 `doc/DEPLOYED-117.72.221.43.md`。
> 定位：本文是生产机 Sub2API 部署形态、路径、运维与回滚的**权威速查**；任何生产变更后必须同步更新本文与 `doc/变更记录.md`。
> 安全约定：本文不记录任何明文密码、密钥、JWT、Redis 口令或订阅链接；配置中仅描述结构与安全键名。

---

## 1. 速览

| 项 | 值 |
|---|---|
| 环境 | **生产**（阿里云东京，`ap-northeast-1c`） |
| 公网 IP | `8.216.38.4` |
| 域名 | `api.llmplatform.cn`（HTTPS，A 记录 → `8.216.38.4`） |
| 部署形态 | **非 Docker**：systemd `sub2api.service` 托管单个 Go 二进制 |
| 程序 | `/opt/sub2api/sub2api`（约 129 MB，静态链接） |
| 配置 | `/opt/sub2api/config.yaml`（600，唯一配置，**无 `.env`**） |
| 监听 | `0.0.0.0:8080`（仅经 nginx 对外） |
| 数据库 | 本机 PostgreSQL 18.3，库 `sub2api`（约 3.0 GB） |
| 缓存 | 本机 Redis 8.6.3，db0 |
| 版本 | **上游 `v0.2.29`（推断）** — 证据见 4.2 |
| 出站代理 | **无**（mihomo 未部署；`proxies=0`，账号全部直连上游） |
| 健康检查 | `GET https://api.llmplatform.cn/health` → `{"status":"ok"}` |

---

## 2. 主机与网络

| 项 | 值 |
|---|---|
| 云厂商 / 实例 | 阿里云 ECS `i-6we8084coatkbu1hepok`，规格 `ecs.e-c1m2.large` |
| 地域 / 可用区 | `ap-northeast-1` / `ap-northeast-1c`（**东京**） |
| 主机名 | `iZ6we8084coatkbu1hepokZ` |
| 系统 | Ubuntu 22.04.5 LTS，内核 `5.15.0-177-generic`，x86_64，KVM |
| 规格 | 2 vCPU（Intel Xeon Platinum）/ 3.4 GiB 内存 / 2 GiB Swap / 40 GB 系统盘（已用约 13 GB，34%） |
| 时区 / 对时 | `Asia/Shanghai`（CST），chrony |
| 公网出口 | 直接使用 `8.216.38.4`（无 NAT） |
| 出网可达性 | 主机直连 `api.openai.com` 401、`generativelanguage.googleapis.com` 403、`api.anthropic.com` 401（有响应即通） |

---

## 3. 架构

```text
公网 :80 / :443
   └─ nginx (1.18.0, /etc/nginx/sites-available/llmplatform-all.conf)
        ├─ api.llmplatform.cn :80  → 301 到 HTTPS
        ├─ api.llmplatform.cn :443 → proxy_pass http://127.0.0.1:8080
        └─ 裸 IP / 未知 Host      → return 444
                 │
                 ▼
   systemd: sub2api.service (User=sub2api, Restart=always)
        └─ /opt/sub2api/sub2api  (Go 静态二进制, 0.0.0.0:8080)
             ├─ PostgreSQL 18.3  127.0.0.1:5432  (库 sub2api)
             ├─ Redis 8.6.3      127.0.0.1:6379  (db0)
             └─ 出口：直连各 AI 上游（无 mihomo / 无代理绑定）
```

说明：生产机**没有 Docker**、没有 mihomo；与测试环境（Docker + mihomo + 容器网桥 `172.17.0.1`）形态不同，任何从测试环境照搬的命令/路径/端口都不可直接用。

---

## 4. Sub2API 部署

### 4.1 systemd 单元

`/etc/systemd/system/sub2api.service`（enabled，`active (running)`，2026-12-12 18:19:49 启动）：

```ini
[Unit]
Description=Sub2API Service
After=network.target postgresql@18-main.service redis-server.service
Wants=postgresql@18-main.service redis-server.service

[Service]
Type=simple
User=sub2api
Restart=always
RestartSec=10
WorkingDirectory=/opt/sub2api
ExecStart=/opt/sub2api/sub2api

[Install]
WantedBy=multi-user.target
```

- 运行用户 `sub2api`（uid/gid 998，`/bin/sh`）；`/opt/sub2api` 属主 `sub2api:sub2api`。
- 无 `EnvironmentFile`、无环境变量注入，运行参数全部来自 `config.yaml`。
- 日志只写 journald（`SyslogIdentifier=sub2api`），**不落日志文件**。
- 同目录另有 `sub2api.service`（上游 install.sh 下发的模板）与 `sub2api-datamanagementd.service`，**均未启用**。

### 4.2 程序与版本

| 项 | 值 |
|---|---|
| 路径 | `/opt/sub2api/sub2api` |
| 大小 / 类型 | 约 129 MB，ELF x86-64 静态链接、已 strip |
| 构建信息 | `go1.27.5`，`github.com/Wei-Shaw/sub2api/cmd/server`，构建路径 `/home/runner/work/sub2api/...`（GitHub Actions 产物） |
| 版本 | **上游 `v0.2.29`（推断）**：`schema_migrations` 最新为 `252_channel_pricing_ultrafast_multiplier.sql`，与本仓库 v0.2.29 的迁移集合一致；`go.mod` 同为 `go 1.27.5`；二进制内可见 `0.2.29` 片段。二进制未嵌可直接读取的语义版本，`--version` 未验证 |
| 历史二进制 | `sub2api.backup`（2026-12-08）、`sub2api.backup.backup`（2026-11-24）、`sub2api.backup.backup.backup`（2026-11-20） |
| 初装记录 | `/opt/sub2api/.installed`：`installed_at=2026-05-11T08:15:16Z`（400 权限） |

### 4.3 配置

唯一运行配置：`/opt/sub2api/config.yaml`（`600 sub2api:sub2api`，约 560 字节）。结构如下（值只保留非敏感项）：

```yaml
server:   host 0.0.0.0, port 8080, mode release
database: host localhost, port 5432, user postgres, dbname sub2api, sslmode disable
redis:    host localhost, port 6379, db 0, enable_tls false
jwt:      expire_hour 24
default:  user_concurrency 5, user_balance 0, rate_multiplier 1
rate_limit: requests_per_minute 60, burst_size 10
timezone: Asia/Shanghai
```

- **没有 `RUN_MODE` 这类环境变量**；运行模式体现在 `settings` 表：
  - `registration_enabled=false`、`payment_enabled=false`、`subscription_enabled=false`
  - `totp_enabled=false`、`step_up_enabled=false`
  - `ops_monitoring_enabled=true`、`plugin_management_enabled=true`
  - `site_name="LLM Platform"`
- `config.example.yaml`（47 KB）为上游模板，未使用。

### 4.4 数据目录

```text
/opt/sub2api/
├── sub2api                      # 运行中的二进制（+ 三代 .backup）
├── sub2api.service              # 上游模板（未启用）
├── config.yaml                  # 600，唯一配置
├── config.example.yaml          # 上游示例
├── data/                        # 约 504 KB
│   ├── model_pricing.json       # + .sha256
│   ├── pages/
│   └── plugins/runtime/         # 插件运行目录，当前为空
├── install.sh / Makefile / Dockerfile / docker-compose*.yml / Caddyfile / DOCKER.md
│                                # 上游 deploy 产物，本机未使用（无 Docker）
└── .installed
```

业务数据全部在 PostgreSQL，**不在 `data/` 目录下**；`data/` 只放价格表、页面与插件运行时。

### 4.5 日志

```bash
journalctl -u sub2api -n 100 --no-pager         # 最近 100 行
journalctl -u sub2api --since "1 hour ago"      # 按时间
journalctl -u sub2api -f                        # 跟踪
```

- journald 全机占用约 460 MB；日志轮转由 systemd-journald 管理，应用本身不写文件。
- 访问日志（`/var/log/nginx/access.log`）只记 nginx 层请求。

### 4.6 升级与回滚

**升级（替换二进制 + 重启）**：

```bash
cd /opt/sub2api
# 1) 备份当前二进制与配置
cp -a sub2api sub2api.backup.$(date +%Y%m%d-%H%M%S)
cp -a config.yaml config.yaml.bak.$(date +%Y%m%d-%H%M%S)
# 2) 停服 → 替换 → 起服
systemctl stop sub2api
install -o sub2api -g sub2api -m 755 /path/to/new/sub2api /opt/sub2api/sub2api
systemctl start sub2api
# 3) 验证
systemctl is-active sub2api
curl -s http://127.0.0.1:8080/health          # {"status":"ok"}
curl -s https://api.llmplatform.cn/health     # {"status":"ok"}
```

**回滚（二进制）**：

```bash
cd /opt/sub2api
systemctl stop sub2api
cp -a sub2api.backup.<时间戳> sub2api
systemctl start sub2api
curl -s http://127.0.0.1:8080/health
```

**回滚（数据库）**：依赖升级前是否做了转储；当前生产**尚无自动数据库备份**（见第 8 节）。若已有转储：

```bash
# 备份文件形如 /root/sub2api-YYYY-MM-DD.dump.gz（pg_dump -Fc）
systemctl stop sub2api
gunzip -c /root/sub2api-YYYY-MM-DD.dump.gz | runuser -u postgres -- pg_restore -d sub2api --clean --if-exists
systemctl start sub2api
```

> 注意：升级前必须确认版本迁移是否需要回退（上游迁移一般不自动回滚）。plus 迁移使用独立表与 Advisory Lock，回滚时同样按 plus 自己的迁移记录处理。

### 4.7 常用运维命令

```bash
systemctl status sub2api --no-pager -l
systemctl restart sub2api
systemctl is-active sub2api
journalctl -u sub2api -n 50 --no-pager

curl -s http://127.0.0.1:8080/health
curl -s https://api.llmplatform.cn/health

# 进程与端口
ss -lntp | grep -E ':(80|443|8080|5432|6379) '
ps -o pid,user,rss,etime,cmd -p "$(systemctl show -p MainPID --value sub2api)"

# 数据库
runuser -u postgres -- psql -d sub2api -c 'select count(*) from accounts;'
runuser -u postgres -- psql -d sub2api -c 'select pg_size_pretty(pg_database_size(current_database()));'

# nginx
nginx -t && systemctl reload nginx
```

---

## 5. 依赖组件

### 5.1 PostgreSQL

| 项 | 值 |
|---|---|
| 版本 | **18.3**（Ubuntu `pgdg22.04` 源） |
| 监听 | `127.0.0.1:5432`、`127.0.1.1:5432`（仅本机） |
| 单元 | `postgresql@18-main`（enabled） |
| 数据库 | `sub2api`，约 **3.0 GB**（2026-12-14 17:25 实测 3084 MB） |
| 关键参数 | `shared_buffers=16MB`、`max_connections=100`、`work_mem=4MB`、`listen_addresses=localhost`、`ssl=on` |
| 认证 | 本机 `postgres` 系统用户 peer 认证；应用通过 `config.yaml` 中的口令连接（未记录明文） |

常用表（2026-12-14 17:25）：

| 表 | 行数 / 大小 |
|---|---|
| `usage_logs` | 1,220,203 行 / 约 2 GB |
| `accounts` | 37 / 67 MB |
| `api_keys` | 69 |
| `users` | 3 |
| `groups` | 20 |
| `proxies` | **0** |
| `schema_migrations` | 最新 `252_channel_pricing_ultrafast_multiplier.sql` |

### 5.2 Redis

| 项 | 值 |
|---|---|
| 版本 | **8.6.3** |
| 监听 | `127.0.0.1:6379`、`[::1]:6379`（仅本机） |
| db0 | 约 4,853 keys（约 3,312 个带 TTL） |
| 策略 | `maxmemory=0`、`maxmemory-policy=noeviction` |

### 5.3 nginx

| 项 | 值 |
|---|---|
| 版本 | 1.18.0（Ubuntu 包） |
| 站点 | `/etc/nginx/sites-available/llmplatform-all.conf`（`sites-enabled` 软链），`conf.d/` 为空 |
| 监听 | `:80`、`:443`（含 `default_server`） |
| 路由 | `api.llmplatform.cn` → `127.0.0.1:8080`；裸 IP / 未知 Host → `return 444` |
| TLS | `ssl_protocols TLSv1.2 TLSv1.3`；`server_tokens off`；HTTP/2 已启用 |
| 入口参数 | `client_max_body_size 50m`、`gzip off`、`keepalive_timeout 75s`、`send_timeout 3600s`、`proxy_buffering off`、`proxy_request_buffering off`、`proxy_read_timeout/send_timeout 3600s`、`X-Accel-Buffering: no`、`Cache-Control: no-cache, no-transform` |
| 其他 | SSE/流式友好；未启 HSTS（有意保留）；无 basic auth |

### 5.4 证书与续期

| 项 | 值 |
|---|---|
| 证书 | 仅 `api.llmplatform.cn`（Let's Encrypt，`/etc/letsencrypt/live/api.llmplatform.cn/`） |
| 到期 | **2027-02-05 23:55 UTC** |
| 续期 | `certbot.timer`（每日两次，enabled）；`/etc/letsencrypt/renewal/` 仅剩 api |
| 兜底 | 默认 443 server 复用 api 证书完成握手后返回 444 |

> 2026-12-14 已删除 `llmplatform.cn` / `www.llmplatform.cn` / `hmate.llmplatform.cn` 的 vhost 与证书（业务停运）。其中 `www` 与 `hmate` 的真实 DNS 指向另一台机 `106.14.254.125`，本机删除不影响它们；`llmplatform.cn` 仍指向本机，现已由默认 server 444 拒绝。

### 5.5 已移除组件

| 组件 | 处置 |
|---|---|
| MySQL 8.4.9（`llm-app` 库） | **2026-12-14 彻底卸载**：`apt purge` 全部 `mysql-community-*` / `mysql-client` / `mysql-common` / `mysql-apt-config`，删除 `/var/lib/mysql`、`/etc/mysql`、`/var/log/mysql`、`mysql` 用户/组。数据不可恢复。仅保留 `libmysqlclient21`（Ubuntu 客户端库，`mailutils` 等依赖） |
| 停运站点 vhost / 证书 | 2026-12-14 删除，nginx 仅保留 api 与 444 兜底 |
| `/opt/Code_llm_fast`、`/opt/HMate_manager` | 代码与 `.env` 仍在机（未运行、无 systemd 单元）；二者原依赖已删除的 MySQL `llm-app`，**无法直接再启动** |

---

## 6. 端口与暴露面

| 端口 | 监听 | 用途 | 对外 |
|---|---|---|---|
| 22 | `0.0.0.0` / `[::]` | SSH | 是（**当前允许 root 密码登录，待加固**） |
| 80 | `0.0.0.0` / `[::]` | nginx（仅 api 跳转 + 444） | 是 |
| 443 | `0.0.0.0` / `[::]` | nginx（api 反代） | 是 |
| 8080 | `*:8080` | Sub2API 本体 | **程序绑定 0.0.0.0**，实际由安全组阻断；建议改 `127.0.0.1` |
| 5432 | `127.0.0.1` / `127.0.1.1` | PostgreSQL | 否 |
| 6379 | `127.0.0.1` / `[::1]` | Redis | 否 |
| 3306 | — | 已随 MySQL 卸载移除 | 否 |
| 7890/7891/9090/1053 | — | mihomo 未部署 | 否 |

主机侧无防火墙（`ufw` inactive、iptables 全 ACCEPT），公网暴露面完全依赖阿里云安全组；安全组规则明细未取。

---

## 7. 业务数据概要（2026-12-14 17:25）

| 项 | 值 |
|---|---|
| 用户 | 3 |
| 账号 | 37：openai 27、anthropic 3、opencode_go 2、gemini 2、kimi 1、antigravity 1、zhipu 1 |
| API Key | 69 |
| 分组 | 20 |
| 代理记录 | **0**；`accounts.proxy_id` 全部为空（直连上游） |
| 用量日志 | 1,220,203 行，覆盖 2026-09-15 起 |
| 数据库大小 | 约 3.0 GB |
| 实时流量 | journal 可见 `POST /v1/responses`、`POST /v1/chat/completions`、`GET /models` 持续 200 |

---

## 8. 备份与恢复

### 8.1 现状（重要缺口）

- `settings.backup_schedule` 为 `{"enabled":true,"cron_expr":"0 2 * * *","retain_days":7,"retain_count":3}`，但每日 02:00 执行时报 **`BACKUP_S3_NOT_CONFIGURED`**：未配置对象存储，备份从未成功。
- 本机未发现任何 Sub2API 数据库转储（`/root`、`/opt`、`/var/backups` 均无）。
- 无自定义 cron / systemd timer 做 `pg_dump`。
- 是否存在阿里云 ECS 快照未确认。

### 8.2 建议的最小备份方案（尚未实施）

```bash
# 逻辑备份（压缩自定义格式）
runuser -u postgres -- pg_dump -Fc sub2api | gzip > /root/sub2api-$(date +%F).dump.gz

# 配置与应用数据
tar czf /root/sub2api-config-$(date +%F).tar.gz -C /opt/sub2api config.yaml data

# 恢复
gunzip -c /root/sub2api-YYYY-MM-DD.dump.gz | runuser -u postgres -- pg_restore -d sub2api --clean --if-exists
```

- 备份文件含账号/Key/用量数据，需 `600` 权限并异地保存，不要进仓库。
- **任何 plus 推广或版本升级前，必须先补一次可回滚的数据库转储。**

---

## 9. 已知风险与待办

| # | 等级 | 问题 | 建议 |
|---|---|---|---|
| 1 | P0 | **无可用数据库备份**（S3 未配置、无本地转储、快照未确认） | 先做一次性 `pg_dump`，再配 S3/OSS 定时备份 |
| 2 | P0 | **SSH 允许 root 密码登录**，`authorized_keys` 为空，无 fail2ban | 改密钥登录、禁 root 直登、装 fail2ban；临时口令轮换 |
| 3 | P1 | TOTP 密钥为启动时自动生成（启动 WARN），换机/重装后 2FA 失效；当前 `totp_enabled=false` | 固定 `TOTP_ENCRYPTION_KEY` 并随备份保存 |
| 4 | P1 | `security.url_allowlist.enabled=false`（SSRF 白名单关闭） | 按需求评估开启 |
| 5 | P2 | 8080 绑定 `0.0.0.0`（安全组阻断，纵深不足） | 改 `127.0.0.1:8080` |
| 6 | P2 | 未开 HSTS；nginx 1.18 为发行版旧版本；54 个可升级包 | 低峰评估升级（先快照/备份） |
| 7 | P2 | `Code_llm_fast`、`HMate_manager` 离线残留，且依赖已删除的 MySQL | 明确去留：迁出或删除 |
| 8 | 待确认 | 阿里云安全组规则明细、是否存在 ECS 快照 | 控制台核对 |

已处置：MySQL 公网暴露（已卸载）；两个停运域名证书/续期（已删除/停用）。

---

## 10. 变更历史（生产机）

| 日期 | 变更 | 记录 |
|---|---|---|
| 2026-05-11 | 初次安装（`installed_at`），二进制多次升级（11-20 / 11-24 / 12-08 / 12-12） | `.installed`、`.backup` 系列 |
| 2026-12-12 18:19 | 当前二进制上线，systemd 服务启动 | 本文 |
| 2026-12-14 | 只读盘点（主机/进程/端口/DB/nginx/证书/业务数据） | `doc/盘点-阿里云日本生产机-20261214.md` |
| 2026-12-14 | 停运域名 certbot 续期停用；MySQL 彻底卸载并清除 | 同上 §11.1–11.2 |
| 2026-12-14 | 停运域名 vhost 与证书删除；nginx 收紧 TLS、关版本号、启用 HTTP/2 | 同上 §11.3 |

---

## 11. 与测试环境的差异

| 项 | 生产（本机） | 测试（京东云 `117.72.221.43`） |
|---|---|---|
| 形态 | systemd + 单二进制 | Docker Compose（`weishaw/sub2api:0.2.28`） |
| 版本 | 推断 `v0.2.29` | `0.2.28` |
| 配置 | `/opt/sub2api/config.yaml`（无 `.env`） | `/opt/sub2api/.env`（含 JWT/TOTP 等） |
| 程序路径 | `/opt/sub2api/sub2api` | 容器镜像 |
| 数据库 | 宿主 PostgreSQL 18.3 | `postgres:18-alpine` 容器 |
| 缓存 | 宿主 Redis 8.6.3 | `redis:8-alpine` 容器 |
| 监听 | `0.0.0.0:8080` | `127.0.0.1:8080` |
| 出站 | 直连（无代理） | mihomo `172.17.0.1:7891` |
| 入口 | `https://api.llmplatform.cn` | `http://117.72.221.43` |
| 域名/证书 | api 证书有效至 2027-02-05 | IP 直连，无域名 |

---

## 12. 文档关系与维护

- 本文：生产部署权威记录，改生产前先读、改完必须更新。
- `doc/盘点-阿里云日本生产机-20261214.md`：2026-12-14 的盘点过程、风险清单与当日处置细节（历史记录，不随日常变更维护）。
- `doc/DEPLOYED-117.72.221.43.md`：测试环境部署记录（Docker）。
- `doc/Sub2API-部署手册.md`：Docker Compose 通用部署手册，**仅适用于测试环境**，不适用于生产机。
- `doc/变更记录.md`：所有动作与决策的时间线；生产变更同步追加。
- 已删除：`doc/迁移清单.md`（2026-12-14，Docker 迁移方案与生产非 Docker 形态不符，已被本文取代）。
