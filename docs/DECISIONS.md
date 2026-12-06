# 实现决策记录

SPEC 未写清处的取舍，原则：最简单、最安全。

## M1

1. **HTTP 框架**：只用标准库 `net/http`（Go 1.22 起路由支持方法与路径参数），不引入 chi / Gin，减少依赖。
2. **数据库访问**：不用 GORM，用 `database/sql` + 手写参数化 SQL + 启动时按版本号顺序执行的迁移脚本。表少、查询简单，手写更透明，也便于审计参数化。
3. **SQLite 并发**：WAL 模式、`busy_timeout=5000`、`foreign_keys=ON`；单连接写（`SetMaxOpenConns(1)`），避免 SQLite 写锁冲突。
4. **token 格式**：32 字节 `crypto/rand` → base62（约 43 字符）。数据库存 SHA-256（hex）与 AES-256-GCM 密文（nonce 前置）。
5. **密钥派生**：`secret_key` 经 HKDF-SHA256 派生，info 分别为 `frp-auth/jwt` 与 `frp-auth/token-enc`。
6. **插件处理时限**：150ms，超时返回 reject（`internal error, please retry`）。
7. **异步写**：last_login、proxies upsert、审计日志通过带缓冲（1024）的通道交给单个写协程；满时丢弃审计并记 warn。
8. **在线代理集合**：内存 `map[user]map[proxyName]port`；CloseProxy 移除；M3 起由 Dashboard 校准。M1 中 frp-auth 启动时为空（与 proxies 表 online=false 一致）。
9. **端口预占**：NewProxy 放行时代理立即记入在线集合，这本身就起到预占作用，因此没有再单独实现 SPEC 提到的“预占 30 秒”（`policy.NewProxyInput.Reserved` 字段保留备用）。分配顺序从 port_min 往上找第一个空闲端口（可预测，便于排查）。已知边界：若分配到的端口被 frp 之外的进程占用，frps 注册失败且不发 CloseProxy，该端口会一直被视为占用，直到 M3 的 Dashboard 校准。
10. **allow_users**：只允许空或仅含自己；其他一律拒绝（家人之间共享 stcp 暂不支持，需要时再加白名单字段）。
11. **group 前缀**：`group` 非空且未以 `用户名.` 开头时改写为 `用户名.group`。
12. **域名比较**：小写、去掉末尾的点后比较。
13. **限流**：Login 失败按 `用户名|IP` 每分钟 10 次 → 封 5 分钟；单 IP 每分钟 60 次 → 封 5 分钟。仅内存，重启清零。
14. **CLI 与服务进程并存**：CLI 直接写数据库。服务进程每秒查询 SQLite 的 `PRAGMA data_version`（只有**其他**连接提交写入时才会变化），发现变化立即全量刷新缓存；另按 `refresh_interval`（10 秒）兜底。因此 CLI 修改约 1 秒内生效，优于 SPEC 要求的 10 秒。
15. **用户状态检查顺序**：disabled → expired → over_quota，返回第一个命中的原因。
16. **over_quota（M1）**：M1 无流量采集，over_quota 恒为 false；字段与检查逻辑已就位，M3 接入。
17. **来源 IP 校验**：`/handler` 用 `r.RemoteAddr` 判断是否回环，不信任任何转发头。
18. **哪些拒绝写审计**：Login、NewProxy 的拒绝写审计（`login_reject`、`proxy_reject`）。Ping、NewWorkConn、NewUserConn 是高频回调（每 30 秒或每个连接一次），拒绝只记日志不写审计，避免审计表被刷满。
19. **限流计数范围**：只有“用户名或 token 错误”“user 为空”计入失败次数；禁用、过期等状态拒绝不计入，避免被禁用的家人设备自动重连把同一 NAT 下的其他人锁住。
20. **超时与副作用**：处理超时时已返回拒绝，但后台协程可能稍后完成 NewProxy 并把代理记入在线集合。纯内存处理通常在微秒级，这种情况极少；即使发生也会在下次 CloseProxy 或 M3 校准时纠正。
21. **未知 op**：frps 发来本程序不认识的 op 时一律拒绝（fail-closed），提示 `unsupported op`。
22. **到期日期**：命令行 `--expire 2027-01-01` 表示配置时区该日 0 点起失效。
23. **配置文件权限**：启动时若配置文件对组或其他用户可读，打印 warn；以 root 运行同样打印 warn。不强制退出，避免在 Docker secret 等场景下误伤。
24. **CLI 审计**：命令行操作的审计 actor 为 `cli`。
25. **重置 token 断开旧会话**：frps 在 Ping、NewWorkConn、NewProxy、NewUserConn 的 `user.metas` 中都会附上登录时的 metas（含 token，见 frp `server/control.go` `loginUserInfo` 与 `proxy.Options.UserInfo`）。插件在这些回调中用常量时间比较核对 token 哈希（SHA-256，开销可忽略），不符即拒绝，原因 `token has been reset, please use the new config`。效果：重置后新访问连接立即被拒，客户端在下一次心跳被踢，与“禁用”的时效一致；不需要在内存中维护会话表，重启后依然有效。

