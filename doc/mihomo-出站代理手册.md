# mihomo 出站代理手册（服务器无 GUI 版）

> 环境：京东云 Ubuntu 22.04 / x86_64，验证于 2026-12-10
> 版本：`mihomo v1.19.34`（Mihomo Meta，原 Clash.Meta 内核）
> 用途：为 Sub2API 提供出站代理，使其能访问 OpenAI / Anthropic / Gemini

---

## 1. 为什么不用 clash-verge-rev

`clash-verge-rev` 是 **Tauri 桌面 GUI**（README 首行：`A Clash Meta GUI based on Tauri`），发布物只有 Windows/macOS/Linux 桌面安装包，依赖 `webkit2gtk` 渲染界面，**没有 headless / CLI / systemd 模式**。服务器无 X11/Wayland，装上也起不来。

关键点：它**内置的就是 mihomo 内核**。服务器上直接装内核即可，GUI 那一层对服务器没有价值。

> GUI 只是 mihomo REST API 的客户端。Clash Verge Rev 里"点选节点""粘贴订阅""测延迟"这些动作，本质都是对 `127.0.0.1:9090` 发 HTTP 请求。服务器上换成 `curl` 或浏览器面板，能力等价。

## 2. 最终架构

| 监听地址 | 用途 | 谁在用 |
|---|---|---|
| `127.0.0.1:7890` | mixed（HTTP + SOCKS5） | 宿主机上的命令行工具 |
| `172.17.0.1:7891` | mixed，绑 Docker 网桥网关 | Sub2API 容器 |
| `127.0.0.1:9090` | RESTful 控制接口（带 secret） | curl / 网页面板 |
| `127.0.0.1:1053` | 内置 DNS（订阅自带） | 内核内部 |

```
Sub2API 容器 (172.18.x.x)
   └─ 出站 http://172.17.0.1:7891
        └─ mihomo (host 网络)  ──订阅节点──▶ 香港/日本/美国…
```

**设计要点**：代理口不绑 `0.0.0.0`，公网与同网段其他主机都碰不到；容器通过 Docker 网桥网关 `172.17.0.1` 访问宿主机的 7891 端口。

## 2.1 策略组与"到底哪个节点在服务"

这是最容易搞混的地方，先讲清楚两条链路：

| 入口 | 路由方式 | 受谁控制 |
|---|---|---|
| `127.0.0.1:7890` | 按 `rules` 匹配 | 规则决定的策略组（AI 域名 → `AI` 组；其余 → `🐟 漏网之鱼`） |
| `172.17.0.1:7891`（容器） | 固定绑定一个策略组 | `listeners[].proxy` 指定的组 |

订阅里通常有二十来个策略组（`🔰 节点选择`、`♻️ 自动选择`、`AI`、`📲 Telegram`…），**AI 相关域名有 106 条规则指向 `AI` 组**——所以"换 AI 的节点"要切 `AI` 组，切 `🔰 节点选择` 对 AI 流量无效。

本次把容器监听绑定到 `AI` 组：

```yaml
listeners:
  - name: docker-mixed
    type: mixed
    port: 7891
    listen: 172.17.0.1
    proxy: "AI"        # 跟着 AI 组走，面板里切 AI 组即可控制容器出口
    udp: true
```

这样"面板里点 `AI` 组的节点"= "Sub2API 的出口节点"，只需要维护一个开关。

> 早期版本这里写的是 `proxy: "🔰 节点选择"`，导致面板切节点对容器无效，排查了很久。**一个系统里只留一个"总开关"**。

## 3. 安装

### 3.1 二进制

服务器直连 GitHub 只有 ~13 KB/s（22 MB 的包要 30 分钟且会断）。推荐**本机下载后管道上传**：

```bash
# 本机（网络好）
curl -fsSL -o mihomo.gz \
  https://github.com/MetaCubeX/mihomo/releases/download/v1.19.34/mihomo-linux-amd64-compatible-v1.19.34.gz
gunzip -f mihomo.gz && chmod +x mihomo

# 传到服务器（走 SSH 管道，不依赖服务器访问 GitHub）
cat mihomo | ssh root@<IP> 'cat > /tmp/mihomo_new && install -m 0755 /tmp/mihomo_new /usr/local/bin/mihomo'

# 验证
mihomo -v
# Mihomo Meta v1.19.34 linux amd64 with go1.26.11 ...
```

