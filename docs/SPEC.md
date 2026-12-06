# FRP 多用户管理系统开发文档

Dec 5, 2026 · @Jerry

> **修订版 v1.1（2026-12-05）**：对照 frp **v0.72.0** 源码核对后修订。主要变化：
> 流量增量算法修正（防跨时区重复计数）、带宽上限明确为“单代理”、禁用/超配额的生效边界、
> http 代理不触发 NewUserConn 的补救方案、改写时保留未知字段、stcp `allow_users` 约束、
> 首次启动设置码、Caddy 按需证书、一键安装与升级流程。与原文差异的源码依据见 `docs/DEVIATIONS.md`，
> 实现层面的取舍见 `docs/DECISIONS.md`。

## 1. 项目概述

本项目开发一个名为 **frp-auth** 的独立服务，通过 frps 官方的 Server Plugin（HTTP 插件）机制，给 frp 加上多用户、权限隔离、流量统计和 Web 管理面板，**不修改 frp 源码**。目标场景是一台 frps 服务器供家人共用，每人拿到一份自己的 frpc 配置即可使用。

### 1.1 目标

- 每个家庭成员一个账号（用户名 + 独立 token），可随时禁用、设置到期时间、重置 token。
- 按用户隔离资源：远程端口段、子域名 / 自定义域名、可用代理类型、最大代理数、**单代理**带宽上限、每月流量配额。
- 按用户、按代理统计每日流量。
- 管理员通过 Web 面板管理一切，并能一键下载某个用户的 `frpc.toml`，或给家人一条一键安装命令。
- 单个二进制文件（前端打包进 Go 程序），资源占用低，适合小 VPS。
- 安装简单：准备好 VPS 和两条 DNS 记录后，一条命令、三个问题完成上线（见第 11 节）。

### 1.1.1 已知限制（写进 README）

- 带宽上限作用于每个代理，用户开 N 个代理最多可用 N 倍带宽；按用户总量限速需要修改 frp，不在范围内。
- xtcp 为 P2P 直连，流量不经过服务器：无法统计、无法限速，打通后禁用也无法切断，因此默认不开放。
- 禁用 / 到期 / 超配额只阻止**新**连接；已建立的长连接要等客户端被踢下线（心跳被拒，≤ 约 30–90 秒）才断开。udp 代理不触发逐连接回调，同样依赖踢下线。

### 1.2 非目标（本期不做）

- 不修改、不 fork frp 本身；frp 升级只需替换官方二进制。
- 不做计费、支付、公开注册。
- 不做多台 frps 集群管理。
- 家庭成员自助门户放在可选的第四阶段。

### 1.3 术语

| 术语 | 含义 |
| --- | --- |
| frps | frp 服务端，部署在有公网 IP 的服务器上 |
| frpc | frp 客户端，运行在家人的电脑 / NAS / 树莓派上 |
| frp-auth | 本项目，同时提供插件接口和管理面板 |
| 插件接口 | frps 在用户登录、创建代理等时刻回调的 HTTP 接口 `/handler` |
| 全局 token | frps 自身 `auth.token`，所有客户端共用，作为第一道防线 |
| 用户 token | 每个用户独立的凭证，经 frpc 的 `metadatas.token` 传给插件 |
| 代理（proxy） | frpc 配置中的一条 `[[proxies]]` 映射 |

## 2. 总体架构

frps 保持官方原版，所有多用户逻辑都在旁边独立运行的 frp-auth 里：frps 在关键时刻回调 frp-auth 做审核，frp-auth 再定时从 frps 拉取流量数据。

```text
 家人设备 frpc ──7000/TLS──▶ frps(官方 v0.72.0) ──POST /handler──▶ frp-auth :7200 (回环)
                                  ▲   │ Dashboard API :7500 (回环)       │
 访问者 ──tcp 10000-19999────────┘   └──────────◀── 每 60s 拉流量 ──────┤
 访问者 ──https *.home──▶ Caddy :443 ──forward_auth──▶ frp-auth :7300   │
                              └──reverse_proxy──▶ frps vhost :8080        │
 管理员 ──https panel──▶ Caddy ──▶ frp-auth 管理面板 :7300 ──▶ SQLite ◀──┘
```

三条主要链路：

1. **准入**：frpc 登录或注册代理 → frps 回调 `/handler` → frp-auth 查内存缓存，判断放行、拒绝或改写。
2. **访问**：访问者连上家人的端口 → frps 回调 NewUserConn → frp-auth 检查账号状态和 IP 白名单。访问 http 子域名时 frps **不会**回调 NewUserConn（v0.72.0 源码确认），改由 Caddy 的 `forward_auth` 询问 frp-auth 做同样的检查（M3）。
3. **统计**：流量采集任务每 60 秒读一次 frps Dashboard API，按增量写入 SQLite，并刷新配额状态。

## 3. 技术选型与目录结构

后端用 Go，前端用 Vue 3，最终编译成一个内嵌前端的单文件 `frp-auth`。选 Go 是因为可以直接对照 frp 的源码结构体，部署也只需一个二进制。

| 层 | 选型 | 说明 |
| --- | --- | --- |
| 语言 | Go 1.22+ | 与 frp 同语言 |
| frp 版本 | v0.72.0（写死） | 升级流程见 11.7 |
| HTTP 框架 | chi 或 Gin | 二选一，保持轻量 |
| 数据库 | SQLite，驱动 `modernc.org/sqlite` | 纯 Go，免 CGO，方便交叉编译 |
| ORM / 迁移 | GORM + 启动时自动迁移 | 也可用 sqlc，由开发方决定 |
| 配置 | TOML（`BurntSushi/toml`） | 与 frp 新版配置风格一致 |
| 鉴权 | bcrypt + JWT（HttpOnly Cookie） | 管理员登录 |
| 加密 | AES-256-GCM | 加密存储用户 token，便于重新生成配置 |
| 日志 | `log/slog`，JSON 输出 |  |
| 前端 | Vue 3 + Vite + TypeScript + Element Plus + ECharts | 构建产物用 `go:embed` 打包 |
| 测试 | `go test` + 基于 docker compose 的集成测试 | 真实启动 frps / frpc |

