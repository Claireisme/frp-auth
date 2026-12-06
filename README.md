# frp-auth

给官方 frp 加上多用户、权限隔离与管理面板的独立服务。通过 frps 官方的 Server Plugin（HTTP 插件）机制工作，**不修改 frp 源码**，frp 升级只需替换官方二进制。目标场景：一台 frps 服务器供家人共用。

- 需求文档：[docs/SPEC.md](docs/SPEC.md)
- 与原需求的差异（以 frp 源码为准）：[docs/DEVIATIONS.md](docs/DEVIATIONS.md)
- 实现决策记录：[docs/DECISIONS.md](docs/DECISIONS.md)

## 适配的 frp 版本

**frp v0.72.0**（2026-11-05 发布，开发时的最新稳定版）。插件协议与 Dashboard API 字段已对照该版本源码核对；集成测试使用 `fatedier/frps:v0.72.0` 与 `fatedier/frpc:v0.72.0`。

## 当前进度

| 里程碑 | 状态 |
| --- | --- |
| M1 插件核心（无界面） | ✅ 已完成 |
| M2 管理后台 | ✅ 已完成 |
| M3 统计与限制 | ✅ 已完成 |
| M4 部署与文档 | 未开始 |

### M1 已完成

- 配置加载（TOML + `FRP_AUTH_` 环境变量覆盖），`plugin_listen` 非回环地址时拒绝启动
- SQLite（WAL）与版本化迁移，SPEC 第 4 节的全部 8 张表
- 用户状态内存缓存；命令行修改约 1 秒内生效（`data_version` 检测），另有 10 秒兜底刷新
- 插件接口 `/handler` 的 6 个 op：Login、NewProxy、CloseProxy、Ping、NewWorkConn、NewUserConn
  - 改写在原始 JSON 上打补丁，保留 frps 新增的未知字段
  - 150ms 处理时限，内部错误一律拒绝；只接受回环来源
  - 登录失败限流：用户名+IP 每分钟 10 次、单 IP 每分钟 60 次，超出封禁 5 分钟
- 规则：端口段、`remotePort = 0` 自动分配、子域名/自定义域名归属、代理类型、最大代理数、单代理服务端限速、stcp `allowUsers` 只能是自己、负载均衡分组加用户名前缀、访问者 IP 白名单、禁用/到期
- 命令行用户管理与 frpc.toml 生成（TOML 转义防注入，可通过 `frpc verify`）
- 审计日志（不含 token）

### M2 已完成

- 管理员账号：首次启动在日志中打印一次性**设置码**（24 小时有效），打开面板进入设置向导创建管理员；登录失败限流（每 IP 每分钟 5 次）；改密码后其他会话立即失效（JWT 带 `pwd_version`）
- `frp-auth admin reset-password [管理员名]`：命令行重置为临时密码，登录后强制修改
- REST API（SPEC 第 6 节，流量与概览统计除外）：用户增删改查、启用/禁用、重置 token、域名、frpc.toml 下载、代理列表、审计日志、服务器信息与设置；端口段/域名冲突返回 409 并指出冲突用户
- 安全：会话 Cookie `HttpOnly` + `SameSite=Strict`（HTTPS 下 `Secure`）、写操作校验 `Origin`、CSP / `X-Frame-Options` 等安全响应头
- Web 前端（Vue 3 + Element Plus，`go:embed` 打进二进制）：设置向导、登录、概览、用户列表 / 新建 / 编辑 / 详情（基本信息、域名、代理、客户端配置）、代理、审计日志、设置；支持深色模式与手机布局
- **重置 token 会断开旧会话**：插件在 Ping / NewWorkConn / NewProxy / NewUserConn 中核对登录时的 token，重置后新访问连接立即被拒，旧客户端在下一次心跳（约 30 秒）被踢下线
- 启动时与概览页检查 frps 版本，不在已测试列表中时告警

### M3 已完成

- **流量统计**：每 60 秒读取 frps Dashboard，按增量累加到每日流量；frps 重启、跨天、frps 与 frp-auth 时区不同都不会重复或丢失计数（实测误差 0.003%）
- **月流量配额**：用量达到配额后新登录、新访问连接被拒，客户端在下一次心跳被踢；次月 1 日自动恢复；在面板调整配额立即生效；每月写一次 `quota_exceeded` 审计
- **在线状态校准**：以 Dashboard 为准修正代理在线状态和内存中的在线集合（frps 重启、漏掉 CloseProxy 时）
- **http 代理即时管控**：配合 Caddy `forward_auth`（`/caddy/auth`），禁用用户、访问者 IP 白名单对 http 子域名和自定义域名立即生效；`/caddy/ask` 只为已分配的域名签发按需证书
- **概览页**：在线人数、今日 / 本月流量、近 7 天流量图、本月用量排行
- **用户流量图**：近 30 天按日 / 近 12 个月按月，可按代理分组，附表格视图
- **一键安装**：在「客户端配置」生成一次性安装链接（24 小时、用一次即失效，链接中不含 token）
  - Linux / 树莓派 / macOS：一条 `curl … | sh` 命令，自动下载 frpc、写配置、注册 systemd / launchd 开机自启
  - Windows：浏览器下载安装包，双击 `install.bat` 注册为开机自动运行的计划任务
  - NAS：一条 `docker run` 命令
