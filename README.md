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
| M4 部署与文档 | ✅ 已完成 |
| M5 大陆服务器与 IP 模式 | ✅ 已完成 |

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

### M4 已完成

- 完整套装：官方 frps + frp-auth + Caddy，docker compose 部署，版本全部写死在 `.env`
- `install.sh` 一键安装、`frpauth` 日常管理命令（备份 / 恢复 / 升级自动回退 / 卸载）
- 每天 04:00 自动备份数据库（保留 7 份）；`frp-auth backup / restore / healthcheck` 子命令
- 多架构镜像（linux/amd64、linux/arm64）与 GitHub Release 自动发布；每周检测 frp 新版本并自动测试、开 PR
- 部署端到端测试 `make e2e`：真实执行 install.sh，并验证备份恢复与升级失败回退

### M5 已完成

- 大陆服务器（`--region cn --mirror <镜像站>`）：部署文件、Docker 镜像离线包、frpc 全部从镜像站下载并按 SHA256SUMS 校验，不访问 GitHub / Docker Hub；升级同样走镜像站
- IP 模式（`--mode ip`，适合没有备案域名）：面板用十年期自签证书，监听 `IP:8443`；家人端安装命令按证书公钥指纹校验服务器；只提供 tcp / udp
- 家人设备的 frpc 安装包缓存在服务器上，由面板提供下载，家人设备不需要访问 GitHub

## 三步上线

**准备**：一台 1 核 512MB 的 Linux VPS（amd64 或 arm64，有公网 IP），一个域名。

**第 1 步：配 DNS。** 在域名服务商处添加三条 A 记录，都指向服务器 IP（下面以 `example.com` 为例）：

| 记录 | 用途 |
| --- | --- |
| `frp.example.com` | 家人的 frpc 连接服务器 |
| `panel.example.com` | 管理面板 |
| `*.home.example.com` | 家人的网页服务（如 `nas.home.example.com`） |

**第 2 步：在服务器上以 root 执行安装脚本**，回答三个问题（主域名、证书邮箱、端口范围）：

```bash
curl -fsSL https://github.com/Claireisme/frp-auth/releases/latest/download/install.sh | sh
```

不想逐项回答，可以把参数写在命令里（全部参数见 `sh install.sh --help`）：

```bash
curl -fsSL https://github.com/Claireisme/frp-auth/releases/latest/download/install.sh | sh -s -- --domain example.com --email you@example.com --yes
```

也可以先下载、阅读后再执行：`curl -fsSLO …/install.sh && less install.sh && sh install.sh`。

脚本会：检查系统与端口占用 → 没有 Docker 时询问后自动安装 → 检查 DNS（缺哪条提示哪条）→ 随机生成全局 token、加密密钥、Dashboard 密码 → 写入 `/opt/frp-auth/.env`（权限 600）→ 配置防火墙（ufw / firewalld 询问后自动放行；都没有时安装一个只挡 8080 / 7500 的 iptables 服务）→ 启动三个容器并等待健康检查 → 显示面板地址与一次性设置码。

安装结束后，在**云服务商的安全组**中放行：TCP 7000、80、443，TCP + UDP 端口范围（默认 10000-19999）。**不要放行 8080、7200、7300、7500。**（端口改过时以安装结束时的提示为准，见下文「更改端口」。）

**第 3 步：打开 `https://panel.example.com`**，输入设置码、设置管理员密码，然后给每位家人创建用户，在「客户端配置」里生成一次性安装链接发给他们。

> 设置码找不到了：`frpauth setup-code`。全部参数（非交互安装、自定义子域名等）：`sh install.sh --help`。

### 大陆服务器

