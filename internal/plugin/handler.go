package plugin

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"frp-auth/internal/cache"
	"frp-auth/internal/crypto"
	"frp-auth/internal/model"
	"frp-auth/internal/policy"
	"frp-auth/internal/ratelimit"
)

const (
	// 处理时限：frps 插件客户端没有超时，必须由我们自己兜底（SPEC 5.1）
	handleTimeout = 150 * time.Millisecond
	maxBodyBytes  = 1 << 20

	reasonInternal = "internal error, please retry later"
	reasonTooMany  = "too many failed attempts, retry later"
)

// Recorder 接收插件产生的需要落库的事件，实现必须是非阻塞的。
type Recorder interface {
	LoginOK(userID int64, ip string, t time.Time)
	Audit(l model.AuditLog)
	ProxyOnline(p model.Proxy, t time.Time)
	ProxyOffline(name string, t time.Time)
}

// Handler 实现 /handler。
type Handler struct {
	Cache    *cache.Cache
	Recorder Recorder
	Now      func() time.Time
	// NoHTTP：IP 模式，拒绝 http / https / tcpmux 代理
	NoHTTP bool

	userIPLimiter *ratelimit.Limiter // 用户名 + IP：每分钟 10 次失败，封 5 分钟
	ipLimiter     *ratelimit.Limiter // 单 IP：每分钟 60 次失败，封 5 分钟
}

func NewHandler(c *cache.Cache, r Recorder) *Handler {
	return &Handler{
		Cache:         c,
		Recorder:      r,
		Now:           time.Now,
		userIPLimiter: ratelimit.New(10, time.Minute, 5*time.Minute),
		ipLimiter:     ratelimit.New(60, time.Minute, 5*time.Minute),
	}
}

// CleanupLimiters 定期调用以清理限流记录。
func (h *Handler) CleanupLimiters() {
	now := h.Now()
	h.userIPLimiter.Cleanup(now)
	h.ipLimiter.Cleanup(now)
}

// Mux 返回插件端口上的路由：/handler 与 /healthz。
func (h *Handler) Mux() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("POST /handler", h)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	return mux
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !isLoopback(r.RemoteAddr) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes))
	if err != nil {
		writeJSON(w, rejectResp(reasonInternal))
		return
	}
	var req Request
	if err := json.Unmarshal(body, &req); err != nil || len(req.Content) == 0 {
		slog.Warn("插件请求格式错误", "err", err)
		writeJSON(w, rejectResp("bad plugin request"))
		return
	}
	if req.Op == "" {
		req.Op = r.URL.Query().Get("op")
	}

	done := make(chan Response, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				slog.Error("插件处理 panic", "op", req.Op, "panic", p)
				done <- rejectResp(reasonInternal)
			}
		}()
		done <- h.dispatch(req)
	}()
	select {
	case resp := <-done:
		writeJSON(w, resp)
	case <-time.After(handleTimeout):
		slog.Error("插件处理超时，按拒绝处理", "op", req.Op, "reqid", r.Header.Get("X-Frp-Reqid"))
		writeJSON(w, rejectResp(reasonInternal))
	}
}

func (h *Handler) dispatch(req Request) Response {
	switch req.Op {
	case OpLogin:
		return h.login(req.Content)
	case OpNewProxy:
		return h.newProxy(req.Content)
	case OpCloseProxy:
		return h.closeProxy(req.Content)
	case OpPing, OpNewWorkConn:
		return h.userStatus(req.Op, req.Content)
	case OpNewUserConn:
		return h.newUserConn(req.Content)
	default:
		return rejectResp("unsupported op " + req.Op)
	}
}

func (h *Handler) login(raw json.RawMessage) Response {
	var v LoginView
	if err := json.Unmarshal(raw, &v); err != nil {
		return rejectResp("bad login content")
	}
	now := h.Now()
	ip := policy.RemoteIP(v.ClientAddress)
	key := v.User + "|" + ip
	u := h.Cache.Get(v.User)

	if h.userIPLimiter.Blocked(key, now) || h.ipLimiter.Blocked(ip, now) {
		h.auditReject("login_reject", u, v.User, ip, reasonTooMany, nil)
		return rejectResp(reasonTooMany)
	}

	hash := ""
	if u != nil {
		hash = u.TokenHash
	}
	tokenOK := crypto.VerifyToken(v.Metas["token"], hash)
	if err := policy.CheckLogin(v.User, u, tokenOK, now); err != nil {
		reason := reasonOf(err)
		if reason == policy.ReasonInvalidCred || reason == policy.ReasonUserRequired {
			h.userIPLimiter.Fail(key, now)
			h.ipLimiter.Fail(ip, now)
		}
		h.auditReject("login_reject", u, v.User, ip, reason, map[string]any{"run_id": v.RunID, "version": v.Version, "hostname": v.Hostname})
		return rejectResp(reason)
	}
	h.Recorder.LoginOK(u.ID, ip, now)
	h.Recorder.Audit(model.AuditLog{Time: now, Actor: "plugin", UserID: &u.ID, Action: "login_ok", IP: ip,
		Detail: detailJSON(map[string]any{"run_id": v.RunID, "version": v.Version, "hostname": v.Hostname})})
	return unchangeResp()
}

