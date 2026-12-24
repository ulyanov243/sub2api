# sub2api-plus 审计留存设计

> 状态：第一阶段连接点、有界队列、本地回退 sink、OSS 正文上传、PostgreSQL 审计索引、故障隔离和应用生命周期接入已实现。Responses 和 Chat Completions 的结构化解析已接入后台 worker，Anthropic/Gemini 解析、恢复重试和管理查询仍在后续阶段。
>
> 记录日期：2026-12-23（Asia/Shanghai）
>
> 关联项目：`/Users/dongxiang/Projects/LLMLiteLog`

## 1. 背景与决策

此前计划在 Nginx 与 Sub2API 之间部署 LLMLiteLog，用独立反向代理采集模型请求和响应，再把正文存入 OSS，并把索引写入 PostgreSQL。LLMLiteLog 已完成本地模拟网关、流式解析、本地归档、journal/spool 和故障降级原型，但没有接入线上、OSS、PostgreSQL 或真实身份关联。

当前 Sub2API 已作为分发站二开基线，模型调用已经在同一个进程内完成鉴权、路由、账号选择、上游转发、响应流处理和用量记录。继续保留独立前置反向代理会增加一跳网络、重复请求处理和身份关联成本。

已确认的方向如下：

- 审计留存能力直接内置在 sub2api-plus 中，不再部署 LLMLiteLog 独立反向代理。
- plus 由 mihomo 管理和审计留存两条独立主线组成。
- 两条主线在代码、配置、迁移、存储、后台任务、管理入口和前端区域上分开。
- 审计只通过少量网关连接点接入，连接点保持薄，不承载审计业务逻辑。
- 审计是旁路能力，采集故障不能改变模型调用的原有结果。
- 审计关闭时，Sub2API 应继续使用原有网关链路，不能因为审计模块关闭而改变原项目行为。

## 2. 设计目标

审计模块需要长期保存模型调用的可追溯记录，至少能够回答以下问题：

- 哪个用户、API Key、分组和账号发起了调用。
- 调用了哪个入站 endpoint、模型和协议。
- Sub2API 为请求选择了哪个上游账号和上游 endpoint。
- 客户端请求、Sub2API request ID 和上游 request ID 如何关联。
- 请求正文和响应正文是否完整保存。
- 响应是否为流式、是否正常结束、是否发生客户端断开或上游中断。
- 正文对象存放在哪里，是否已完成 OSS 上传，是否可以校验完整性。
- 审计缺失发生在采集、解析、spool、OSS、PostgreSQL 还是重试阶段。

审计模块不负责替换 Sub2API 的鉴权、路由、计费、账号调度、协议转换和模型转发逻辑。

## 3. 明确不采用的边界

- 不再新增独立的 Nginx 前置采集网关。
- 不复制一套 Sub2API 的鉴权、用户、API Key、账号和请求路由系统。
- 不在请求路径同步等待 OSS 或 PostgreSQL。
- 不把 OSS 正文作为 PostgreSQL 大字段长期保存。
- 不通过时间、IP、模型名等近似条件猜测用户身份。
- 不把 LLMLiteLog 的 `trial-v0` 本地 JSON 归档格式直接作为长期生产格式。
- 当前按主要模型调用入口执行较宽的采集范围，不因为范围较宽而在连接点阶段主动收窄。具体协议和大对象的结构化处理仍属于后续实现问题。

## 4. 模块边界

建议目录如下，最终目录可随实现调整，但必须保持审计与 mihomo 的业务隔离：

```text
backend/internal/plus/
├── mihomo/
└── audit/
    ├── ingress/       # 网关连接点使用的薄适配层
    ├── capture/       # 请求/响应观察、边界和完整性状态
    ├── protocol/      # Responses、Chat、Anthropic、Gemini 等协议解析
    ├── spool/         # 本地有界在途缓冲和恢复
    ├── worker/        # 解析、压缩、上传、索引和重试任务
    ├── storage/       # OSS 正文与 PostgreSQL 元数据适配
    ├── migrations/    # plus 审计独立迁移链
    ├── admin/         # 管理 API 和状态查询
    └── audit.go       # 模块装配和生命周期
```

审计模块不得依赖 mihomo 的业务服务。两个模块可以共同使用 Sub2API 提供的数据库连接池、管理员鉴权、审计日志和配置加载基础设施，但各自的表、服务和任务状态必须保持命名空间清晰。