```text
frp-auth/
├── cmd/frp-auth/main.go        # 入口：serve / admin reset-password / user add 等子命令
├── internal/
│   ├── config/                 # 读取 frp-auth.toml
│   ├── model/                  # 数据表结构
│   ├── store/                  # 数据库访问
│   ├── plugin/                 # frps 插件接口 /handler 及各 op 处理
│   │   ├── handler.go
│   │   ├── login.go
│   │   ├── newproxy.go
│   │   ├── ping.go
│   │   ├── userconn.go
│   │   └── types.go            # 请求/响应结构，对照 frp 源码
│   ├── policy/                 # 端口、域名、配额等纯函数校验（重点单测）
│   ├── cache/                  # 用户状态内存缓存
│   ├── stats/                  # 定时拉取 frps Dashboard API
│   ├── api/                    # 管理后台 REST API
│   ├── auth/                   # 管理员登录、JWT、限流
│   ├── crypto/                 # token 生成与 AES-GCM
│   └── frpcgen/                # frpc.toml 模板渲染
├── web/                        # Vue 前端源码
├── deploy/
│   ├── docker-compose.yml
│   ├── frps.toml.example
│   ├── frp-auth.toml.example
│   ├── Caddyfile.example
│   └── frp-auth.service        # systemd
├── test/integration/           # 集成测试
├── Dockerfile
├── Makefile
└── README.md
```

## 4. 数据模型

共 8 张表，全部存放在一个 SQLite 文件中（WAL 模式，`busy_timeout` 5 秒，因为命令行与服务进程可能同时写）。时间字段统一存 UTC，前端按浏览器时区显示；流量单位统一为字节。

### 4.1 admins（管理员）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| id | int PK |  |
| username | text unique |  |
| password\_hash | text | bcrypt，cost ≥ 10 |
| must\_change\_password | bool | 为 true 时除改密码接口外全部返回 403 |
| pwd\_version | int | 每次改密码 +1，写进 JWT；不一致的 JWT 立即失效 |
| created\_at / updated\_at | datetime |  |

### 4.2 users（家庭成员）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| id | int PK |  |
| username | text unique | 正则 `^[a-z0-9_-]{2,32}$`，即 frpc 的 `user` 字段 |
| display\_name | text | 如“妈妈” |
| token\_enc | blob | 用户 token 经 AES-GCM 加密后的密文 |
| token\_hash | text | token 的 SHA-256，登录校验时用常量时间比较 |
| status | text | `active` / `disabled` |
| expire\_at | datetime 可空 | 空表示永不过期 |
| port\_min / port\_max | int | 可用远程端口段，闭区间 |
| max\_proxies | int | 同时在线的代理数上限，默认 10 |
| allowed\_types | text | 逗号分隔，默认 `tcp,udp,http`；可选 `stcp`、`sudp`、`tcpmux`、`https`、`xtcp`（xtcp 见 1.1.1） |
| bandwidth\_limit | text | 如 `2MB`，**每个代理**的上限，空表示不限速 |
| monthly\_quota\_bytes | int | 每月流量配额，0 表示不限 |
| allowed\_visitor\_cidrs | text | 访问者 IP 白名单，逗号分隔 CIDR，空表示不限 |
| note | text | 备注 |
| last\_login\_at / last\_login\_ip | datetime / text | 由 Login 回调更新 |
| created\_at / updated\_at | datetime |  |

### 4.3 user\_domains（用户可用域名）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| id | int PK |  |
| user\_id | int FK | 删除用户时级联删除 |
| kind | text | `subdomain` 或 `custom` |
| value | text unique | 子域名前缀（如 `mom-nas`）或完整域名（如 `photos.example.com`） |

自定义域名不得等于 `subdomain_host` 或以 `.<subdomain_host>` 结尾，否则可绕过子域名分配，抢占别人的子域名。

### 4.4 proxies（代理状态）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| id | int PK |  |
| user\_id | int FK |  |
| name | text unique | frps 内部的完整名称，即 `用户名.代理名` |
| type | text | tcp / http 等 |
| remote\_port | int 可空 |  |
| subdomain / custom\_domains | text |  |
| online | bool | NewProxy 置 true，CloseProxy 置 false |
| last\_start\_at / last\_close\_at | datetime |  |

### 4.5 traffic\_daily（每日流量）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| proxy\_name | text | 联合主键之一 |
| date | text `YYYY-MM-DD` | 联合主键之一，按配置的 `timezone` |
| user\_id | int | 联合主键之一；按用户汇总一律用它，避免删除用户后用户名复用造成混淆 |
| bytes\_in / bytes\_out | int | 当天累计值 |

### 4.6 traffic\_cursor（统计游标）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| proxy\_name | text PK |  |
| last\_in / last\_out | int | 上次从 frps 读到的当日原始计数 |
| last\_date | text | 上次读取所属日期，用于跨天判断 |

### 4.7 audit\_logs（审计日志）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| id | int PK |  |
| time | datetime |  |
| actor | text | `admin:<用户名>` 或 `plugin` |
| user\_id | int 可空 | 涉及的家庭成员 |
| action | text | 如 `login_ok`、`login_reject`、`proxy_reject`、`user_update`、`token_reset` |
| detail | text | JSON，含拒绝原因、端口等 |
| ip | text |  |

审计日志默认保留 90 天，由定时任务清理。`quota_exceeded` “每用户每月只写一次”通过查询本月是否已有该记录实现，不另设字段。

### 4.8 install\_links（一次性安装链接，M3）

| 字段 | 类型 | 说明 |
| --- | --- | --- |
| id | int PK |  |
| user\_id | int FK | 删除用户时级联删除 |
| code\_hash | text unique | 下载码的 SHA-256，链接里只有下载码，不含用户 token |
| platform | text | `linux` / `darwin` / `windows` |
| expire\_at | datetime | 默认 24 小时 |
| used\_at | datetime 可空 | 用过一次即失效 |

> v1.2 补充（M3）：platform 增加 `docker`（NAS，下载内容为 frpc.toml）；新增 `examples`（生成链接时勾选的示例代理）与 `created_at` 列。见 DECISIONS 第 36、37 条。

## 5. frps 插件接口实现规范

插件是本项目的核心：frps 在 6 个时刻同步调用 `POST /handler`，frp-auth 必须在 200ms 内答复放行、拒绝或改写。所有校验逻辑写成 `internal/policy` 中的纯函数，便于单元测试。

### 5.1 通用协议

请求：`POST /handler?version=0.1.0&op=<操作名>`，请求头 `X-Frp-Reqid` 用于追踪，请求体如下：

```json
{ "version": "0.1.0", "op": "Login", "content": { } }
```

三种响应：

```json
{ "reject": true, "reject_reason": "invalid token" }
{ "reject": false, "unchange": true }
{ "reject": false, "unchange": false, "content": { } }
```