- 定时任务：每分钟到期检查（写审计），每天 03:00 清理 90 天前的审计日志与 2 年前的流量

### 尚未包含（M4）

- Docker 部署文件、`install.sh`、`frpauth` 管理命令、数据库每日备份、frp 新版本检测

## 已知限制

- 带宽上限作用于**每个代理**，不是每个用户
- xtcp 为 P2P 直连，无法统计、限速或切断，默认不开放
- 禁用 / 到期 / 超配额只阻止新连接；已建立的长连接与 udp 在客户端被踢下线后才断开（正常 frpc 约 30 秒，篡改过的 frpc 约 90 秒）
- **frps 的 http 端口（默认 8080）必须用防火墙挡住，只让 Caddy 访问**：frps 无法让它单独只监听回环，直连 8080 会绕过 Caddy 的白名单与禁用检查
- 流量每 60 秒采集一次，超配额最多晚约 1 分钟生效；http 代理的流量在连接关闭后才计入
- 限速是令牌桶：开头会瞬间发出 1 秒的额度，之后按上限匀速（下载 8 MiB 平均约为上限的 107%）
- 一键安装需要家人的设备能访问 frp 发布包下载地址（默认 GitHub）；国内网络可在 `[install] download_base` 中换成镜像

## 本地运行

需要 Go 1.22+ 与 Node.js 20+（构建前端）。`make build` 会先执行 `make web`（`npm ci && npm run build`），再把前端打包进二进制。

```bash
make build
```

```bash
cp deploy/frp-auth.toml.example frp-auth.toml && chmod 600 frp-auth.toml
```

编辑 `frp-auth.toml`，至少填写 `security.secret_key`（`openssl rand -base64 32`）、`frps.public_addr`、`frps.global_token`。frps 侧参考 [deploy/frps.toml.example](deploy/frps.toml.example)，注意其中标注“必须”的项。

```bash
./bin/frp-auth serve
```

首次启动时日志中会打印一次性设置码。打开管理面板（默认 `http://127.0.0.1:7300`，生产环境由 Caddy 反向代理并提供 HTTPS），输入设置码并设置管理员密码即可开始创建用户。

忘记管理员密码时，在服务器上执行：

```bash
./bin/frp-auth admin reset-password
```

### 命令行管理用户

```bash
./bin/frp-auth user add mom --display 妈妈 --subdomain mom-nas --types tcp,http
```

会打印一次性 token。之后生成配置发给家人：

```bash
./bin/frp-auth user config mom --example ssh,web > mom-frpc.toml
```

其他命令：`user list`、`user enable|disable <用户名>`、`user reset-token <用户名>`、`user expire <用户名> <YYYY-MM-DD|never>`、`user domain add|rm ...`、`proxy list [用户名]`。完整用法见 `./bin/frp-auth help`。

### 前端开发

```bash
cd web && npm ci && npm run dev
```

开发服务器把 `/api` 代理到 `127.0.0.1:7300`，需同时运行 `frp-auth serve`。

## 测试

单元测试（含竞态检测）：

```bash
make test
```

`internal/policy` 覆盖率：

```bash
make cover
```

集成测试：用 docker compose 启动真实 frps + frp-auth + 多个 frpc，逐条验证 M1–M3 验收项（M2 部分通过管理 API 创建用户、下载配置、启动 frpc、重置 token 等；M3 部分另起 Caddy，实测流量误差、限速、配额、白名单、一次性安装链接与 frps 重启）。需要 Docker；可用 `FRP_VERSION=v0.xx.x` 指定其他 frp 版本，`IT_ARGS` 只跑部分用例：

```bash
make it
make it IT_ARGS="-run TestM3"
```

交叉编译 linux/amd64 与 linux/arm64：

```bash
make release
```

## 目录结构

```text
cmd/frp-auth/        入口与命令行
internal/config/     配置加载
internal/crypto/     token 生成、哈希、HKDF、AES-GCM
internal/model/      数据结构
internal/store/      SQLite 访问、迁移、异步写入
internal/policy/     全部校验规则（纯函数，表驱动测试）
internal/cache/      用户状态与在线代理缓存
internal/ratelimit/  失败次数限流
internal/plugin/     frps 插件接口 /handler
internal/usersvc/    用户管理业务层（命令行与管理 API 共用）
internal/frpcgen/    frpc.toml 渲染
internal/auth/       管理员设置码、登录、JWT 会话
internal/api/        管理后台 REST API 与静态文件
internal/frpsapi/    frps Dashboard API 客户端（版本检查、代理流量）
internal/stats/      流量采集、配额维护、到期检查与定时清理
internal/installer/  一键安装脚本与 Windows 安装包生成
web/                 前端（Vue 3 + Vite），构建产物 web/dist 由 go:embed 内嵌
deploy/              配置示例（frp-auth、frps、Caddyfile）
test/integration/    docker compose 集成测试
```