## 5. 上游连接点

连接点只做装配和数据转移，具体业务逻辑放在 `backend/internal/plus/audit/`。

### 5.1 网关路由连接点

在 Sub2API 的网关路由注册处挂载审计 middleware。当前主要连接点是：

- `backend/internal/server/routes/gateway.go`
- 网关依赖装配和 Handler 注册处
- plus 配置加载处
- plus 数据库迁移调用处
- plus 管理路由注册处

middleware 的职责限定为：

1. 检查审计是否启用。
2. 从 Gin Context 读取已经完成鉴权的用户、API Key、分组和请求上下文。
3. 为请求体和响应写入增加有界旁路观察。
4. 将观察结果投递给审计模块的有界入口。
5. 立即继续原有 handler 链路。
6. 对审计入口的普通错误和 panic 做局部隔离。

middleware 不负责解析完整协议，不负责上传 OSS，不负责写 PostgreSQL，也不负责远程重试。

### 5.2 身份上下文

优先保存 Sub2API 已经确定的身份和路由字段：

- `user_id`
- `api_key_id`
- `group_id`
- `account_id`
- 入站 endpoint
- 请求模型和请求中的模型别名
- 客户端 request ID
- Sub2API 生成或传播的 request ID
- 上游 request ID
- 客户端 IP 和 User-Agent
- 实际上游平台和 endpoint

字段是否存在必须以运行时上下文为准。缺少字段时记录为空或 `unknown`，不能通过近似匹配补齐。

### 5.3 覆盖范围

连接点必须覆盖所有进入模型调用链的主要 HTTP 路由，包括：

- OpenAI Responses
- OpenAI Chat Completions
- Anthropic Messages
- Gemini 原生接口
- 其他已经由 Sub2API 转发的文本模型入口

WebSocket、图片、音频、视频、语音和异步任务接口需要单独列出采集策略。当前连接点阶段优先覆盖主要模型调用入口，暂未纳入的接口仍需在后续协议验收中明确状态，不能把未观察到的请求误标为完整审计。

## 6. 请求路径与后台链路

```text
客户端
  ↓
Sub2API 原有鉴权、路由、调度和转发
  ↓
审计 middleware 旁路观察
  ↓
有界内存队列
  ↓（队列满时记录缺失并继续业务）
本地私有 spool（必要时）
  ↓
审计 worker
  ├── 协议解析
  ├── 正文封装和压缩
  ├── OSS 正文上传
  ├── PostgreSQL 元数据写入
  ├── 幂等重试
  └── 失败状态更新
```

### 6.1 请求路径约束

请求路径只允许执行以下操作：

- 读取审计开关和轻量运行状态。
- 读取已经存在于请求上下文中的身份字段。
- 对请求和响应做有界观察。
- 复制不超过单请求上限的数据到有界缓冲。
- 将任务放入有界队列。
- 在需要时追加本地私有 spool。

请求路径禁止执行以下操作：

- 等待 OSS 上传完成。
- 等待 PostgreSQL 写入完成。
- 执行完整 SSE 或 JSON 解析。
- 无限增长的内存聚合。
- 无上限创建 goroutine。
- 直接重试远程存储。
- 因审计错误改变模型调用响应。

### 6.2 响应流观察

响应必须继续沿用 Sub2API 的原有流式发送和 flush 行为。审计只能观察已经写出的字节或经过明确封装的响应事件，不得引入响应缓冲，不得因为等待最终事件而延迟客户端首字节。

响应结束后，审计任务需要区分以下状态：

- HTTP 是否正常 EOF。
- 客户端是否断开。
- 上游是否中断或超时。
- 协议是否收到成功终止事件。
- 解析是否完整。
- 正文是否达到采集上限。
- OSS 和 PostgreSQL 是否完成持久化确认。

## 7. 本地 spool、队列和 worker

LLMLiteLog 的 journal/spool 设计可以作为本地在途缓冲的参考，但需要按 Sub2API 进程生命周期重做适配。

### 7.1 有界队列

- 队列容量必须有明确上限。
- 队列满时当前请求继续执行，记录 `capture_gap` 和固定原因码。
- 队列写入不能因为 OSS、PG 或磁盘变慢而阻塞模型转发。
- worker 数量必须固定或有明确上限。
- worker 发生普通 panic 时，需要恢复并记录模块故障，不得让进程退出。

