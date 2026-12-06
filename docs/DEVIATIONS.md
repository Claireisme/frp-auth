# 与原 SPEC 的差异（以 frp v0.72.0 源码为准）

核对版本：frp **v0.72.0**（2026-11-05 发布），源码路径均相对 frp 仓库根目录。

| # | 原 SPEC 写法 | 源码实际 | 依据 | 处理 |
| --- | --- | --- | --- | --- |
| 1 | 由 frps 给代理名加 `用户名.` 前缀 | 由 **frpc** 发送前加前缀，插件收到的已是 `用户名.代理名` | `pkg/naming/names.go`、`client/proxy/proxy_wrapper.go` | 插件直接使用，不带前缀时防御性拼接；集成测试确认 |
| 2 | NewUserConn 每个访问连接都触发 | 只有 tcp / https / tcpmux / stcp / sudp 触发；**http、udp、xtcp 不触发** | `server/proxy/proxy.go` `handleUserTCPConnection`，`http.go` 不调用 | http 靠 Caddy forward_auth（M3），udp 靠心跳踢人，xtcp 默认关闭 |
| 3 | tcpMux 时“可能”关闭心跳 | frpc `heartbeatInterval` 与 frps `heartbeatTimeout` 在 tcpMux（默认开）时都默认 -1 | `pkg/config/v1/client.go:160`、`server.go:191` | frpc 模板设 30，frps.toml 必须设 `transport.heartbeatTimeout = 90` |
| 4 | Ping 被拒后 frps 断开客户端 | frps 只回带错误的 Pong；frpc 收到后自行断开 | `server/control.go` `handlePing`、`client/control.go` `handlePong` | 依赖 frpc 主动断开 + frps 心跳超时兜底 |
| 5 | 插件需 200ms 内答复 | frps 插件 HTTP 客户端**无超时** | `pkg/plugin/server/http.go`（`&http.Client{}`） | frp-auth 自设 150ms 时限，超时 fail-closed |
| 6 | 改写返回完整结构体 | frps 把响应 `content` 反序列化进自身结构体，缺字段即零值 | `pkg/plugin/server/http.go` `Handle` | 在原始 JSON 上打补丁，保留未知字段 |
| 7 | NewProxy 字段 | 另有 `allow_users`、`annotations`、`group`、`group_key`、`route_by_http_user`、`response_headers` 等 | `pkg/msg/msg.go` `NewProxy` | 增加 allow_users 与 group 约束 |
| 8 | Login 字段 | 另有 `client_id`、`client_spec` | `pkg/msg/msg.go` `Login` | 不使用，原样保留 |
| 9 | 插件 Login 校验与全局 token 的先后 | 先调插件 Login，**再**校验全局 token | `server/service.go` `handleConnection` | 插件不依赖全局 token 判断 |
| 10 | Dashboard 字段见 `server/dashboard_api.go` | 该文件已不存在；路由在 `server/api_router.go`，结构体在 `server/http/model/types.go`；代理项带 `user` 字段 | 同左 | 优先用 `user` 字段归属 |
| 11 | 拒绝原因显示在 frpc 日志 | 仅当 frps `detailedErrorsToClient = true`（默认 true） | `pkg/config/v1/server.go:123` | frps.toml 显式写上 |
| 12 | 插件放行后代理即在线 | 插件放行后 `RegisterProxy` 仍可能失败，且失败不发 CloseProxy | `server/control.go` `handleNewProxy` | online 以 Dashboard 校准为准 |
| 13 | stcp 跨用户访问 | `allow_users` 为空时只允许同用户；`*` 允许所有人 | `server/proxy/proxy.go` `startVisitorListener` | 插件只允许空或自己 |
| 14 | 流量按日归零 | `TodayCount` 按 frps 进程本地时间切日 | `pkg/util/metric/date_counter.go` | 增量算法不再依赖日期；要求两者同 TZ |
| 15 | 带宽限制为严格上限 | frpc 限速为令牌桶，桶容量等于 1 秒额度，开头有一次突发；持续速度不超过上限 | 集成测试实测（2 MiB 平均 133%，8 MiB 平均 107%） | 验收按持续速度；README 已知限制说明 |
| 16 | 只有 http 代理需要 Caddy 补检查 | frps vhost 与 tcp 代理共用 `proxyBindAddr`，8080 无法单独只监听回环，直连会绕过 forward_auth | frps 配置项只有一个 `proxyBindAddr` | 防火墙挡住 8080（DECISIONS 42） |