## M2 管理后台

26. **创建用户时可同时登记域名**：`POST /api/users` 额外接受 `subdomains`、`custom_domains`（SPEC 第 6 节未列出），在同一事务中写入，避免“先建用户再加域名”时出现一半成功的状态。修改用户不接受这两个字段，域名通过 `/api/users/:id/domains` 单独增删。
27. **概览页（M2 为简版）**：显示用户数、在线代理、本月流量合计、frps 版本与是否已测试。流量趋势图、Top 用户在 M3 由专门的统计接口提供；M2 的用户统计只读取第一页（100 个）用户，家庭场景足够。
28. **前端组件库全量引入**：Element Plus 全量注册，打包后约 360 KB（gzip）。面板只有管理员使用，换取实现简单；页面按路由懒加载。
29. **前端不保存任何凭证**：会话只存在 HttpOnly Cookie 中，前端不读写 token；用户的 frpc 配置（含 token）只在打开“客户端配置”页时按需请求，响应带 `Cache-Control: no-store`。
30. **冲突提示**：端口段、域名冲突统一返回 409，消息中指出冲突的用户名，前端直接显示后端消息，不做二次翻译。
31. **集成测试访问管理 API**：测试环境把 `admin_listen` 设为 `0.0.0.0:7300`，并只发布到宿主机 `127.0.0.1` 的随机端口；生产默认仍为回环地址（非回环时启动打印 warn）。

## M3 统计与限制

32. **增量算法看两个方向**：入、出任一方向读数变小即视为 frps 归零，两个方向都取当前读数；否则取差值。日期只决定记到哪一天，不参与归零判断（SPEC 8.2 修正版）。
33. **超配额的计算位置**：缓存保存最近一次的本月用量，`over_quota = 配额 > 0 且 用量 ≥ 配额` 在每次重载用户时重新计算，因此在面板上调高 / 调低配额立即生效，不用等下一轮采集。启动时先按数据库算一次用量再开始服务，避免重启后、第一轮采集前超配额用户能登录。frps 不可达时跳过采集，但仍按数据库刷新用量，月初自动恢复不依赖 frps。
34. **在线状态校准的宽限期**：插件放行 NewProxy 后，frps 要稍后才在 Dashboard 中登记该代理。校准时保留 30 秒内刚放行的代理，避免端口在这段时间被重复分配；proxies 表同理。
35. **找不到所属用户的代理**：例如用户已删除。只推进游标、不记流量，避免之后同名新用户继承旧读数。
36. **Windows 安装包不内置 frpc.exe**：压缩包内是 install.bat + install.ps1 + frpc.toml，frpc.exe 由 install.ps1 从 `install.download_base` 下载（与 Linux / macOS 脚本一致）。服务器因此不必缓存各平台的 frp 发布包（约 15 MB / 个），升级 frpc 版本只改配置。开机自启用“计划任务（SYSTEM，开机触发，失败每分钟重启）”代替 Windows 服务：frpc 没有原生服务模式，不引入 nssm / winsw 等第三方程序。
37. **一次性安装链接**：
    - 下载码为 18 字节随机数的 base62，数据库只存 SHA-256；24 小时有效，用一次即失效，用 `UPDATE … RETURNING` 原子消耗。
    - 平台在 SPEC 的 linux / darwin / windows 之外增加 `docker`（NAS）：下载内容就是 frpc.toml，面板拼出 `curl … && docker run …` 命令。
    - Linux 与 macOS 共用同一个脚本（脚本内按 `uname` 判断），配置用随机定界符的 quoted heredoc 写入，不做 shell 展开。
    - 脚本类平台（linux / darwin / docker）被浏览器打开（User-Agent 含 `Mozilla`）时只显示提示页、不消耗链接，防止聊天软件的链接预览或误点把链接用掉；Windows 安装包本来就是浏览器下载，照常消耗。
    - 配置在**下载时**按当前 token 生成，不在生成链接时固化；重置 token 时作废该用户所有未使用的链接（旧链接可能随旧配置一起外泄）。
    - 生成链接时附带当时勾选的示例代理（install_links 新增 `examples`、`created_at` 列，迁移 v2）。