func (h *Handler) newProxy(raw json.RawMessage) Response {
	var v NewProxyView
	if err := json.Unmarshal(raw, &v); err != nil {
		return rejectResp("bad new proxy content")
	}
	now := h.Now()
	u, err := h.checkSession(v.User)
	var res *policy.NewProxyResult
	if err == nil {
		res, err = h.Cache.EvaluateNewProxy(policy.NewProxyInput{
			User: u, ProxyName: v.ProxyName, ProxyType: v.ProxyType, RemotePort: v.RemotePort,
			Subdomain: v.SubDomain, CustomDomains: v.CustomDomains, AllowUsers: v.AllowUsers,
			Group: v.Group, Now: now, NoHTTP: h.NoHTTP,
		})
	}
	if err != nil {
		reason := reasonOf(err)
		h.auditReject("proxy_reject", u, v.User.User, "", reason, map[string]any{
			"proxy": v.ProxyName, "type": v.ProxyType, "remote_port": v.RemotePort, "subdomain": v.SubDomain,
		})
		return rejectResp(reason)
	}
	h.Recorder.ProxyOnline(model.Proxy{
		UserID: u.ID, Name: res.FullName, Type: strings.ToLower(v.ProxyType), RemotePort: res.RemotePort,
		Subdomain: v.SubDomain, CustomDomains: strings.Join(v.CustomDomains, ","),
	}, now)
	if res.Patch == nil {
		return unchangeResp()
	}
	patched, err := patchContent(raw, res.Patch)
	if err != nil {
		slog.Error("改写 NewProxy 内容失败", "err", err)
		h.Cache.CloseProxy(u.Username, res.FullName)
		return rejectResp(reasonInternal)
	}
	return Response{Reject: false, Unchange: false, Content: patched}
}

func (h *Handler) closeProxy(raw json.RawMessage) Response {
	var v CloseProxyView
	if err := json.Unmarshal(raw, &v); err == nil && v.ProxyName != "" {
		name := policy.FullProxyName(v.User.User, v.ProxyName)
		h.Cache.CloseProxy(v.User.User, name)
		h.Recorder.ProxyOffline(name, h.Now())
	}
	return unchangeResp() // CloseProxy 始终放行
}

// checkSession 检查账号状态，并核对登录时的 token 是否仍有效（重置 token 后断开旧会话）。
// token 哈希为 SHA-256，开销可忽略。
func (h *Handler) checkSession(ui UserInfo) (*policy.UserState, error) {
	u := h.Cache.Get(ui.User)
	hash := ""
	if u != nil {
		hash = u.TokenHash
	}
	return u, policy.CheckSession(u, crypto.VerifyToken(ui.Metas["token"], hash), h.Now())
}

// userStatus 处理 Ping / NewWorkConn：检查账号状态与 token。高频回调，不写审计。
func (h *Handler) userStatus(op string, raw json.RawMessage) Response {
	var v UserOnlyView
	if err := json.Unmarshal(raw, &v); err != nil {
		return rejectResp("bad content")
	}
	if _, err := h.checkSession(v.User); err != nil {
		slog.Info("拒绝客户端", "op", op, "user", v.User.User, "reason", reasonOf(err))
		return rejectResp(reasonOf(err))
	}
	return unchangeResp()
}

// newUserConn 每个访问连接触发一次，只读缓存，不写审计。
func (h *Handler) newUserConn(raw json.RawMessage) Response {
	var v NewUserConnView
	if err := json.Unmarshal(raw, &v); err != nil {
		return rejectResp("bad content")
	}
	u, err := h.checkSession(v.User)
	if err == nil {
		err = policy.CheckVisitor(u, v.RemoteAddr, h.Now())
	}
	if err != nil {
		slog.Debug("拒绝访问连接", "user", v.User.User, "proxy", v.ProxyName, "remote", v.RemoteAddr, "reason", reasonOf(err))
		return rejectResp(reasonOf(err))
	}
	return unchangeResp()
}

func (h *Handler) auditReject(action string, u *policy.UserState, user, ip, reason string, extra map[string]any) {
	d := map[string]any{"user": user, "reason": reason}
	for k, v := range extra {
		d[k] = v
	}
	l := model.AuditLog{Time: h.Now(), Actor: "plugin", Action: action, IP: ip, Detail: detailJSON(d)}
	if u != nil {
		id := u.ID
		l.UserID = &id
	}
	h.Recorder.Audit(l)
}

// reasonOf 取出拒绝原因；非规则拒绝（内部错误）一律返回通用原因，fail-closed。
func reasonOf(err error) string {
	var r *policy.Reject
	if errors.As(err, &r) {
		return r.Reason
	}
	slog.Error("插件内部错误", "err", err)
	return reasonInternal
}

func detailJSON(m map[string]any) string {
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func isLoopback(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func rejectResp(reason string) Response { return Response{Reject: true, RejectReason: reason} }
func unchangeResp() Response            { return Response{Reject: false, Unchange: true} }

func writeJSON(w http.ResponseWriter, resp Response) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}