- 改写时 `content` 必须是**完整**的原结构体，只修改需要变更的字段。frps 会把返回的 `content` 反序列化进自己的结构体，缺失的字段会被当成零值，所以**改写一律在原始 JSON 上打补丁**（只覆盖要改的键，其余键原样返回），不能用自己的 Go 结构体序列化回去，否则 frps 升级新增的字段会被悄悄清空。必须有测试：请求里带一个未知字段，响应里原样保留。
- 各 op 的 `content` 字段以所选 frp 版本源码为准：`pkg/plugin/server/types.go` 和 `pkg/msg/msg.go`。已对照 v0.72.0 核对，见 `docs/DEVIATIONS.md`。
- 拒绝原因会显示在 frpc 日志里（frps 的 `detailedErrorsToClient` 默认 true），要写清楚，例如 `remote port 8080 not in your range 10100-10199`。
- 插件内部出错（如数据库异常）时一律**拒绝**（fail-closed），同时记录错误日志。
- frps 调用插件的 HTTP 客户端**没有超时**（v0.72.0），frp-auth 卡住会让 frps 对应流程一起卡住。因此 `/handler` 自身设 150ms 处理时限，超时按 fail-closed 拒绝；处理路径只读内存缓存，数据库写入（last_login、proxies、审计）异步进行。
- `/handler` 只接受来自回环地址的请求，其他来源一律返回 403。
- 注意：frps 先调用插件 Login，**之后**才校验全局 token，所以插件会收到全局 token 错误的请求；插件不依赖全局 token 做任何判断。

### 5.2 Login（客户端登录）

关键字段：`user`、`metas`（用户 token 在 `metas.token`）、`client_address`、`run_id`、`version`。

1. `user` 为空 → 拒绝：`user is required`。
2. 用户不存在，或 `sha256(metas.token)` 与 `token_hash` 不一致（用常量时间比较）→ 拒绝：`invalid user or token`。两种情况返回相同的提示，避免泄露用户名是否存在。
3. `status = disabled` → 拒绝：`account disabled`。
4. `expire_at` 已过 → 拒绝：`account expired`。
5. 本月流量已超出 `monthly_quota_bytes` → 拒绝：`monthly traffic quota exceeded`。
6. 校验通过 → 更新 `last_login_at` / `last_login_ip`，写审计日志 `login_ok`，返回 `unchange: true`。

每次拒绝都写审计日志 `login_reject`。同一 **“用户名 + 来源 IP”** 每分钟失败超过 10 次时，后续 5 分钟内该组合的请求直接拒绝（`too many failed attempts, retry later`）。按组合计数是为了避免家里一台设备配错 token 就把同一 NAT 出口下的全家锁住；另设单 IP 每分钟 60 次失败的总上限，防止换用户名爆破。

### 5.3 NewProxy（创建代理）

关键字段：`user.user`、`proxy_name`、`proxy_type`、`remote_port`、`subdomain`、`custom_domains`、`bandwidth_limit`、`bandwidth_limit_mode`、`allow_users`、`group`。

1. 重新检查用户状态，规则同 Login 第 3–5 步。
2. `proxy_type` 不在 `allowed_types` 中 → 拒绝。
3. tcp / udp 类型：
   - `remote_port` 在 `[port_min, port_max]` 之外 → 拒绝。
   - `remote_port = 0`（随机端口）→ 在该用户端口段内挑一个空闲端口并**改写** `remote_port`。端口段内没有空闲端口时拒绝。挑端口要加互斥锁，并把刚分配的端口“预占”30 秒，防止两个并发请求拿到同一个端口。
4. http / https / tcpmux 类型：
   - `subdomain` 必须在该用户的 `user_domains`（kind = subdomain）中。
   - `custom_domains` 中的每一项都必须在该用户的 `user_domains`（kind = custom）中（比较时忽略大小写和末尾的点）。
5. stcp / sudp / xtcp 类型：`allow_users` 只能为空或只含该用户自己（为空时 frps 默认只允许同用户的访问者）；包含 `*` 或其他用户名 → 拒绝。防止知道 sk 的其他家人跨用户访问。
6. `group`（负载均衡分组）非空时，改写为 `用户名.原分组名`，避免不同用户加入同一分组互相抢流量。
7. 该用户当前在线代理数已达到 `max_proxies` → 拒绝。在线数按“已放行且未关闭”统计；同名代理重新注册（断线重连）不重复计数。
8. 用户设置了 `bandwidth_limit` → 改写 `bandwidth_limit` 为该值，并把 `bandwidth_limit_mode` 设为 `server`，在服务端强制限速，用户改客户端配置无法绕过。v0.72.0 的 NewProxy 已确认有这两个字段。限速作用于单个代理（见 1.1.1）。
9. 通过 → 在 proxies 表中 upsert 一条记录（`online = true`），返回放行或改写后的内容。

注意：插件放行不代表 frps 注册成功（端口被其他进程占用、名称冲突等仍会失败），而失败时 frps 不会发 CloseProxy。因此 `online` 以流量任务从 Dashboard 读到的状态为最终依据（8.3），偏差最多持续一个采集周期。

代理名规则：v0.72.0 中由 **frpc** 在发送前加上 `用户名.` 前缀（`pkg/naming`），插件收到的就是 `用户名.代理名`。插件仍做防御：不带前缀时自行拼接，统一以 `用户名.代理名` 入库。集成测试确认实际行为。

### 5.4 CloseProxy（代理关闭）

把对应 proxies 记录置为 `online = false`，更新 `last_close_at`。始终返回 `unchange: true`。

### 5.5 Ping（心跳）

检查用户状态（禁用、过期、超配额），不满足条件就拒绝。v0.72.0 的实际行为（源码确认）：

- frps 收到被拒的 Ping 后只回一个带错误的 Pong，**不会主动断开**；是 frpc 收到带错误的 Pong 后自己关闭会话，重连时 Login 被拒。
- 启用 tcpMux（默认）时，frpc 的 `heartbeatInterval` 和 frps 的 `heartbeatTimeout` **默认都是 -1（关闭）**。因此：
  - 生成的 frpc 配置显式设置 `transport.heartbeatInterval = 30`；
  - frps.toml **必须**显式设置 `transport.heartbeatTimeout = 90`。这样即使被篡改的 frpc 忽略错误 Pong，被拒的 Ping 不会刷新 frps 的心跳时间，90 秒后 frps 也会断开它。
- 不能只靠 Ping 来踢人，见 5.7。

### 5.6 NewWorkConn（工作连接）

只做用户状态检查，规则同 Ping。

> v1.1 补充：Ping、NewWorkConn、NewProxy、NewUserConn 都会核对 `user.metas.token` 是否仍与当前 token 一致，重置 token 后旧会话按“禁用”同样的时效被断开（见 DECISIONS 第 25 条）。

### 5.7 NewUserConn（访问者连接）

关键字段：`user.user`、`proxy_name`、`proxy_type`、`remote_addr`。

1. 用户状态检查（禁用、过期、超配额）→ 不满足则拒绝。即使客户端仍在线，被禁用用户的服务也会立刻无法访问。
2. 用户设置了 `allowed_visitor_cidrs` 且 `remote_addr` 不在其中 → 拒绝。

这个回调**每个访问连接都会触发一次**，频率最高，必须只读内存缓存，不查数据库。