38. **Caddy 回调**：`/caddy/ask`、`/caddy/auth` 只看 TCP 对端是否为回环地址。forward_auth 中 Host 取 `X-Forwarded-Host`（没有时用 `Host`），访问者 IP 取 `X-Forwarded-For` 最右一项（Caddy 对非受信上游会改写为真实对端）；拿不到 IP 时拒绝。未分配的域名返回 404。`ask` 只看域名是否已分配，不看账号状态（禁用的用户恢复后不必重新签证书）。
39. **概览图表**：近 7 天每日流量用柱状图而非折线图（每天的总量是离散值，柱状更直观）。图表用自绘 SVG 组件实现，不引入 ECharts 等图表库；带整列悬停提示与表格视图，浅色 / 深色模式分别配色。用户流量按代理分组时最多单独显示 7 个代理，其余并入“其他”，颜色不循环。
40. **定时任务**：数据库备份（SPEC 8.4 每天 04:00）放到 M4，与 `frpauth backup / restore` 一起做。每天 03:00 的清理除审计日志（90 天）和 traffic_daily（2 年）外，还删除过期 7 天以上的安装链接和 2 年未更新的游标。系统任务写审计时 actor 为 `system`，安装链接被使用时为 `install`。
41. **限速的验收口径**：frp 的限速是令牌桶，桶容量为 1 秒的额度，开头会瞬间发出一整秒的量，之后按上限匀速。下载 2 MiB 时平均速度看起来是上限的 133%，下载 8 MiB 时为 107%。验收按持续速度（8 MiB）衡量；这属于 frp 本身的行为，写进 README 已知限制。
42. **frps vhost 端口必须用防火墙挡住**：frps 的 http vhost 监听与 tcp 代理共用 `proxyBindAddr`，无法单独只监听回环。直接访问服务器的 8080 会绕过 Caddy 的 forward_auth（白名单、禁用即时生效失效），因此 8080 不得对公网开放。M4 的安装脚本会配置防火墙；README 已知限制中说明。
43. **集成测试中的 Caddy**：与 frps 共享网络命名空间（等价于生产的 host 网络），只开 HTTP :8081。测试“重启 frps”时，共享命名空间的 frp-auth 与 Caddy 必须一起重启；生产中只重启 frps。

## M4 部署与文档

44. **套装的配置全部集中在 `.env`**：Docker 部署不使用 frp-auth.toml，frp-auth 只读 `FRP_AUTH_*` 环境变量；frps.toml 用 frp 自带的 `{{ .Envs.X }}` 模板、Caddyfile 用 `{$VAR}` 读取同一份 `.env`。三份配置因此天然一致，frps.toml / Caddyfile / docker-compose.yml 本身不含密钥，升级时可直接替换。`.env` 权限 600。
45. **两层备份**：
    - frp-auth 每天 04:00 用 `VACUUM INTO` 备份数据库到 `data/backup/`，保留 7 份（当天已有备份时跳过，重启不会重复备份）。
    - `frpauth backup` 是完整备份：数据库一致快照 + `.env` + 配置文件，打成 tar.gz（600）。必须带 `.env`：没有 `FRP_AUTH_SECRET_KEY`，数据库中加密保存的用户 token 无法解密。
    - 恢复前先校验备份（`integrity_check`、迁移版本不超过本程序、关键表存在），再把当前数据库另存为 `.before-restore`，删除 `-wal` / `-shm` 后替换；`frpauth restore` 还会先做一次完整备份。