大陆服务器访问不了 GitHub、Docker Hub，安装时改从镜像站下载。镜像站是一个同步了本项目 GitHub Release 的网站，目录结构与 Release 相同（`<镜像站>/<版本>/<文件>`），例如 [工具箱网站](https://github.com/Claireisme/toolkit) 的 `/dl/frp`。所有文件都按发布的 `SHA256SUMS` 校验，镜像站无法篡改。

**有备案域名**：与上面三步相同，安装命令加两个参数：

```bash
curl -fsSL https://<镜像站>/frp | sh -s -- --region cn --mirror https://<镜像站>/dl/frp
```

**没有备案域名（IP 模式）**：未备案的域名在大陆服务器上用不了 80 / 443，改用 IP + 端口访问，不需要配 DNS：

```bash
curl -fsSL https://<镜像站>/frp | sh -s -- --region cn --mirror https://<镜像站>/dl/frp --mode ip
```

IP 模式与域名模式的区别：

| | 域名模式 | IP 模式 |
| --- | --- | --- |
| 管理面板 | `https://panel.<域名>`，Let's Encrypt 证书 | `https://<IP>:8443`（`--panel-port` 可改），自签证书 |
| 家人的服务 | tcp / udp 端口，以及 http 子域名 | 只有 tcp / udp 端口 |
| 需放行的端口 | TCP 7000、80、443，端口范围 | TCP 7000、8443，端口范围 |

自签证书的浏览器会提示「不安全」：安装结束时（以及面板「设置」页）显示证书的 SHA-256 指纹，核对一致后继续访问即可。家人的一键安装命令带有 `--pinnedpubkey`，只信任这张证书；Windows 安装包同样按指纹校验。证书有效期十年，重装时沿用（`certs/` 目录），已发出的安装命令不会失效。

装好之后，家人设备从服务器本机下载 frpc（安装时已缓存到 `caddy/srv/frpc/`），不需要访问 GitHub。境外服务器也会缓存，大陆的家人同样受益。

### 更改端口

除 80 / 443（Caddy 申请证书需要）外，所有端口都可以改。安装时用参数指定：

| 参数 | 默认 | 用途 | 公网 |
| --- | --- | --- | --- |
| `--ports` | 10000-19999 | 分给家人的 tcp / udp 端口范围 | 开放 |
| `--bind-port` | 7000 | frpc 连接 frps | 开放 |
| `--vhost-port` | 8080 | frps 网页转发，只给 Caddy 用 | **必须挡住** |
| `--dashboard-port` | 7500 | frps Dashboard | 只监听本机 |
| `--plugin-port` | 7200 | frp-auth 插件接口 | 只监听本机 |
| `--admin-port` | 7300 | frp-auth 管理面板，由 Caddy 转发 | 只监听本机 |

例如 7000 被运营商屏蔽、8080 已被其他程序占用时：`sh install.sh --bind-port 7443 --vhost-port 18080`。脚本会检查端口不重复、不落在家人端口范围内、当前没有被占用，并按实际端口配置防火墙和提示安全组。

安装后要改：编辑 `/opt/frp-auth/.env` 中的 `FRP_BIND_PORT`、`FRP_VHOST_PORT`、`FRP_DASHBOARD_PORT`、`FRP_AUTH_PLUGIN_PORT`、`FRP_AUTH_ADMIN_PORT`，执行 `frpauth restart`，并同步修改防火墙与安全组。**改了 `FRP_BIND_PORT` 后，家人需要重新下载配置**（配置里的 `serverPort` 会随之变化）。旧版安装的 `.env` 中没有这些变量时，使用上表的默认值。

## 日常管理：frpauth

| 命令 | 说明 |
| --- | --- |
| `frpauth status` | 各服务状态、版本、最近的备份 |
| `frpauth logs [frp-auth\|frps\|caddy] [-f]` | 查看日志 |
| `frpauth backup` | 完整备份到 `/opt/frp-auth/backups/`：数据库 + `.env`（含密钥）+ 配置文件，权限 600 |
| `frpauth restore <备份文件>` | 从 `.tar.gz`（完整备份）或 `.db`（每日自动备份）恢复；恢复前自动再备份一次当前数据 |
| `frpauth upgrade` | 升级，见下节 |
| `frpauth reset-password` | 忘记管理员密码时重置（打印临时密码，登录后须修改） |
| `frpauth cli user list` | 执行任意 frp-auth 命令行 |
| `frpauth start \| stop \| restart` | 启停全部服务 |
| `frpauth uninstall [--purge]` | 卸载；默认保留数据，`--purge` 删除全部数据 |

**备份**：数据库每天 04:00 自动备份到 `/opt/frp-auth/data/backup/`（保留 7 份），但它不含密钥。请定期执行 `frpauth backup`，并把生成的文件**复制到服务器以外**的地方保存。`.env` 中的 `FRP_AUTH_SECRET_KEY` 丢失后，已有用户的 token 无法解密，只能逐个重置。

**同一台服务器上放其他网站**：Caddy 会加载 `/opt/frp-auth/caddy/sites/` 下的每个 `.caddy` 文件，静态文件放在 `/opt/frp-auth/caddy/srv/`（容器内路径 `/srv/`）。改完执行 `frpauth restart`。

**本机调整**：需要改端口映射、加资源限制等，写在 `/opt/frp-auth/docker-compose.override.yml`，`frpauth` 会自动加载，升级和备份都不会覆盖它。

## 升级与回退

```bash
frpauth upgrade                     # frp-auth 升级到最新发布版
frpauth upgrade --version v1.2.0    # 升级到指定版本
frpauth upgrade --frps v0.73.0      # 只升级 frps
```

升级过程：先做一次完整备份 → 改 `.env` 中的版本号 → 拉取镜像 → 重启 → 等待最多 120 秒，确认 frp-auth 健康、能读到 frps Dashboard、Caddy 在运行。

**任何一步失败都会自动回退**：恢复原来的 `.env`，并用升级前的备份恢复数据库（新版本可能已经迁移过数据库结构），再用旧版本启动。新版本的数据库带不回旧版本时，旧版本会拒绝启动并提示，不会读坏数据。

手动回退到任意旧版本：`frpauth restore backups/frpauth-backup-<时间>.tar.gz`，它会同时恢复当时的 `.env`（即当时的镜像版本）和数据库。

**frps 新版本**：仓库的 GitHub Actions 每周检查 frp 新版本，用新版本跑完整的集成测试与部署测试，并开 PR 报告结果。测试通过、发布新版 frp-auth 后，`frpauth upgrade` 会一起带上新的 frps。也可以自己先试：`frpauth upgrade --frps v0.xx.x`，不满意时 `frpauth upgrade --frps v0.72.0` 退回。frps 重启时 frpc 自动重连，流量统计不丢不重。frps 不在已测试列表中时，日志和概览页会告警，但不阻止运行。家人的 frpc 一般无需跟着升级（frps 版本 ≥ frpc 即可）。

## 接入已有 frps

已经有在用的 frps、不想换成整套时，可以只部署 frp-auth（二进制或镜像），让现有 frps 调用它。frps 侧逐项核对（参考 [deploy/frps.toml.example](deploy/frps.toml.example)）：

- [ ] frps 版本在已测试列表中（当前 v0.72.0）；较旧版本的插件协议字段可能不同
- [ ] 加上 `[[httpPlugins]]`：`addr = "127.0.0.1:7200"`、`path = "/handler"`，`ops` 包含 `Login`、`NewProxy`、`CloseProxy`、`Ping`、`NewWorkConn`、`NewUserConn` 全部 6 个
- [ ] `transport.heartbeatTimeout = 90`：**必须显式设置**，否则 tcpMux 默认开启时心跳被关闭，禁用的用户踢不下线
- [ ] `detailedErrorsToClient = true`，家人能在 frpc 日志里看到拒绝原因
- [ ] `webServer` 只监听 `127.0.0.1`，设置用户名密码，并与 frp-auth 的 `[frps.dashboard]` 一致
- [ ] `auth.token`、`subDomainHost`、`allowPorts` 与 frp-auth 的 `global_token`、`subdomain_host`、`allow_ports` 一致
- [ ] frps 与 frp-auth 使用相同的时区（`TZ`）
- [ ] frps 与 frp-auth 在同一台机器上（插件地址必须是回环地址，frp-auth 拒绝非回环来源）
- [ ] 有 http 代理时：前面用 Caddy（参考 [deploy/Caddyfile](deploy/Caddyfile)）的 `forward_auth` 与按需证书，并用防火墙挡住 frps 的 `vhostHTTPPort`
- [ ] 已有用户：frp-auth 接管后，frpc 必须带 `metadatas.token`，旧配置会被拒绝；先在面板给每个人建用户、发新配置，再启用插件
- [ ] frps 先于 frp-auth 启动时，插件不可达会拒绝所有登录（fail-closed）；建议 frps 依赖 frp-auth 启动

## 不用 Docker：systemd 部署

适合不想装 Docker 的服务器。`install.sh --systemd` 只显示步骤，不自动执行：

1. 下载 frps 官方二进制到 `/usr/local/bin/frps`，Release 页面的 `frp-auth-linux-<架构>` 到 `/usr/local/bin/frp-auth`
2. 创建用户与目录：`useradd -r -s /usr/sbin/nologin frp-auth`，`mkdir -p /etc/frp-auth /var/lib/frp-auth && chown frp-auth: /var/lib/frp-auth`
3. `/etc/frp-auth/frp-auth.toml`：从 [deploy/frp-auth.toml.example](deploy/frp-auth.toml.example) 复制，`database.path` 改为 `/var/lib/frp-auth/frp-auth.db`、`backup_dir` 改为 `/var/lib/frp-auth/backup`；权限 600、属主 frp-auth
4. `/etc/frp-auth/frps.toml`：复制 [deploy/frps.toml](deploy/frps.toml)（权限 644，本身不含密钥）；`/etc/frp-auth/frps.env`（权限 600）写入 `FRP_SUBDOMAIN_HOST`、`FRP_GLOBAL_TOKEN`、`FRP_PORT_MIN`、`FRP_PORT_MAX`、`FRP_DASHBOARD_PASSWORD`，与 frp-auth.toml 一致
5. 复制 [deploy/systemd/](deploy/systemd/) 下三个 `.service` 到 `/etc/systemd/system/`，然后 `systemctl daemon-reload && systemctl enable --now frp-auth-firewall frp-auth frps`
6. 安装 Caddy，使用 [deploy/Caddyfile](deploy/Caddyfile)（把其中的 `{$…}` 换成实际值）
7. `journalctl -u frp-auth | grep setup_code` 获取设置码

这种方式的备份用 `frp-auth -c /etc/frp-auth/frp-auth.toml backup`（另行备份 toml 中的 secret_key），升级 = 替换二进制后 `systemctl restart`。

## 已知限制

- 带宽上限作用于**每个代理**，不是每个用户
- xtcp 为 P2P 直连，无法统计、限速或切断，默认不开放
- 禁用 / 到期 / 超配额只阻止新连接；已建立的长连接与 udp 在客户端被踢下线后才断开（正常 frpc 约 30 秒，篡改过的 frpc 约 90 秒）
- **frps 的 http 端口（默认 8080）必须用防火墙挡住，只让 Caddy 访问**：frps 无法让它单独只监听回环，直连 8080 会绕过 Caddy 的白名单与禁用检查
- 流量每 60 秒采集一次，超配额最多晚约 1 分钟生效；http 代理的流量在连接关闭后才计入
- 限速是令牌桶：开头会瞬间发出 1 秒的额度，之后按上限匀速（下载 8 MiB 平均约为上限的 107%）
- 家人设备的 frpc 由服务器本机提供下载（安装时缓存）；用 `--frps-version` 指定了非默认版本时不缓存，仍从 GitHub 下载
- NAS（Docker）方式运行的 frpc 镜像来自 Docker Hub，大陆的 NAS 需要自行配置镜像加速
- IP 模式不提供 http 子域名（没有域名）；家人的网页服务请用 tcp 端口访问
- 发布的镜像在 ghcr.io；首次发布后需在 GitHub 的 Packages 设置中把镜像设为 Public，服务器才能匿名拉取

## 本地开发与运行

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

部署端到端测试：真实执行 `install.sh` 安装整套服务（使用本地构建的镜像、Caddy 自签证书），再验证 HTTPS 面板、家人 tcp / https 访问、`frpauth` 的 status / backup / restore / upgrade（含坏镜像升级自动回退）/ reset-password / uninstall。需要 Docker，不占用本机 80 / 443 等端口：

```bash
make e2e
```

交叉编译 linux/amd64 与 linux/arm64（输出到 `bin/`，附 `SHA256SUMS`）：

```bash
make release
```

## 发布

推送 `vX.Y.Z` 标签后，GitHub Actions（[.github/workflows/release.yml](.github/workflows/release.yml)）构建二进制与多架构镜像 `ghcr.io/claireisme/frp-auth:vX.Y.Z`，把仓库与版本号写进 `install.sh`，连同部署文件一起上传到 Release。另附大陆服务器用的离线文件：各架构的 Docker 镜像离线包（`frp-auth-images-<架构>.tar.gz`，含 frp-auth、frps、Caddy）和只含 frpc 的家人设备安装包（`scripts/frpc-bundle.sh` 从 frp 官方发布重新打包），全部列在 `SHA256SUMS` 中。

手工升级仓库中写死的 frp 版本：`scripts/bump-frp.sh v0.xx.x`（frp-update 工作流也用它）。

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
deploy/              部署套装（docker-compose、frps.toml、Caddyfile、frpauth、systemd）与配置示例
install.sh           一键安装脚本
scripts/             维护脚本（bump-frp.sh）
test/integration/    docker compose 集成测试
test/deploy/         部署端到端测试（e2e.sh + probe）
.github/workflows/   CI、发布、frp 新版本检测
```

## 许可证

[MIT](LICENSE)。frp-auth 不包含 frp 的代码，只通过官方插件接口与官方 frps 配合使用；frp 本身使用 Apache-2.0 许可证。