**触发范围**（v0.72.0 源码确认）：只有 tcp、https、tcpmux、stcp、sudp 会触发。**http、udp、xtcp 不触发**。补救措施：

| 类型 | 补救 |
| --- | --- |
| http | Caddy 对 `*.home.<域名>` 和自定义域名加 `forward_auth`，询问 frp-auth 的 `/caddy/auth`（按 Host 找到所属用户，检查状态与 IP 白名单）。M3 实现；M1 阶段 http 只能靠心跳踢人。 |
| udp | 只能靠心跳踢人（≤ 约 30–90 秒），写进已知限制。 |
| xtcp | 默认不开放（1.1.1）。 |

### 5.7.1 生效边界汇总

| 场景 | 禁用 / 到期 / 超配额后多久生效 |
| --- | --- |
| tcp / https / stcp 的新连接 | ≤ 10 秒（缓存刷新周期；后台操作则立即） |
| http 的新请求 | M3 起立即（Caddy forward_auth）；之前同下一行 |
| 已建立的长连接、udp | 客户端被踢下线时：正常 frpc ≤ 约 30 秒，篡改过的 frpc ≤ 约 90 秒 |
| 重新登录 | 立即被拒 |

### 5.8 用户状态缓存

- 启动时把全部用户加载进内存，用 `map[username]*UserState` 加读写锁保存。
- 管理后台修改用户后立即刷新缓存；命令行等外部进程的修改通过每秒检查 SQLite `data_version` 发现并立即刷新；另外每 10 秒全量刷新一次作为兜底。
- 流量统计任务更新各用户的本月用量后，同步写进缓存中的 `over_quota` 标记。
- frp-auth 启动时把 proxies 表中所有记录置为 `online = false`，之后由 NewProxy 和流量统计任务重新校准。
- 在线代理数（用于 `max_proxies`）也在内存中维护：NewProxy 放行时按代理名加入集合，CloseProxy 移除，流量任务按 Dashboard 结果整体校准。用集合而不是计数，断线重连时同名代理不会重复计数。
- Login / NewProxy / Ping 等的判断全部读缓存；last_login、proxies upsert、审计日志进入一个带缓冲的异步写队列，队列满时丢弃审计并记 warn，不阻塞插件响应。

## 6. 管理后台 REST API

所有接口挂在 `/api` 下，监听 `admin_listen` 端口，与插件端口分开。除登录和首次设置接口外均需管理员登录态（HttpOnly + SameSite=Strict 的 Cookie，内含 JWT，有效期 7 天）。JWT 中带 `pwd_version`，改密码后旧会话全部失效；`must_change_password = true` 时只允许访问 `/api/auth/me`、`/api/auth/password`、`/api/auth/logout`。

**首次设置**（替代“随机密码打印到日志”）：首次启动且没有管理员时，frp-auth 生成一个一次性**设置码**（8 位，打印到日志一次，安装脚本会直接显示），有效期 24 小时。打开面板会进入设置向导，输入设置码 + 新的管理员用户名和密码即完成。设置码防止有人赶在你之前打开面板抢先设置。接口：`GET /api/setup/status`、`POST /api/setup`（每 IP 每分钟最多 5 次）。

统一响应格式：

```json
{ "code": 0, "msg": "ok", "data": {} }
```

`code` 非 0 表示业务错误，HTTP 状态码同时对应设置（400 / 401 / 403 / 404 / 409 / 500）。列表接口支持 `page`、`page_size`（默认 20，最大 100），返回 `{ "items": [], "total": 0 }`。

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| POST | /api/auth/login | 管理员登录，失败每 IP 每分钟最多 5 次 |
| POST | /api/auth/logout | 退出登录 |
| GET | /api/auth/me | 当前管理员信息 |
| PUT | /api/auth/password | 修改密码，需提供旧密码 |
| GET | /api/dashboard/summary | 总用户数、在线用户数、在线代理数、今日与本月流量、近 7 天每日流量 |
| GET | /api/server/info | 转发 frps 的 `/api/serverinfo`（版本、连接数等） |
| GET | /api/users | 用户列表，支持 `q`（用户名或显示名）和 `status` 筛选，每项附带本月流量与在线代理数 |
| POST | /api/users | 创建用户，服务端生成 token，**响应中返回一次明文 token** |
| GET | /api/users/:id | 用户详情 |
| PUT | /api/users/:id | 修改用户（不含 token） |
| DELETE | /api/users/:id | 删除用户，级联删除域名，流量记录保留 |
| POST | /api/users/:id/enable | 启用 |
| POST | /api/users/:id/disable | 禁用，立即刷新缓存 |
| POST | /api/users/:id/reset-token | 重置 token，返回新的明文 token |
| GET | /api/users/:id/domains | 域名列表 |
| POST | /api/users/:id/domains | 添加域名 `{kind, value}`，与其他用户冲突时返回 409 |
| DELETE | /api/users/:id/domains/:domainId | 删除域名 |
| GET | /api/users/:id/frpc.toml | 下载该用户的 frpc 配置，可选参数 `?example=ssh,web` 附带示例代理 |
| GET | /api/proxies | 代理列表，筛选条件 `user_id`、`online`、`type` |
| GET | /api/traffic | 流量查询：`user_id`、`proxy_name`、`from`、`to`、`group=day\|month` |
| GET | /api/logs | 审计日志：`user_id`、`action`、`from`、`to` |
| GET | /api/settings | 读取公共设置（服务器地址、子域名后缀等，只读，来自配置文件） |
| POST | /api/users/:id/install-links | 生成一次性安装链接 `{platform}`（M3） |
| GET | /i/:code | 家人执行的安装脚本 / Windows 安装包下载，无需登录，凭一次性下载码（M3） |
| GET | /caddy/ask | Caddy 按需签证书前询问：域名是否已分配给某用户（M3，只接受回环来源） |
| GET | /caddy/auth | Caddy `forward_auth`：按 Host 检查所属用户状态和访问者 IP（M3，只接受回环来源） |

`/caddy/*` 和 `/i/*` 不在 `/api` 下，不需要管理员登录态。

创建 / 修改用户的请求体：

```json
{
  "username": "mom",
  "display_name": "妈妈",
  "status": "active",
  "expire_at": null,
  "port_min": 10100,
  "port_max": 10199,
  "max_proxies": 10,
  "allowed_types": ["tcp", "http", "https"],
  "bandwidth_limit": "2MB",
  "monthly_quota_bytes": 107374182400,
  "allowed_visitor_cidrs": [],
  "note": ""
}
```

校验规则：

- `port_min ≤ port_max`，且整个端口段必须落在配置文件 `frps.allow_ports` 范围内。
- 端口段不能与其他用户重叠，否则返回 409，并指出冲突的用户。
- 创建时如果没传端口段，自动分配下一个空闲的 100 个端口。
- `username` 创建后不可修改，因为它已写进对方的 frpc 配置和代理名中。
- `display_name`、`note` 不得包含换行等控制字符，长度 ≤ 64 / 500（防止注入生成的 frpc.toml）。
- 自定义域名需符合域名格式，且不得落在 `subdomain_host` 之下（见 4.3）。