46. **升级自动回退**：升级前完整备份 → 改 `.env` 版本号（原文件存为 `.env.rollback`）→ 拉镜像 → `up -d` → 等待最多 120 秒。成功的标准是 frp-auth 健康检查通过、能读到 frps Dashboard（`frp-auth healthcheck --frps`）、Caddy 在运行。失败时恢复 `.env`，**并用升级前的备份恢复数据库**（新版本可能已迁移数据库结构），再用旧版本启动。另外 `migrate` 遇到比自身新的数据库版本时拒绝启动，不会读坏数据。`docker compose up` 在依赖不健康时会以非 0 退出，因此成败只由健康等待判断（e2e 测试发现此问题后修复）。
47. **镜像只用版本号标签**：`.env` 中 frp-auth、frps、Caddy 都写死版本号（Caddy `2.8.4-alpine`），不用 `latest`；本机已有的版本号镜像不再重复拉取。frp-auth 镜像标签与 Git 标签一致（`vX.Y.Z`），`frpauth upgrade --version` 直接据此拼出镜像名。
48. **防火墙**：ufw 或 firewalld 处于启用状态时，询问后放行 7000、80、443 与端口范围，并挡住 8080；两者都没有时安装 `frp-auth-firewall.service`（oneshot，开机用 iptables / ip6tables 丢弃非 lo 进入 8080、7500 的连接，规则可重复执行）。云服务商的安全组无法在服务器上配置，安装结束时列出需放行与不得放行的端口。
49. **install.sh**：
    - POSIX sh，`curl | sh` 时交互输入从 `/dev/tty` 读取；`--yes` 时全部取参数与默认值，适合自动化。
    - 发布时由 release 工作流把 `__REPO__` / `__VERSION__` 替换成真实值，脚本因此固定下载同一次发布的部署文件包和镜像。仓库中未发布的脚本可用 `--source deploy` 从本地复制。
    - DNS 检查用 `dns-check.<子域名后缀>` 检测泛解析；不通过时列出缺少的记录并等待，`--yes` 时只告警继续（Caddy 会自动重试签证书）。
    - 已有安装时拒绝执行，避免覆盖密钥。
50. **`install.sh --systemd` 只显示手工步骤**：SPEC 11 把 systemd 方式列为备选。自动化 systemd 安装需要处理二进制下载、用户与目录、多个 env 文件、Caddy 安装（各发行版不同），却缺少 Docker 方式的自动回退，且无法在本地验证。因此提供 `deploy/systemd/` 下的三个 unit 和 README 中的逐步说明，脚本只打印指引。
51. **可选的 `docker-compose.override.yml`**：放在安装目录中，`frpauth` 自动加载，备份时一并打包，升级不会覆盖。用于本机调整，部署测试也用它把网络换成专用命名空间。
52. **部署端到端测试的做法**：开发机 Docker 的 host 网络中端口可能已被占用，测试时三个服务改为共享一个专用容器的网络命名空间（等价于一台独立服务器），证书用 Caddy 自签（`--tls-internal`，即 `local_certs`）。测试工具 probe 在同一命名空间中运行，把所有连接拨到 127.0.0.1，相当于 DNS 已指向本机。升级失败用一个启动即退出的镜像模拟。
53. **frp 新版本检测**：每周一运行，发现新版本后用 `scripts/bump-frp.sh` 改掉全部写死的版本号（含已测试版本列表），跑单元、集成、部署三类测试。**测试失败也开 PR**，标题注明，便于看到哪里需要适配；已有同名分支时跳过，不重复开 PR。用 `GITHUB_TOKEN` 开的 PR 不会再次触发 CI，测试结果写在 PR 正文中。
54. **frps 不单独设健康检查**：官方 frps 镜像没有可用的健康检查命令；frps 是否正常由 frp-auth 读 Dashboard 判断（`healthcheck --frps`），`frpauth status` 与升级等待都用它。
55. **未做的可选功能**：SPEC M4 中的家人只读门户（用户名 + token 登录查看自己的配置与流量）本次未实现。
56. **服务端口可配置**：除 80 / 443 外，frps 的 bindPort、vhostHTTPPort、Dashboard 端口与 frp-auth 的插件、面板端口都放进 `.env`（`FRP_BIND_PORT` 等），frps.toml、Caddyfile、docker-compose、防火墙规则统一读取；`install.sh` 用 `--bind-port` 等参数指定，并检查端口不重复、不落在家人端口范围内、未被占用。docker-compose 中给这些变量写了默认值，旧版安装的 `.env` 不含它们时行为不变。80 / 443 不开放修改：按需证书的 HTTP / TLS-ALPN 验证只能走这两个端口。
57. **防火墙单元的变量转义**：systemd 会先展开 `ExecStart` 中的 `$变量`，原先 `sh -c '… $p …'` 里的 `$p` 被展开为空，规则实际没有生效。改为 `$$p`（systemd 转义为 `$` 交给 sh），挡住的端口从 `Environment=BLOCK_PORTS=` 读取，由 install.sh 按实际端口改写。