### 7.2 本地 spool

- spool 目录必须是独立的 plus 审计目录，不能和 Sub2API 数据目录、mihomo 配置目录或长期备份目录混用。
- spool 文件需要有私有权限、临时文件提交、fsync、原子 rename 和清理策略。
- spool 只作为有限的在途缓冲，不作为长期正文仓库。
- 重启恢复的记录必须标记为部分或未确认，不能伪装成完整对话。
- spool 达到容量、磁盘剩余空间不足或恢复失败时，业务继续并记录审计缺失。

### 7.3 worker 处理顺序

建议顺序如下：

1. 读取内存任务或 spool 任务。
2. 校验任务版本、幂等键和正文哈希。
3. 解析协议正文，生成可检索摘要。
4. 生成长期正文封装并压缩。
5. 上传 OSS，取得 object key、版本或 ETag 等确认信息。
6. 写入 PostgreSQL 审计索引和对象状态。
7. 更新任务为 `stored`。
8. 确认成功后删除对应 spool。

任何阶段失败都保留可恢复状态，使用有界重试。达到重试上限后标记为 `failed` 或 `partial`，不影响模型业务。

## 8. 存储职责

### 8.1 OSS

OSS 保存较大的请求和响应正文，以及需要保留的协议封装内容。

对象 key 需要包含稳定的租户或实例命名空间、日期分区和审计记录 ID。具体 key 规则、压缩格式、生命周期和存储地域待实现前确认。

OSS 对象至少需要能够校验：

- 审计记录 ID
- 正文类型
- 编码或压缩方式
- 原始观察字节数
- 封装后字节数
- SHA-256
- 解析器版本
- 创建时间

### 8.2 PostgreSQL

PostgreSQL 保存可检索元数据、身份关联、状态和 OSS 对象定位，不保存大段正文。

建议的 plus 命名空间包括：

- `plus_audit_captures`：一次模型调用的主记录
- `plus_audit_bodies`：请求、响应和对象索引
- `plus_audit_attempts`：上传、写库和恢复尝试
- `plus_audit_schema_migrations`：审计独立迁移记录

最终表结构需要在实现阶段根据查询和保留策略定稿。表设计必须支持：

- 按时间、用户、API Key、账号、模型、endpoint 查询。
- 按完整性状态查询。
- 按 OSS 上传状态查询。
- 通过 request ID 关联 Sub2API 用量记录和运维日志。
- 记录解析器版本和审计模块版本。

## 9. 独立启停

建议配置结构如下：

```yaml
plus:
  mihomo:
    enabled: true
  audit:
    enabled: false
```

审计关闭时必须满足：

- 网关 middleware 直接放行。
- 不包装请求体和响应写入。
- 不创建审计 worker 任务。
- 不连接 OSS。
- 不访问审计表。
- 不改变原有网关响应、状态码、流式行为和性能路径。

审计启用后仍应支持运行时暂停新采集。暂停只影响新请求的审计接纳，不中断已接纳请求，不停止 Sub2API 网关。

mihomo 的启停和审计的启停互不影响。mihomo 不可用时，审计仍可保存调用记录。审计不可用时，mihomo 和 Sub2API 原有模型调用继续运行。

## 10. 故障隔离

审计模块必须对以下故障执行 fail-open：

- 审计专属配置缺失、超限或无法初始化。
- 审计数据库迁移失败。
- OSS 凭证错误、网络错误、限流或服务不可用。
- PostgreSQL 写入超时、连接池耗尽或事务失败。
- 本地 spool 初始化失败、写入失败或恢复失败。
- 单请求采集超过上限。
- 解析器遇到未知事件、非法 JSON 或不完整流。
- 队列满、worker 超时和重试耗尽。
- 审计模块内部普通 panic。

故障处理要求：

- 业务请求继续使用 Sub2API 原有处理链路。
- 审计状态记录固定原因码和阶段。
- 不把 OSS、PG 或解析错误透传给模型调用方。
- 不让失败任务无限重试。
- 不让审计日志无限增长。
- 不因审计专属模块初始化失败阻止 Sub2API 启动。全局配置文件语法错误仍按 Sub2API 原有配置加载语义处理。

这项设计针对模块级故障和普通 panic。进程级 OOM、runtime fatal 或宿主机故障不在本方案的隔离承诺范围内。

## 11. 安全和隐私边界