## 7. Web 前端页面

前端是一个单页应用，只给管理员使用，共 8 个页面。界面为中文，支持浅色 / 深色主题，宽度 375px 的手机上也要能正常操作。

| 页面 | 路由 | 主要内容 |
| --- | --- | --- |
| 登录 | /login | 用户名、密码 |
| 概览 | / | 统计卡片（用户数、在线用户、在线代理、今日 / 本月流量），近 7 天流量折线图，本月各用户用量排行，frps 版本与运行状态 |
| 用户列表 | /users | 表格：显示名、用户名、状态、端口段、在线代理数、本月流量和配额进度条、到期时间、操作（编辑 / 启用或禁用 / 下载配置）；右上角“新建用户” |
| 新建 / 编辑用户 | /users/new、/users/:id/edit | 表单字段同 API 请求体；端口段留空则自动分配；配额用 GB 输入，带宽用下拉选择 KB/MB |
| 用户详情 | /users/:id | 分 5 个标签页：基本信息、域名、代理（该用户的在线 / 历史代理）、流量（按日柱状图，可切换按代理分组）、客户端配置 |
| 代理 | /proxies | 全部代理：所属用户、名称、类型、远程端口或域名、在线状态、今日流量 |
| 审计日志 | /logs | 按用户、动作、时间筛选，拒绝类记录用红色标签突出 |
| 设置 | /settings | 修改管理员密码；只读显示服务器地址、子域名后缀、端口总范围 |

“客户端配置”标签页是给家人使用时最常用的功能，要做得顺手：

- 代码框展示完整的 `frpc.toml`，提供“复制”和“下载”两个按钮。
- 勾选示例代理模板：SSH（tcp 22）、远程桌面（tcp 3389）、Web 服务（http，使用该用户的第一个子域名）、NAS（tcp 5000），端口自动从该用户的端口段中依次取用。
- 下方列出 Windows / macOS / Linux 的 frpc 启动命令，以及 frp 官方下载页链接。
- **一键安装**（M3）：Linux / 树莓派 / macOS 显示一条可复制的命令（自动下载对应版本 frpc、写入配置、注册开机自启）；Windows 提供压缩包（frpc.exe + frpc.toml + 安装.bat，双击注册为后台服务）；NAS 给出 Docker 命令。命令里是一次性下载码（24 小时、用一次即失效），不含 token。
- “重置 token”按钮必须二次确认，并提示“旧配置将立即失效”。

创建用户成功后，直接跳转到该用户的“客户端配置”标签页。

## 8. 流量统计与定时任务

插件拿不到流量数据，所以 frp-auth 每 60 秒从 frps 的 Dashboard API 拉取一次，按增量累加到 traffic\_daily。

### 8.1 数据来源

- 在 frps 中开启 `webServer`，只监听 `127.0.0.1`，并设置 Basic Auth。
- 对每种代理类型调用 `GET /api/proxy/{tcp|udp|http|https|tcpmux|stcp|sudp|xtcp}`，响应 `{"proxies":[...]}`，每个代理带有 `name`、`user`、`todayTrafficIn`、`todayTrafficOut`、`curConns`、`status`（`online`/`offline`）等字段。v0.72.0 中路由在 `server/api_router.go`，结构体在 `server/http/model/types.go`（原文写的 `server/dashboard_api.go` 已不存在）。
- 归属用户优先用响应中的 `user` 字段；没有时取代理名第一个 `.` 之前的部分。
- frps 必须与 frp-auth 使用**相同时区**（容器设置 `TZ`），因为 `todayTraffic*` 按 frps 进程的本地日期归零。frp-auth 启动时对比两者时区（serverinfo 无此字段时跳过）并在不一致时告警。
- http 代理的流量在连接**关闭时**才计入，长连接的流量会延后统计，属于可接受误差。

### 8.2 增量算法

`todayTraffic*` 是 frps 内存中的当日累计值，会在跨天和 frps 重启时归零，所以不能直接保存，要算增量：

```text
对每个代理 p，当前读数 cur，游标 last = traffic_cursor[p]：
  没有游标      → delta = cur
  cur < last    → delta = cur        （frps 跨天归零或重启归零）
  否则          → delta = cur - last
traffic_daily[p, 今天] += delta      （“今天”按配置 timezone，只决定记到哪一天）
traffic_cursor[p] = { last = cur, last_date = 今天 }
```

**修正说明**：原算法在“日期已变”时直接取 `delta = cur`。若 frps 与 frp-auth 时区不同（例如 frps 容器是 UTC、frp-auth 是上海），frp-auth 在 0 点认为跨天而 frps 计数尚未归零，会把当天已计的流量再加一遍。修正后**是否归零只看读数是否变小**，日期不参与增量计算。

已知不足：若 frps 重启后、下一次采集前新流量就已超过 `last`，这部分会少计；60 秒采集周期下可忽略。可接受的误差：跨天前最后不到 60 秒的流量可能会记到第二天。每轮的所有写入放在同一个数据库事务中。

### 8.3 同步处理

每轮拉取结束后：

1. 用 Dashboard API 的 `status` 校准 proxies 表的 `online` 字段，修正因 frps 重启等原因漏掉的 CloseProxy。
2. 重新计算每个用户的本月用量（入 + 出），超配额时在缓存中设置 `over_quota = true`，并写一条审计日志 `quota_exceeded`（每用户每月只写一次）。
3. frps 不可达时记录 warn 日志，跳过本轮，不影响插件接口。

### 8.4 定时任务清单

| 任务 | 频率 | 作用 |
| --- | --- | --- |
| 流量采集 | 每 60 秒（可配置） | 见 8.1–8.3 |
| 缓存刷新 | 每 10 秒 | 从数据库重载用户状态 |
| 到期检查 | 每 1 分钟 | `expire_at` 已过的用户在缓存中标为过期，并写审计日志 |
| 日志清理 | 每天 03:00 | 删除 90 天前的审计日志；traffic\_daily 保留 2 年 |
| 数据库备份 | 每天 04:00 | `VACUUM INTO` 生成备份文件，保留最近 7 份 |

所有按日期切分的逻辑使用配置文件中的 `timezone`（默认 `Asia/Shanghai`）。

> v1.2 补充（M3）：数据库备份任务随 `frpauth backup / restore` 放到 M4；清理任务同时删除过期 7 天以上的安装链接（DECISIONS 第 40 条）。

原“月初重置”任务已删除：本月用量每轮都从 traffic\_daily 按当月重新计算，月初自然归零，`over_quota` 随之清除；单独的重置任务反而可能与统计任务冲突。