## M5 大陆服务器与 IP 模式

58. **大陆服务器的下载来源**：GitHub、ghcr.io、Docker Hub 在大陆不可用或极慢。`--region cn` 时所有文件都从 `--mirror` 镜像站下载，镜像站目录结构与 GitHub Release 相同（`<镜像>/<版本>/<文件>`，境外默认镜像就是 GitHub Release 本身），所以同一份 install.sh 两种情况都能用。Docker 镜像不走镜像加速器，而是随发布附带按架构的离线包（`docker save` 导出 frp-auth、frps、Caddy），下载后 `docker load`；`.env` 记录镜像站（`FRPAUTH_MIRROR`），`frpauth upgrade` 从镜像站的 `latest.txt` 取最新版本、下载离线包。没有 Docker 时先装系统软件源的 `docker.io` + compose 插件（大陆云主机的软件源一般已是国内源），没有 compose 插件再用阿里云镜像的 docker-ce。
59. **IP 模式用自签证书 + 公钥固定**：没有备案域名时无法申请公网证书，大陆服务器的 80 / 443 也可能被拦截，因此面板改在非标准端口（默认 8443）提供 HTTPS，证书由 `frp-auth gencert` 生成（ECDSA P-256，SAN 为服务器 IP，有效期十年）。不用 Caddy 的 `tls internal`：它的叶子证书每 12 小时轮换，指纹无法固定。家人端安装命令用 `curl -k --pinnedpubkey sha256//…`：跳过 CA 校验，但只接受这张证书的公钥（pinning 不受 `-k` 影响）；Windows 安装包由 install.ps1 编译一个校验回调，按证书 SHA-256 比对。证书已存在时 `gencert` 不覆盖，重装后已发出的安装命令仍然有效。客户端不发 SNI，Caddy 用 `default_sni` 按 IP 选证书。frp-auth 读取证书（`install.pin_cert`）计算指纹，写进安装链接响应与脚本，面板设置页显示 SHA-256 指纹供核对。
60. **家人设备的 frpc 缓存在服务器上**：大陆的家人设备（无论服务器在哪）同样访问不了 GitHub。每次发布附带只含 frpc 与 LICENSE 的安装包（从 frp 官方发布下载、按官方校验和验证后，用原文件名和原目录结构重新打包，体积约为原包的一半），安装时缓存到 `caddy/srv/frpc/v<版本>/`，由面板的 `/dl/frpc/` 提供下载，`FRPC_DOWNLOAD_BASE` 指向这里。安装脚本因此不必区分来源。只缓存与默认 frps 版本一致的 frpc；用 `--frps-version` 指定其他版本或缓存失败时退回 GitHub。
61. **镜像站内容必须与发布一致**：install.sh 先下载发布的 `SHA256SUMS`，每个文件下载后都比对，不一致立即停止（不导入镜像、不写 `.env`），镜像站被篡改或下载不完整都会被发现；工具箱网站同步时也做同样的校验。`--mirror` 允许 `file://`，部署测试用本地目录模拟镜像站。
62. **IP 模式不提供 http 代理**：没有域名就没有子域名，也没有可签证书的 Host。配置 `frps.http_proxies = false`（`.env` 的 `FRP_HTTP_PROXIES`）时插件拒绝 http / https / tcpmux 代理并提示改用 tcp，新用户默认类型变为 tcp、udp，面板隐藏“网站”示例。不靠“子域名后缀为空”推断：接入已有 frps 时可能只用自定义域名。