- 当前企业内部审计策略允许请求和响应正文按采集上限原样保存，正文中的敏感字段不做脱敏。API Key、Authorization、Cookie、订阅链接 token 和 mihomo secret 仍不从请求头或配置中额外采集到审计记录。
- OSS 和 PG 凭证只从受保护的环境变量或服务器配置读取。
- 审计正文的访问必须复用 Sub2API 管理员鉴权和权限体系。
- 管理页面默认展示元数据和状态，正文查看需要明确的权限控制和审计记录。
- 日志中不得输出对话正文、工具参数、密钥、完整 URL 查询串或原始认证头。
- 采集的客户端 IP、User-Agent 和对话正文属于内部数据，保留期限和访问范围需要单独定稿。

## 12. 分期实施

### 第一阶段：连接点和最小留存链路

- 增加 `plus.audit.enabled` 配置。
- 建立审计模块装配和独立生命周期。
- 在网关路由处接入薄 middleware。
- 从 Sub2API Context 读取身份和 request ID。
- 建立有界内存队列和本地私有 spool。
- 保存请求、响应、状态、哈希和完整性字段。
- 先完成 PostgreSQL 元数据和 OSS 正文的最小可用写入。
- 审计关闭、队列满、存储故障和初始化失败回归通过。

### 12.1 当前已实现的第一步

- `backend/internal/plus/audit/` 已提供独立 `Service`、Gin middleware、有界队列、固定 worker、请求/响应有界采样、SHA-256、身份上下文读取和普通 panic 隔离。
- 网关在 `/v1/`、`/v1beta/`、Codex、Antigravity 和无前缀兼容入口的主要模型 POST 路由挂载审计 middleware。middleware 不读取凭据头，不等待 worker，不改变原有响应写入和流式发送。
- `plus.audit.enabled=false` 时不创建队列和 worker，路由直接沿用原有网关路径。
- `plus.audit.spool_dir` 配置后，worker 使用私有目录、临时文件、`fsync` 和原子 rename 写入单条 JSON 记录，并受 `plus.audit.spool_max_bytes` 限制。该目录继续作为远程存储失败时的本地回退和阶段性恢复入口，不能视为 OSS 长期正文仓库。
- `plus.audit.postgres_enabled=true` 时，后台 sink 将审计元数据写入 plus 自有的 `plus_audit_captures`、`plus_audit_bodies` 和 `plus_audit_attempts` 表。迁移文件为 `backend/internal/plus/migrations/002_audit.sql`，使用既有独立的 `plus_schema_migrations` 记录表和 plus Advisory Lock。
- `plus.audit.oss_enabled=true` 且配置完整时，后台 sink 使用 S3 兼容 API 上传 gzip 压缩的请求和响应原始字节。对象 key 按 UTC 日期、capture ID 和 body 类型组织，并把对象 key、ETag、原始字节数、SHA-256 和上传状态写入 PostgreSQL。
- 远程 sink 只在后台 worker 中运行。远程初始化失败时自动回到现有本地 sink。远程写入失败时尽力保留本地副本并返回存储错误，使审计缺口可见，同时不影响模型响应。
- Responses 和 Chat Completions 的 SSE、非流式 JSON、工具调用、终止状态和解析缺口在后台 worker 中生成结构化摘要。解析不会进入请求路径，摘要和 `parser_version` 会随审计记录写入本地 sink 或 PostgreSQL。
- 审计专属配置超限时自动关闭审计并保持 Sub2API 启动。middleware finalization panic、sink panic、worker panic、队列满、spool 超容量、请求取消、下游写失败和 SSE 完成未知状态均有局部处理或原因码，不改变业务响应。
- 审计服务已经接入应用生命周期，关闭时先停止接纳新任务，再 drain 队列并等待 worker 退出。
- 已增加审计关闭、响应保持不变、身份字段关联、有限正文采样、sink/worker 故障恢复、队列缺口、spool 容量和 SSE 状态测试。后端 `go test ./...` 已通过。

当前实现仍有明确边界。OSS 对象读取、长期保留策略、分区和真实 PostgreSQL/OSS 环境验收仍未完成。采集范围保持当前宽口径，正文原样保存是企业内部审计决策。

### 12.2 本轮 review 修复结果