## 9. 配置文件

需要三份配置：frp-auth 自己的配置、frps 配置、为每个用户生成的 frpc 配置模板。前两份放在 `deploy/` 下作为示例，第三份内嵌在 `internal/frpcgen` 中。

### 9.1 frp-auth.toml

```toml
timezone = "Asia/Shanghai"

[server]
plugin_listen = "127.0.0.1:7200"   # 只给 frps 调用，必须是回环地址
admin_listen  = "127.0.0.1:7300"   # 管理面板，由 Caddy 反向代理对外提供 HTTPS

[database]
path = "./data/frp-auth.db"
backup_dir = "./data/backup"

[security]
secret_key = ""          # 32 字节随机值的 base64；为空时启动报错。用 HKDF 派生出 JWT 签名密钥和 token 加密密钥两把子密钥，互不复用
                         # 首次启动且没有管理员时生成一次性设置码（见第 6 节），不再打印随机密码

[frps]
public_addr    = "frp.example.com"   # 写入用户 frpc 配置的 serverAddr
bind_port      = 7000
global_token   = ""                   # 与 frps.toml 的 auth.token 一致
subdomain_host = "home.example.com"
allow_ports    = "10000-19999"        # 与 frps.toml 的 allowPorts 一致
default_port_block = 100              # 新用户自动分配的端口数
tls = true

[frps.dashboard]
url      = "http://127.0.0.1:7500"
user     = "admin"
password = ""

[stats]
poll_interval = "60s"

[cache]
refresh_interval = "10s"
```

所有配置项都可以用环境变量覆盖，命名规则是 `FRP_AUTH_` 加大写路径，例如 `FRP_AUTH_SECURITY_SECRET_KEY`，方便 Docker 部署。

### 9.2 frps.toml

```toml
bindPort = 7000
vhostHTTPPort = 8080                 # 由 Caddy 在 443 前置；不开 vhostHTTPSPort
subDomainHost = "home.example.com"
detailedErrorsToClient = true        # 让家人在 frpc 日志里看到拒绝原因

auth.method = "token"
auth.token = "与 global_token 相同"

transport.tls.force = true
transport.heartbeatTimeout = 90      # 必须显式设置：tcpMux 默认开启时该值默认 -1（关闭），见 5.5
allowPorts = [{ start = 10000, end = 19999 }]

webServer.addr = "127.0.0.1"
webServer.port = 7500
webServer.user = "admin"
webServer.password = "与 dashboard.password 相同"

[[httpPlugins]]
name = "frp-auth"
addr = "127.0.0.1:7200"
path = "/handler"
ops = ["Login", "NewProxy", "CloseProxy", "Ping", "NewWorkConn", "NewUserConn"]
```

frps 进程（容器）的时区必须与 frp-auth 的 `timezone` 一致（`TZ=Asia/Shanghai`），见 8.1。

### 9.3 frpc.toml 模板（Go text/template）

```toml
# {{.DisplayName}} 的 frp 客户端配置，生成于 {{.GeneratedAt}}
# 可用端口：{{.PortMin}}-{{.PortMax}}
# 可用子域名：{{range .Subdomains}}{{.}}.{{$.SubdomainHost}} {{end}}

serverAddr = "{{.ServerAddr}}"
serverPort = {{.ServerPort}}
user = "{{.Username}}"

auth.method = "token"
auth.token = "{{.GlobalToken}}"
metadatas.token = "{{.UserToken}}"

transport.tls.enable = {{.TLS}}
transport.heartbeatInterval = 30
transport.heartbeatTimeout = 90

{{range .Examples}}
[[proxies]]
name = "{{.Name}}"
type = "{{.Type}}"
localIP = "127.0.0.1"
localPort = {{.LocalPort}}
{{if .RemotePort}}remotePort = {{.RemotePort}}{{end}}
{{if .Subdomain}}subdomain = "{{.Subdomain}}"{{end}}
{{end}}
```

生成的配置必须用对应版本的 `frpc verify -c frpc.toml` 校验通过，并把这一步加入集成测试。

模板中所有字符串值用 TOML 字符串转义后再写入（不直接拼接），注释行中的变量去掉换行和控制字符，防止 `display_name` 等字段注入额外配置项。

## 10. 安全要求

以下每一条都是验收项，不是建议。

1. **插件端口只监听回环地址**；`plugin_listen` 配置成非回环地址时程序启动失败，`/handler` 同时校验请求来源 IP。
2. **插件出错一律拒绝**：数据库或缓存异常时返回 reject，不能放行。
3. **用户 token**：用 `crypto/rand` 生成 32 字节随机数，编码为 base62；数据库只存 SHA-256 和 AES-GCM 密文；比较时使用 `subtle.ConstantTimeCompare`。
4. **管理员密码**：bcrypt；首次启动生成的随机密码只打印一次，并强制首次登录后修改；提供命令行 `frp-auth admin reset-password` 重置。
5. **登录限流**：管理员登录同一 IP 每分钟最多 5 次失败；插件 Login 同一来源 IP 每分钟超过 10 次失败就拒绝 5 分钟。
6. **Cookie**：HttpOnly、Secure（通过 HTTPS 访问时）、SameSite=Strict；修改类接口另外校验 `Origin` 请求头。
7. **日志脱敏**：任何日志和审计记录中都不出现 token、密码、`secret_key`。
8. **传输加密**：frps 开启 `transport.tls.force`；管理面板只通过 Caddy 提供的 HTTPS 访问；frps Dashboard 不对外暴露。
9. **安全响应头**：`Content-Security-Policy`、`X-Frame-Options: DENY`、`X-Content-Type-Options: nosniff`。
10. **输入校验**：所有 API 入参在服务端校验，包括用户名正则、域名格式、CIDR 格式和端口范围；数据库访问全部使用参数化查询。
11. **文件权限**：数据库文件和配置文件权限为 600，程序以非 root 用户运行。
12. **密钥分离**：JWT 签名密钥和 token 加密密钥由 `secret_key` 经 HKDF 派生，不直接复用。
13. **会话失效**：改密码后旧 JWT 立即失效（`pwd_version`）；首次设置使用一次性设置码。
14. **配置防注入**：生成 frpc.toml 时对所有值做 TOML 转义，并用 `frpc verify` 校验。
15. **跨用户隔离**：自定义域名不得落在 `subdomain_host` 之下；stcp/sudp/xtcp 的 `allow_users` 只能是自己；负载均衡 `group` 自动加用户名前缀。
16. **改写保留未知字段**：插件改写在原始 JSON 上打补丁，并有测试覆盖。

## 11. 部署方案