> 选 `-compatible` 版本，兼容老 CPU（不要求 x86-64-v2 指令集）。发布包里文件名带 `v` 前缀（`...-v1.19.34.gz`），别漏。

### 3.2 GeoIP / GeoSite 数据（必做）

首次启动如果缺少 `Country.mmdb`，内核会去 GitHub 下载，**在国内服务器上会卡死在这一步**，表现为进程活着但端口一个都没开：

```
level=info msg="Can't find MMDB, start download"
```

解决：本机下载后上传到 `/etc/mihomo/`（注意 `Country.mmdb` 首字母大写）：

```bash
# 本机
BASE=https://github.com/MetaCubeX/meta-rules-dat/releases/download/latest
curl -fsSL -o Country.mmdb $BASE/country.mmdb
curl -fsSL -o geosite.dat  $BASE/geosite.dat
curl -fsSL -o geoip.dat    $BASE/geoip.dat
tar czf geo.tar.gz Country.mmdb geosite.dat geoip.dat
cat geo.tar.gz | ssh root@<IP> 'tar xzf - -C /etc/mihomo'
```

| 文件 | 用途 | 缺失后果 |
|---|---|---|
| `Country.mmdb` | `GEOIP` 规则 | 启动卡在下载 |
| `geosite.dat` | `GEOSITE` 规则 | 相关规则失效 |
| `geoip.dat` | `geodata-mode` 模式 | 仅在开启该模式时需要 |

### 3.3 systemd

```ini
# /etc/systemd/system/mihomo.service
[Unit]
Description=mihomo (Clash Meta) proxy core
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=/usr/local/bin/mihomo -d /etc/mihomo
ExecReload=/bin/kill -HUP $MAINPID
Restart=on-failure
RestartSec=3
LimitNOFILE=100000

[Install]
WantedBy=multi-user.target
```

```bash
systemctl daemon-reload && systemctl enable --now mihomo
systemctl status mihomo --no-pager
```

## 4. 订阅接入

### 4.1 先识别订阅格式

同一个订阅链接，**User-Agent 不同会返回不同格式**，这一步经常被忽略：

```bash
for ua in "clash-verge/v2.0.0" "clash.meta" "Mozilla/5.0"; do
  printf 'UA=%-22s ' "$ua"
  curl -sS --max-time 20 -A "$ua" -o /tmp/sub.txt -w 'http:%{http_code} bytes:%{size_download}\n' "<订阅链接>"
  head -c 40 /tmp/sub.txt | tr '\n' ' '; echo
done
```

实测结果：

| UA | 结果 |
|---|---|
| `clash-verge/v2.0.0` | 200，返回完整 Clash YAML（482 KB） |
| `clash.meta` | 200，同上 |
| `Mozilla/5.0` | **404**（浏览器 UA 拿不到 Clash 配置） |

如果返回的是 base64 串或 `ss://` 列表，需要先用 subconverter 转成 Clash 格式。

### 4.2 安全覆盖（重要）

机场订阅是给**桌面客户端**用的，默认值放到服务器上等于自曝。实测该订阅的默认值：

| 配置项 | 订阅默认 | 服务器应设为 | 原因 |
|---|---|---|---|
| `allow-lan` | `true` | `false` | 否则代理口对局域网/公网开放 |
| `bind-address` | `*` | `127.0.0.1` | 否则监听 0.0.0.0 |
| `secret` | **空** | 随机 32 位 | 空 secret 意味着本机任何进程都能改你的代理配置 |
| `dns.listen` | `0.0.0.0:1053` | `127.0.0.1:1053` | 否则变成公开 DNS 解析器，会被滥用 |
| `tun` | — | 删除 | 服务器不需要 TUN |
| `external-ui` | 无 | `ui` | 挂载网页面板 |

用脚本做覆盖，**不要手改订阅文件**（每次刷新会被覆盖）：

