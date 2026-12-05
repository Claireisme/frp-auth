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