交付形式是**完整套装**：一份 docker-compose 拉起写死版本的官方 frps、frp-auth 和 Caddy 三个容器，都使用 `network_mode: host`，这样回环地址可以互通。配置由安装脚本生成并相互匹配。也提供 systemd 方式（`install.sh --systemd`）作为备选，以及“接入已有 frps”的手工核对清单（README）。

### 11.1 服务器要求与开放端口

- 1 核 512MB 的 Linux VPS 即可，需要公网 IP。
- DNS 只需两条：`frp.example.com`（管理面板 `panel.example.com` 可同样指过来）指向服务器；`*.home.example.com` 泛解析到服务器。

| 端口 | 协议 | 用途 | 是否对公网开放 |
| --- | --- | --- | --- |
| 7000 | TCP | frpc 连接 frps | 是 |
| 80 / 443 | TCP | Caddy：管理面板 + HTTP 类代理转发 | 是 |
| 10000–19999 | TCP + UDP | 家人的 tcp / udp 代理 | 是 |
| 7200 | TCP | frp-auth 插件接口 | 否，只监听回环 |
| 7300 | TCP | frp-auth 管理面板 | 否，由 Caddy 代理 |
| 7500 | TCP | frps Dashboard | 否，只监听回环 |
| 8080 | TCP | frps vhost HTTP | 否，由 Caddy 代理 |

### 11.2 Caddyfile 示例（按需证书，无需 DNS 插件）

```text
{
    on_demand_tls {
        ask http://127.0.0.1:7300/caddy/ask   # frp-auth 回答该域名是否已分配
    }
}

panel.example.com {
    reverse_proxy 127.0.0.1:7300
}

https:// {
    tls {
        on_demand
    }
    forward_auth 127.0.0.1:7300 {
        uri /caddy/auth                       # 检查所属用户状态与访问者 IP（补 http 不触发 NewUserConn 的缺口）
    }
    reverse_proxy 127.0.0.1:8080
}
```

用按需证书替代泛域名证书：访问到某个子域名或自定义域名时，Caddy 才用普通 HTTP 验证为它单独签证书，**不需要 DNS 插件和 DNS API 密钥，官方 Caddy 镜像即可**。`ask` 接口保证只给已分配的域名签证书。家人的 Web 服务统一用 `type = "http"`，默认不开放 `https` 类型。

### 11.3 docker-compose.yml 要点

- frps 使用官方镜像或官方二进制，版本号写死在 `.env` 的 `FRPS_VERSION`，不要用 `latest`。
- frps 与 frp-auth 设置相同的 `TZ`。
- frp-auth 的 `data/` 目录挂载为卷；密钥通过 `.env` 文件注入。
- frps 设置 `depends_on: frp-auth`；frp-auth 提供 `/healthz` 接口供健康检查使用。
- 三个服务都设置 `restart: unless-stopped`。

### 11.4 Dockerfile 与构建

- 多阶段构建：Node 阶段构建前端 → Go 阶段 `CGO_ENABLED=0` 编译并 embed 前端 → `gcr.io/distroless/static` 作为运行镜像，以非 root 用户运行。
- Makefile 提供 `make web`、`make build`、`make test`、`make it`（集成测试）、`make release`（交叉编译 linux/amd64、linux/arm64）。

### 11.5 一键安装（install.sh）

```bash
curl -fsSL https://<仓库>/install.sh | bash      # 也可先下载、阅读后再执行
```

脚本步骤：

1. 检查系统、架构、内存、端口占用；没有 Docker 时询问是否自动安装。
2. 问三个问题：主域名（自动推导 `frp.`、`panel.`、`*.home.`，可改）、证书邮箱、端口范围（回车默认 `10000-19999`）。
3. 检查 DNS 是否解析到本机，缺哪条记录就提示哪条，等配好后继续。
4. 随机生成全局 token、`secret_key`、Dashboard 密码；生成全部配置、`.env`、docker-compose，权限 600。
5. 启动三个容器，等待健康检查通过。
6. 提示需放行的端口；ufw / firewalld 可选择自动配置，云安全组列出端口由用户放行。
7. 显示管理面板地址和一次性设置码。

> v1.3 补充（M4）：`install.sh --systemd` 只显示手工步骤，systemd unit 放在 `deploy/systemd/`（DECISIONS 第 50 条）；DNS 未生效时 `--yes` 模式只告警继续；全部配置集中在 `.env`（第 44 条）。

> v1.4 补充（M5）：`--region cn --mirror <镜像站>` 时所有文件从镜像站下载并按 SHA256SUMS 校验，Docker 镜像用离线包导入；`--mode ip` 用 IP + 端口访问面板（自签证书、公钥固定），只提供 tcp / udp；家人设备的 frpc 缓存在服务器上由面板提供下载（DECISIONS 第 58-62 条）。

### 11.6 日常管理命令 frpauth

安装时放入系统：`frpauth status | logs | upgrade | backup | restore | reset-password | uninstall`。`upgrade` 失败自动回退；`uninstall` 默认保留数据。

> v1.3 补充（M4）：另有 `setup-code`、`cli`（执行任意 frp-auth 子命令）、`start | stop | restart`。`backup` 生成的完整备份包含 `.env`（密钥），`restore` 同时接受完整备份与每日自动备份的 `.db`。升级回退会同时恢复数据库（DECISIONS 第 45、46 条）。

### 11.7 frps 升级

- 版本写死在 `.env`；升级 = 改版本号 + `docker compose pull && docker compose up -d`，回退 = 改回去。frps 重启时 frpc 自动重连，流量统计不丢不重。
- 仓库中的 GitHub Actions 定时任务每周检查 frp 新版本，自动用新版本跑 `make it`，并开 PR 报告结果。
- frp-auth 内置“已测试 frps 版本列表”，启动时通过 `/api/serverinfo` 检查，不在列表内时日志和概览页告警，不阻止运行。
- 原则：frps 版本 ≥ frpc 版本即可，家人一般无需跟着升级。

### 11.8 首次上线步骤

1. 买 VPS，配两条 DNS 记录。
2. 执行 install.sh，回答三个问题。
3. 打开面板，输入设置码，设置管理员密码，给每位家人创建用户。
4. 把一键安装命令（或 Windows 安装包）发给家人。

## 12. 开发里程碑与验收标准

分 4 个里程碑交付，每个里程碑单独可运行、可验收。前 3 个完成后就可以正式给家人使用。

### M1 插件核心（无界面）

范围：配置加载、数据库与迁移、用户缓存、`/handler` 及全部 6 个 op、命令行 `frp-auth user add|list|enable|disable|reset-token|domain`、frpc 配置生成（命令行输出）。