```python
#!/usr/bin/env python3
# /usr/local/bin/mihomo-apply.py —— 订阅 → 服务器配置
import sys, re, yaml, pathlib

src, dst = sys.argv[1], sys.argv[2]
secret = pathlib.Path("/etc/mihomo/secret").read_text().strip()
d = yaml.safe_load(open(src, encoding="utf-8"))

d["mixed-port"] = 7890
d["allow-lan"] = False
d["bind-address"] = "127.0.0.1"
for k in ("port", "socks-port", "redir-port", "tproxy-port", "tun"):
    d.pop(k, None)

d["external-controller"] = "127.0.0.1:9090"
d["secret"] = secret
d["external-ui"] = "ui"
d["mode"] = "rule"
d["log-level"] = "info"
d["profile"] = {"store-selected": True, "store-fake-ip": True}
d.setdefault("unified-delay", True)
d["tcp-concurrent"] = True

if d.get("dns"):
    d["dns"]["listen"] = "127.0.0.1:1053"

# 容器侧监听（宿主机 Docker 网桥网关）
d["listeners"] = [{
    "name": "docker-mixed", "type": "mixed", "port": 7891,
    "listen": "172.17.0.1", "proxy": "🔰 节点选择", "udp": True,
}]

# 剔除机场"信息占位节点"（见 4.3）
_PH = re.compile(r"剩余流量|距离下次重置|套餐到期|导航页|官网|订阅|到期时间")
drop = {p.get("name") for p in (d.get("proxies") or []) if _PH.search(p.get("name") or "")}
if drop:
    d["proxies"] = [p for p in d["proxies"] if p.get("name") not in drop]
    for g in d.get("proxy-groups") or []:
        if g.get("proxies"):
            g["proxies"] = [n for n in g["proxies"] if n not in drop] or ["DIRECT"]
    print(f"dropped placeholders: {len(drop)}")

yaml.safe_dump(d, open(dst, "w", encoding="utf-8"),
               allow_unicode=True, sort_keys=False, width=100000)
print(f"applied: proxies={len(d.get('proxies') or [])} "
      f"groups={len(d.get('proxy-groups') or [])} rules={len(d.get('rules') or [])}")
```

### 4.3 剔除"信息占位节点"（踩过的坑）

很多机场会在节点列表里塞几条**假节点**用来展示套餐信息：

```
ss  剩余流量：99.31 GB            waic.normal.main.sys-metric-report.com
ss  距离下次重置剩余：20 天         waic.normal.main.sys-metric-report.com
ss  套餐到期：2027-11-30           waic.normal.main.sys-metric-report.com
ss  导航页：www.xxx.net            waic.normal.main.sys-metric-report.com
```

它们和真实节点同类型（`ss`）、同服务器域名，`url-test` 会把它们当候选。实测就出现过 **`♻️ 自动选择` 选中 `剩余流量：99.31 GB`** 的情况——延迟检测看着正常，但流量实际走不通。

处理方式见上面脚本的 `_PH` 正则：按名称过滤，并同步从各策略组的 `proxies` 列表里剔除（组变空则回退 `DIRECT`，否则内核会因空组报错）。

本次过滤结果：39 个条目 → **35 个真实节点**，自动选择恢复正常（选到 `🇭🇰 香港D[BGP]`）。

### 4.4 应用配置

```bash
python3 /usr/local/bin/mihomo-apply.py /tmp/sub.yaml /tmp/config.new.yaml
mihomo -t -d /etc/mihomo -f /tmp/config.new.yaml     # 先校验
install -m 600 /tmp/config.new.yaml /etc/mihomo/config.yaml
systemctl restart mihomo
ss -ltn | grep -E ':(7890|7891|9090|1053)'
```

## 5. 订阅自动刷新

订阅链接带 token，单独存 600 权限文件，脚本读取：

```bash
# /etc/mihomo/subscription.url   权限 600
https://<机场域名>/config?token=<TOKEN>
```

```bash
#!/usr/bin/env bash
# /usr/local/bin/mihomo-sub-refresh.sh
set -euo pipefail
SUB_URL_FILE=/etc/mihomo/subscription.url
TMP=$(mktemp /tmp/mihomo-sub.XXXXXX.yaml); NEW=$(mktemp /tmp/mihomo-cfg.XXXXXX.yaml)
trap 'rm -f "$TMP" "$NEW"' EXIT

curl -fsS --max-time 60 --retry 5 --retry-delay 5 --retry-all-errors \
     -A "clash-verge/v2.0.0" -o "$TMP" "$(cat "$SUB_URL_FILE")"
python3 /usr/local/bin/mihomo-apply.py "$TMP" "$NEW"
mihomo -t -d /etc/mihomo -f "$NEW" >/dev/null      # 校验失败则保留旧配置
install -m 600 "$NEW" /etc/mihomo/config.yaml
systemctl reload mihomo
echo "refresh ok: $(date '+%F %T')"
```

