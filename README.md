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
| M3 统计与限制 | 未开始 |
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

- 管理员账号：首次启动在日志中打印一次性**设置码**（24 小时有效），打开面板进入设置向导创建管理员；登录失败限流（每用户名+IP 每分钟 5 次）；改密码后其他会话立即失效（JWT 带 `pwd_version`）
- `frp-auth admin reset-password [管理员名]`：命令行重置为临时密码，登录后强制修改
- REST API（SPEC 第 6 节，流量与概览统计除外）：用户增删改查、启用/禁用、重置 token、域名、frpc.toml 下载、代理列表、审计日志、服务器信息与设置；端口段/域名冲突返回 409 并指出冲突用户
- 安全：会话 Cookie `HttpOnly` + `SameSite=Strict`（HTTPS 下 `Secure`）、写操作校验 `Origin`、CSP / `X-Frame-Options` 等安全响应头
- Web 前端（Vue 3 + Element Plus，`go:embed` 打进二进制）：设置向导、登录、概览、用户列表 / 新建 / 编辑 / 详情（基本信息、域名、代理、客户端配置）、代理、审计日志、设置；支持深色模式与手机布局
- **重置 token 会断开旧会话**：插件在 Ping / NewWorkConn / NewProxy / NewUserConn 中核对登录时的 token，重置后新访问连接立即被拒，旧客户端在下一次心跳（约 30 秒）被踢下线
- 启动时与概览页检查 frps 版本，不在已测试列表中时告警

### 尚未包含（按计划在后续里程碑）

- 流量统计、月配额实际生效、Dashboard 在线状态校准（M3；配额检查逻辑已就位，目前 over_quota 恒为 false）
- http 代理的禁用 / IP 白名单即时生效：frps 对 http 不触发 NewUserConn，需 M3 的 Caddy `forward_auth`。M1 中禁用用户后，其 http 服务在客户端被踢下线（约 30 秒）后才不可访问
- 安装脚本、Docker 部署文件、备份（M4）

## 已知限制

- 带宽上限作用于**每个代理**，不是每个用户
- xtcp 为 P2P 直连，无法统计、限速或切断，默认不开放
- 禁用 / 到期只阻止新连接；已建立的长连接与 udp 在客户端被踢下线后才断开（正常 frpc 约 30 秒，篡改过的 frpc 约 90 秒）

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

集成测试：用 docker compose 启动真实 frps + frp-auth + 多个 frpc，逐条验证 M1 与 M2 验收项（M2 部分通过管理 API 创建用户、下载配置、启动 frpc、重置 token 等）。需要 Docker；可用 `FRP_VERSION=v0.xx.x` 指定其他 frp 版本：

```bash
make it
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
internal/frpsapi/    frps Dashboard API 客户端（版本检查）
web/                 前端（Vue 3 + Vite），构建产物 web/dist 由 go:embed 内嵌
deploy/              配置示例
test/integration/    docker compose 集成测试
```
