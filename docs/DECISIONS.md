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
8. **在线代理集合**：内存 `map[user]set[proxyName]`；CloseProxy 移除；M3 起由 Dashboard 校准。M1 中 frp-auth 启动时为空（与 proxies 表 online=false 一致）。
9. **端口预占**：`remote_port=0` 分配的端口预占 30 秒；同时排除该用户在线代理已用端口。分配顺序从 port_min 往上找第一个空闲端口（可预测，便于排查）。
10. **allow_users**：只允许空或仅含自己；其他一律拒绝（家人之间共享 stcp 暂不支持，需要时再加白名单字段）。
11. **group 前缀**：`group` 非空且未以 `用户名.` 开头时改写为 `用户名.group`。
12. **域名比较**：小写、去掉末尾的点后比较。
13. **限流**：Login 失败按 `用户名|IP` 每分钟 10 次 → 封 5 分钟；单 IP 每分钟 60 次 → 封 5 分钟。仅内存，重启清零。
14. **CLI 与服务进程并存**：CLI 直接写数据库；服务进程每 10 秒全量刷新缓存，所以 CLI 修改最多 10 秒后生效。
15. **用户状态检查顺序**：disabled → expired → over_quota，返回第一个命中的原因。
16. **over_quota（M1）**：M1 无流量采集，over_quota 恒为 false；字段与检查逻辑已就位，M3 接入。
17. **来源 IP 校验**：`/handler` 用 `r.RemoteAddr` 判断是否回环，不信任任何转发头。