定时器（每 6 小时，开机 3 分钟后首次）：

```ini
# /etc/systemd/system/mihomo-refresh.timer
[Timer]
OnBootSec=3min
OnUnitActiveSec=6h
Persistent=true

[Install]
WantedBy=timers.target
```

```bash
systemctl enable --now mihomo-refresh.timer
systemctl start mihomo-refresh.service     # 立即跑一次
journalctl -u mihomo-refresh -n 20 --no-pager
```

**注意**：订阅站在本次部署中出现过**间歇性 TLS 断链**（`SSL_read: unexpected eof`）。脚本加了 5 次重试；若最终失败，旧配置保持不动，代理不会中断。极端情况下可手动上传一份订阅文件后执行 `mihomo-apply.py`。

## 6. 无 GUI 的三种操作方式

### 6.1 配置文件 + systemd

```bash
mihomo -t -d /etc/mihomo          # 校验
systemctl restart mihomo          # 应用
systemctl reload mihomo           # 热重载（SIGHUP）
journalctl -u mihomo -f           # 日志
```

### 6.2 REST API

```bash
S=$(cat /etc/mihomo/secret)
A="Authorization: Bearer $S"
C=http://127.0.0.1:9090
```

| 目的 | 请求 |
|---|---|
| 版本 | `GET /version` |
| 所有节点与组 | `GET /proxies` |
| 看某组选中谁 | `GET /proxies/🔰 节点选择` |
| 切换节点 | `PUT /proxies/🔰 节点选择` body `{"name":"🇭🇰 香港A[BGP]"}` |
| 测延迟 | `GET /proxies/<URL编码节点名>/delay?timeout=5000&url=https://www.gstatic.com/generate_204` |
| 热重载配置 | `PUT /configs?force=true` body `{"path":"/etc/mihomo/config.yaml"}` |
| 当前连接 | `GET /connections` |
| 断开全部连接 | `DELETE /connections` |

实测返回：

```console
$ curl -s -H "$A" $C/version
{"meta":true,"version":"v1.19.34"}

$ curl -s -X PUT -H "$A" -H 'Content-Type: application/json' \
    -d '{"name":"REJECT"}' $C/proxies/PROXY -w '%{http_code}'
204

$ curl -s -H "$A" "$C/proxies/DIRECT/delay?timeout=3000&url=http://www.gstatic.com/generate_204"
{"delay":58}
```

> 节点名含 emoji / 空格 / 中文时，路径要做 URL 编码：
> `python3 -c "import urllib.parse,sys;print(urllib.parse.quote(sys.argv[1]))" "🇭🇰 香港A[BGP]"`

### 6.3 浏览器面板（等价于桌面 GUI）

**先澄清一个常见误解**：mihomo **本身不带面板**。它只提供两样东西——静态文件托管（`external-ui` 配置项）和 REST API（`external-controller`）。你在各种教程里看到的界面（metacubexd、yacd、zashboard、Clash Verge Rev 的内置界面）都是**第三方面板**，由内核托管或用别的方式加载，通过 API 操作内核。

| 面板 | 来源 | 说明 |
|---|---|---|
| Clash Verge Rev 的界面 | 项目自带（Tauri） | 只存在于桌面客户端，服务器用不了 |
| **zashboard** | 第三方（Zephyruso/zashboard） | 本次采用，功能全、单页应用 |
| metacubexd | 第三方（MetaCubeX） | 部分版本发行包已下架 |
| yacd | 第三方（haishanh） | 较老，功能少 |

安装 zashboard：

```bash
# 本机下载后上传
curl -fsSL -o dist.zip https://github.com/Zephyruso/zashboard/releases/latest/download/dist.zip
unzip -q dist.zip -d dist
tar czf ui.tar.gz -C dist .
cat ui.tar.gz | ssh root@<IP> 'rm -rf /etc/mihomo/ui && mkdir -p /etc/mihomo/ui && tar xzf - -C /etc/mihomo/ui'
```