- plus 迁移拆分为 mihomo 与 audit 两条执行入口。Sub2API 上游迁移失败仍按原语义处理，plus mihomo 或 audit 迁移失败只记录日志并继续启动。`plus.audit.enabled=false` 时不会执行 audit 迁移。
- 远程存储要求 PostgreSQL 与 OSS 成对启用。配置不完整时自动回到私有本地 spool。未配置 `spool_dir` 时使用 `DATA_DIR/plus-audit-spool`，没有 `DATA_DIR` 时使用 `./data/plus-audit-spool`。
- worker 估算队列、并发 worker、双正文、解析和 gzip 临时副本的内存预算。超限时仅关闭审计模块。
- 解析器异常会记录 `parser:parser_failed` 并继续保存原始请求和响应。Responses reasoning summary 事件记录 `reasoning_summary_unsupported`，不会伪装为完整解析。
- 增加 Anthropic Messages 和 Gemini 原生响应的最小结构化摘要，增加上游响应 request ID 字段。
- spool 启动时扫描有限数量的 JSON 记录，损坏文件改名保留，恢复记录标记 `spool_recovered`。远程写入失败最多进行两次有界后台重试，成功后删除已恢复的 spool 文件。
- `plus_audit_attempts.finished_at` 改为可空，started 记录只有结束时才写完成时间。
- 增加管理员状态、列表、详情、失败任务列表和正文读取接口，列表支持 request ID、用户、模型、状态和时间过滤。正文读取写入 `plus_audit_body_access_logs`。接口复用 Sub2API 管理员鉴权。

### 第二阶段：协议解析和查询

- 复用并改造 LLMLiteLog 的 Responses、Chat Completions 解析器。
- 增加 Anthropic 和 Gemini 的协议解析。
- 保存文本、工具调用、工具结果和失败响应的结构化摘要。
- 增加管理员审计查询和状态页面。
- 增加按用户、API Key、账号、模型、时间和 request ID 查询。

### 第三阶段：恢复、重试和容量治理

- 增加幂等上传和写库。
- 增加有界重试、失败任务扫描和恢复状态。
- 增加 OSS 生命周期、正文保留期限和本地 spool 清理策略。
- 以真实请求体积、流式时长、并发和压缩率重新校准容量。

## 13. 验收要求

实现完成后至少需要验证：

- 审计关闭时原有网关测试和流式行为不变。
- 审计开启时 Responses、Chat Completions、Anthropic、Gemini 主要路径能关联用户和 request ID。
- 非流式、流式、错误响应、上游中断和客户端断开都能保存明确状态。
- `response_started`、`response_state` 和 `response_complete` 能区分未开始、正常结束、写失败、请求取消和 SSE 完成未知。
- SSE 跨分片、UTF-8 跨分片、done 事件去重和工具调用不重复拼接。
- 队列满、spool 失败、OSS 不可用、PG 不可用和解析失败时，模型调用仍然成功或按原有网关语义失败。
- spool 达到 `spool_max_bytes` 时停止新增落盘并记录 `audit_store_failed`，不阻塞模型调用。
- 审计 worker panic 后可以恢复工作，Sub2API 进程继续提供模型服务。
- 重启后已落盘 spool 可以恢复为明确的部分或未确认记录。
- 审计请求路径不等待远程存储，不引入明显的首字节延迟。
- 审计表、OSS 对象和本地 spool 不额外采集完整 API Key、Authorization、Cookie 或 secret。请求和响应正文按企业内部审计决策原样保存。
- 上游同步后，审计模块只需要恢复登记的薄连接点，不需要重新修改各个模型 Handler 的业务实现。

## 14. 待定问题

以下问题在进入代码实现前需要单独定稿：

- 第一阶段保存完整原始请求/响应的具体上限和长期对象封装方式。
- 图片、音频、视频和 base64 内容的结构化处理方式。当前采集范围保持宽口径，不以此问题收窄网关连接点。
- OSS 服务类型、地域、endpoint、授权方式、bucket 和生命周期。
- PostgreSQL 审计索引的查询字段、分区方式和保留期限。
- 单请求、单用户和全局的采集上限与队列容量。
- spool 的恢复窗口和失败任务保留周期。spool 最大容量已配置为独立上限。
- 审计正文查看的管理员权限、二次确认和访问日志。
- Sub2API request ID 与上游 request ID 的最终字段来源和关联规则。
- 是否允许对审计正文进行脱敏或字段级过滤。

在上述问题定稿前，不应把审计模块标记为生产可用，也不应在阿里云日本生产机直接调试或切流。
