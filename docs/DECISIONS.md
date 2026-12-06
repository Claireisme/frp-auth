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