配置里 `external-ui: ui` 后重启，面板地址：`http://127.0.0.1:9090/ui/`

从本机访问要开 SSH 隧道：

```bash
ssh -L 9090:127.0.0.1:9090 root@<IP>
# 浏览器打开 http://127.0.0.1:9090/ui/
# 面板里填：地址 127.0.0.1:9090，密钥 cat /etc/mihomo/secret
```

### 6.3.1 把面板挂到公网 Nginx 子路径

不想每次开 SSH 隧道时，用 Nginx 反代。关键点：**别加 `auth_basic`**。

```nginx
location /clash/ {
    allow 203.0.113.10;      # 只放行固定来源 IP
    allow 127.0.0.1;
    deny all;

    # 注意：这里不能加 basic auth——会和 mihomo 的
    # Authorization: Bearer <secret> 抢同一个请求头，导致所有 API 401

    proxy_pass http://127.0.0.1:9090/;
    proxy_http_version 1.1;
    proxy_set_header Host        $host;
    proxy_set_header Upgrade     $http_upgrade;
    proxy_set_header Connection  $connection_upgrade;
    proxy_buffering off;
    proxy_read_timeout 3600s;
}
```

访问方式：

- 面板：`http://<IP>/clash/ui/`
- 面板里"后端地址"填：`http://<IP>/clash`
- 密钥填：`cat /etc/mihomo/secret`

原理：zashboard 的资源用相对路径（`./assets/...`），所以子路径部署天然兼容；API 请求走 `/clash/version` → 被 `proxy_pass` 剥成 `/version` → 内核正常处理。

**踩过的坑**：一开始同时上了 `auth_basic` 和 IP 白名单，结果面板能打开、但切节点/看节点全 401。原因是 nginx 的 basic auth 用 `Authorization: Basic ...`，而 mihomo 要 `Authorization: Bearer ...`，同一个头只能放一种。二选一，本次保留 IP 白名单（更贴合"只给自己用"的场景）。


## 7. 与 Sub2API 对接

### 7.1 为什么需要 `172.17.0.1:7891`

Sub2API 跑在容器里，`127.0.0.1` 指向容器自身，访问不到宿主机的 7890。三个选择：

| 方案 | 评价 |
|---|---|
| 把 7890 绑 `0.0.0.0` | 不推荐，等于对全网开放 |
| 容器 `network_mode: host` | 会打乱 compose 网络与端口映射 |
| **额外监听 `172.17.0.1:7891`** | 推荐，只对 Docker 网桥可达 |

`172.17.0.1` 是默认 bridge 网络的网关地址，容器出站必经，所以稳定可达。

### 7.2 在 Sub2API 里创建代理

面板：`代理管理 → 新建代理`

| 字段 | 值 |
|---|---|
| 名称 | `mihomo-local` |
| 协议 | `http` |
| 主机 | `172.17.0.1` |
| 端口 | `7891` |
| 用户名/密码 | 留空 |

等价 API：

```bash
TOK=$(curl -s -X POST http://127.0.0.1:8080/api/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"email":"<管理员邮箱>","password":"<密码>"}' \
  | python3 -c 'import sys,json;print(json.load(sys.stdin)["data"]["access_token"])')

curl -s -X POST http://127.0.0.1:8080/api/v1/admin/proxies \
  -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
  -d '{"name":"mihomo-local","protocol":"http","host":"172.17.0.1","port":7891,"fallback_mode":"none"}'

# 连通性自测（关键：这个测试是从应用内部发起的）
curl -s -X POST http://127.0.0.1:8080/api/v1/admin/proxies/1/test \
  -H "Authorization: Bearer $TOK"
```

实测返回：

```json
{"code":0,"message":"success","data":{"success":true,"message":"Proxy is accessible",
 "latency_ms":291,"ip_address":"64.118.131.13","city":"下葵涌","region":"葵青区",
 "country":"香港","country_code":"HK"}}
```

### 7.3 账号绑定（最容易漏的一步）

代理建好后，还要**在具体上游账号上选用它**（`账号管理 → 编辑账号 → 代理`），或设为分组默认代理。**只建代理不绑定不会生效**。

批量绑定（推荐，不触碰账号密钥）：