- [ ] 正确的用户名 + token 能登录；token 错误、用户已禁用、用户已过期时登录被拒，且 frpc 日志中能看到拒绝原因。
- [ ] 端口段外的 `remotePort`、不属于该用户的子域名、未授权的代理类型、超出 `max_proxies` 时均被拒。
- [ ] `remotePort = 0` 时自动分配到该用户端口段内的端口。
- [ ] 禁用用户后 10 秒内，该用户 tcp 代理的新访问连接被拒绝（http 见 5.7.1，M3 补齐）。
- [ ] 禁用用户后，该用户的 frpc 因心跳被拒而下线，且重连被拒。
- [ ] 改写响应保留请求中的未知字段（单元测试）。
- [ ] stcp 的 `allow_users = ["*"]`、落在 `subdomain_host` 之下的自定义域名被拒；`group` 被加上用户名前缀。
- [ ] `internal/policy` 单元测试覆盖率 ≥ 90%。
- [ ] docker compose 集成测试：真实 frps + 2 个 frpc（不同用户）跑通以上场景，并确认代理名前缀的实际行为；集成测试可通过变量指定 frps / frpc 版本。
- [ ] 生成的 frpc.toml 通过 `frpc verify`。

### M2 管理后台

范围：管理员鉴权、第 6 节中除流量和概览外的全部 API、前端登录 / 用户 / 用户详情 / 代理 / 审计日志 / 设置页、前端打包进二进制。

- [ ] 首次启动生成设置码，通过网页设置向导创建管理员；改密码后旧会话失效。
- [ ] 启动时检查 frps 版本，不在已测试列表时概览页告警。
- [ ] 在界面上完成：创建用户 → 复制配置 → frpc 启动成功 → 代理列表中显示在线，全程不超过 2 分钟。
- [ ] 端口段重叠、域名冲突时返回 409，前端给出友好提示。
- [ ] 重置 token 后，旧配置无法登录。
- [ ] API 有集成测试，覆盖未登录访问返回 401。

### M3 统计与限制

范围：第 8 节全部内容、概览页、用户流量图表、带宽限制改写、访问者 IP 白名单、月流量配额、Caddy `/caddy/ask` 与 `/caddy/auth`、家人端一键安装与一次性链接。

- [ ] 用 `iperf3` 或下载大文件的方式验证，统计到的流量与实际流量误差小于 5%。
- [ ] 重启 frps 后，当天的流量统计不丢失、不重复累加；frps 与 frp-auth 时区不同时跨天不重复计数（单元测试）。
- [ ] 超出配额后，新访问连接和新登录被拒；次月 1 日自动恢复。
- [ ] 设置了带宽限制的代理，实测速度不超过上限的 110%。
- [ ] 白名单之外的 IP 访问被拒（tcp 经 NewUserConn，http 经 Caddy forward_auth）。
- [ ] 禁用用户后，其 http 子域名的新请求立即被拒。
- [ ] 一次性安装链接用过一次或过期后失效。

### M4 部署与文档（可选：自助门户）

范围：Dockerfile、docker-compose、systemd 文件、Caddyfile、数据库备份任务、`install.sh`、`frpauth` 管理命令、frp 新版本检测的 GitHub Actions、中文 README（含“三步上线”“升级与回退”“接入已有 frps”）。可选功能：家庭成员用自己的用户名 + token 登录一个只读门户，查看自己的配置和流量。

- [ ] 全新 VPS、DNS 已生效的情况下，执行 install.sh 后 10 分钟内完成上线。
- [ ] `make release` 产出 linux/amd64 和 linux/arm64 两个二进制文件。
- [ ] 备份文件可以正常恢复；`frpauth upgrade` 失败能自动回退。

### M5 大陆服务器与 IP 模式（v1.4 新增）

范围：大陆服务器不访问 GitHub / Docker Hub 也能安装、升级；没有备案域名时用 IP + 端口；家人设备不访问 GitHub 也能一键安装 frpc。

- [ ] `--region cn --mirror` 安装全程只访问镜像站；镜像内容与 SHA256SUMS 不符时停止安装。
- [ ] `--mode ip` 安装后面板在 `https://<IP>:8443` 可用，80 / 443 不被占用；家人端安装命令校验证书公钥。
- [ ] IP 模式下 http 代理被拒绝并提示改用 tcp；tcp 代理正常。

## 13. 给 Claude Code 的开发指令

把本文档导出为 Markdown，放到仓库根目录的 `docs/SPEC.md`，再把下面这段发给 Claude Code。建议每次只让它做一个里程碑，验收通过后再继续下一个。

```markdown
你要开发 frp-auth：一个 frp 服务端插件 + 管理面板，实现多用户。
完整需求在 docs/SPEC.md，开始前先完整阅读。

硬性要求：
1. 不修改、不 fork frp。先确定当前 frp 最新稳定版，写进 README；
   从该版本源码的 pkg/plugin/server/types.go、pkg/msg/msg.go、
   server/api_router.go、server/http/model/types.go 核对插件协议和 Dashboard API 的字段名，
   发现与 SPEC 不一致时以源码为准，并在 docs/DEVIATIONS.md 记录差异。
2. 按里程碑开发，这次只做：M1（或我指定的里程碑）。
   完成后逐条对照 SPEC 第 12 节的验收清单自测，并报告每条的结果。
3. 校验逻辑全部放在 internal/policy，写成纯函数，用表驱动测试。
4. 集成测试用 docker compose 启动真实的 frps 和 frpc（版本写死），
   用 make it 一条命令运行。
5. 安全要求（SPEC 第 10 节）是验收项，不得省略。
6. 代码注释和提交信息用中文；每完成一个小模块就提交一次。
7. 遇到 SPEC 没写清楚的地方，选最简单安全的实现，并记录在 docs/DECISIONS.md。
8. 完成后更新 README：本地运行方法、测试方法、已完成 / 未完成的功能。
```

你在验收时可以重点问 Claude Code 三件事（v0.72.0 源码已给出初步答案，集成测试最终确认）：

- 代理名前缀的实际行为是什么（第 5.3 节）：frpc 发送前已加 `用户名.` 前缀。
- 带宽改写在所用版本中是否生效（第 5.3 节第 8 步）：字段存在，作用于单个代理。
- tcpMux 开启时 Ping 是否仍会触发（第 5.5 节）：默认不触发，frpc 需显式设心跳间隔，frps 需显式设心跳超时。

## 参考资料

- [frp 官方 Server Plugin 文档（中文）](https://gofrp.org/zh-cn/docs/features/common/server-plugin/)
- [frp 仓库中的 server\_plugin.md](https://github.com/fatedier/frp/blob/dev/doc/server_plugin.md)
- [fp-multiuser：官方多用户插件，最简参考实现](https://pkg.go.dev/github.com/gofrp/fp-multiuser)
- [frps-panel：带面板的多用户插件，已归档，可参考](https://github.com/yhl452493373/frps-panel)
- [frp-panel（VaalaCat）：功能完整的第三方管理面板](https://github.com/VaalaCat/frp-panel)