```bash
TOK=<管理员 token>
curl -s -X POST http://127.0.0.1:8080/api/v1/admin/accounts/bulk-update \
  -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
  -d '{"account_ids":[1,2,3,4,5],"proxy_id":1}'
# {"code":0,"data":{"success":5,"failed":0,...}}
```

校验：

```bash
curl -s -H "Authorization: Bearer $TOK" "http://127.0.0.1:8080/api/v1/admin/accounts?page=1&page_size=50" \
  | python3 -c "
import sys,json
for a in json.load(sys.stdin)['data']['items']:
    print(a['id'], a['name'], 'proxy_id=', a.get('proxy_id'))"
```

**关键区分（本轮最大的坑）**：

| 检查项 | 证明了什么 | **不能**证明什么 |
|---|---|---|
| `POST /admin/proxies/{id}/test` | 代理本身可达（应用 → 代理 → 外网） | 业务账号在用这个代理 |
| 账号业务请求 | 账号实际走的链路 | — |

也就是说，**代理自测全绿 + 账号全直连**是完全可能的组合。判断依据看报错前缀：

- `dial tcp ... i/o timeout` / `connection refused` → 没走代理
- `400` / `401` / `429` / `overloaded` → 已经到达上游，网络层没问题

### 7.4 选择节点与模型

上游对地区敏感，同一账号在不同节点上表现不同。实测（账号 3）：

| 节点 | `gpt-6-luna` | `gpt-6.1-sol` |
|---|---|---|
| 🇺🇸 美国01 | ❌ overloaded | ❌ overloaded |
| 🇯🇵 日本01 | ✅ success | ❌ overloaded |

面板里切 `AI` 组节点即可，选择会持久化（`profile.store-selected: true`），重启与订阅刷新都不会丢。

另外账号测试接口的字段是 **`model_id`**，不是 `model`：

```bash
curl -X POST http://127.0.0.1:8080/api/v1/admin/accounts/3/test \
  -H "Authorization: Bearer $TOK" -H 'Content-Type: application/json' \
  -d '{"model_id":"gpt-6-luna"}'
```

不传会落到默认模型，而默认模型很可能不在该账号的可用目录里，于是表现为"测试失败"——其实是模型选择问题。


## 8. 排障表

| 现象 | 原因 | 处理 |
|---|---|---|
| 进程活着但端口全无 | 卡在下载 MMDB | 手工放 `Country.mmdb` 到 `/etc/mihomo/` |
| 启动即退出，日志报配置错误 | 组引用不存在的节点 / 空组 | 检查 `proxy-groups[].proxies`，空组填 `DIRECT` |
| 订阅返回 404 | UA 是浏览器 | 加 `-A "clash-verge/v2.0.0"` |
| 订阅拉取 `SSL_read: unexpected eof` | 订阅站不稳定/限流 | 加重试；失败保留旧配置 |
| 代理口从外网可连 | `allow-lan: true` + `bind-address: *` | 覆盖为 `false` / `127.0.0.1` |
| 容器内连不上代理 | 用了 `127.0.0.1:7890` | 改用 `172.17.0.1:7891` |
| 自动选择挑到奇怪节点 | 机场占位假节点 | 按 4.3 过滤 |
| 延迟测试全失败 | 节点失效或本地网络问题 | `systemctl restart mihomo`，再看日志 |

## 9. 命令速查

```bash
# 状态
systemctl status mihomo --no-pager
ss -ltn | grep -E ':(7890|7891|9090|1053)'
ps -o rss=,pcpu= -p $(pgrep -x mihomo)

# 配置
mihomo -t -d /etc/mihomo
/usr/local/bin/mihomo-sub-refresh.sh
systemctl start mihomo-refresh.service && journalctl -u mihomo-refresh -n 20

# 验证
curl -s -x http://127.0.0.1:7890 https://api.ipify.org
curl -s -o /dev/null -w '%{http_code}\n' -x http://127.0.0.1:7890 https://api.openai.com/v1/models
docker exec sub2api sh -c 'curl -s -o /dev/null -w "%{http_code}\n" -x http://172.17.0.1:7891 https://api.openai.com/v1/models'
```

## 10. 合规提示

国内云厂商的服务条款通常禁止将服务器用作代理出口，被检测到可能限速或停机。本手册仅记录技术实现，实际用途的合规性由使用者自行判断并承担相应责任。
