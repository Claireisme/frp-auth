// Package api 实现管理后台 REST API（SPEC 第 6 节）与前端静态文件服务。
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"frp-auth/internal/auth"
	"frp-auth/internal/cache"
	"frp-auth/internal/config"
	"frp-auth/internal/frpsapi"
	"frp-auth/internal/model"
	"frp-auth/internal/store"
	"frp-auth/internal/usersvc"
)

const (
	cookieName   = "frp_auth_session"
	maxBodyBytes = 1 << 20
)

type ctxKey int

const adminKey ctxKey = 1

// Server 汇集管理后台需要的依赖。
type Server struct {
	Cfg     *config.Config
	Store   *store.Store
	Auth    *auth.Manager
	Users   *usersvc.Service
	Cache   *cache.Cache // 可为空（测试）
	Frps    *frpsapi.Client
	Static  fs.FS // 前端构建产物（含 index.html），可为空
	Version string
	Now     func() time.Time
}

// Handler 返回挂好全部路由与中间件的 http.Handler。
func (s *Server) Handler() http.Handler {
	if s.Now == nil {
		s.Now = time.Now
	}
	mux := http.NewServeMux()

	// 无需登录
	mux.HandleFunc("GET /api/setup/status", s.handleSetupStatus)
	mux.HandleFunc("POST /api/setup", s.handleSetup)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleLogout)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })

	// 需要登录（must_change_password 时也允许）
	mux.Handle("GET /api/auth/me", s.requireAdmin(true, s.handleMe))
	mux.Handle("PUT /api/auth/password", s.requireAdmin(true, s.handleChangePassword))

	// 需要登录且已改过初始密码
	authed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireAdmin(false, h)) }
	authed("GET /api/server/info", s.handleServerInfo)
	authed("GET /api/settings", s.handleSettings)
	authed("GET /api/users", s.handleListUsers)
	authed("POST /api/users", s.handleCreateUser)
	authed("GET /api/users/{id}", s.handleGetUser)
	authed("PUT /api/users/{id}", s.handleUpdateUser)
	authed("DELETE /api/users/{id}", s.handleDeleteUser)
	authed("POST /api/users/{id}/enable", s.handleSetStatus(model.StatusActive))
	authed("POST /api/users/{id}/disable", s.handleSetStatus(model.StatusDisabled))
	authed("POST /api/users/{id}/reset-token", s.handleResetToken)
	authed("GET /api/users/{id}/domains", s.handleListDomains)
	authed("POST /api/users/{id}/domains", s.handleAddDomain)
	authed("DELETE /api/users/{id}/domains/{domainId}", s.handleDeleteDomain)
	authed("GET /api/users/{id}/frpc.toml", s.handleFrpcConfig)
	authed("GET /api/proxies", s.handleListProxies)
	authed("GET /api/logs", s.handleListLogs)
	authed("GET /api/dashboard/summary", s.handleSummary)
	authed("GET /api/traffic", s.handleTraffic)
	authed("POST /api/users/{id}/install-links", s.handleCreateInstallLink)

	// 不需要管理员登录：Caddy 回调（只接受回环来源）与家人用的一次性安装链接
	mux.HandleFunc("GET /caddy/ask", s.handleCaddyAsk)
	mux.HandleFunc("GET /caddy/auth", s.handleCaddyAuth)
	mux.HandleFunc("GET /i/{code}", s.handleInstall)

	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		fail(w, http.StatusNotFound, "接口不存在")
	})
	mux.HandleFunc("/", s.handleStatic)

	return securityHeaders(s.checkOrigin(mux))
}

// ---- 中间件 ----

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// Element Plus 运行时会写内联 style，因此 style-src 需要 'unsafe-inline'；脚本只允许同源
		h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; connect-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// checkOrigin：修改类请求必须带与 Host 一致的 Origin 头（SPEC 10.6），配合 SameSite=Strict 防 CSRF。
func (s *Server) checkOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		origin := r.Header.Get("Origin")
		u, err := url.Parse(origin)
		if origin == "" || err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			fail(w, http.StatusForbidden, "请求来源校验失败")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// requireAdmin 校验会话；allowMustChange 为 false 时，未修改初始密码的管理员会得到 403。
func (s *Server) requireAdmin(allowMustChange bool, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := r.Cookie(cookieName)
		if err != nil {
			fail(w, http.StatusUnauthorized, "请先登录")
			return
		}
		a, err := s.Auth.Verify(c.Value)
		if err != nil {
			if errors.Is(err, auth.ErrUnauthorized) {
				s.clearCookie(w, r)
				fail(w, http.StatusUnauthorized, "登录已失效，请重新登录")
				return
			}
			s.internalError(w, err)
			return
		}
		if a.MustChangePassword && !allowMustChange {
			writeJSON(w, http.StatusForbidden, envelope{Code: http.StatusForbidden, Msg: "请先修改初始密码", Data: map[string]any{"must_change_password": true}})
			return
		}
		h(w, r.WithContext(context.WithValue(r.Context(), adminKey, a)))
	})
}

func adminFrom(r *http.Request) *model.Admin {
	a, _ := r.Context().Value(adminKey).(*model.Admin)
	return a
}

// usersFor 返回带当前管理员与来源 IP 的业务服务，用于审计。
func (s *Server) usersFor(r *http.Request) *usersvc.Service {
	actor := "admin"
	if a := adminFrom(r); a != nil {
		actor = "admin:" + a.Username
	}
	return s.Users.WithActor(actor, clientIP(r))
}

// ---- 工具函数 ----

type envelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data any    `json:"data"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func ok(w http.ResponseWriter, data any) {
	writeJSON(w, http.StatusOK, envelope{Code: 0, Msg: "ok", Data: data})
}

func fail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, envelope{Code: status, Msg: msg})
}

func (s *Server) internalError(w http.ResponseWriter, err error) {
	slog.Error("管理接口内部错误", "err", err)
	fail(w, http.StatusInternalServerError, "服务器内部错误")
}

// handleErr 把业务错误映射为 HTTP 状态码。
func (s *Server) handleErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, usersvc.ErrInvalid), errors.Is(err, auth.ErrInvalid),
		errors.Is(err, auth.ErrWeakPassword), errors.Is(err, auth.ErrSamePassword):
		fail(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrNotFound):
		fail(w, http.StatusNotFound, "记录不存在")
	case errors.Is(err, store.ErrConflict), errors.Is(err, auth.ErrSetupDone):
		fail(w, http.StatusConflict, err.Error())
	case errors.Is(err, auth.ErrBadCredentials):
		fail(w, http.StatusUnauthorized, err.Error())
	case errors.Is(err, auth.ErrBadSetupCode):
		fail(w, http.StatusForbidden, err.Error())
	case errors.Is(err, auth.ErrRateLimited):
		fail(w, http.StatusTooManyRequests, err.Error())
	default:
		s.internalError(w, err)
	}
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes))
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%w: 请求体不是合法的 JSON", usersvc.ErrInvalid)
	}
	return nil
}

func pathID(r *http.Request, name string) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	return id, err == nil && id > 0
}

func pageParams(r *http.Request) (page, size int) {
	page, _ = strconv.Atoi(r.URL.Query().Get("page"))
	size, _ = strconv.Atoi(r.URL.Query().Get("page_size"))
	if page < 1 {
		page = 1
	}
	if size < 1 {
		size = 20
	}
	if size > 100 {
		size = 100
	}
	return
}

func paginate[T any](items []T, page, size int) []T {
	start := (page - 1) * size
	if start >= len(items) {
		return []T{}
	}
	end := min(start+size, len(items))
	return items[start:end]
}

type list struct {
	Items any `json:"items"`
	Total int `json:"total"`
}

// clientIP：直连时取对端 IP；对端是回环（Caddy 反向代理）时取 X-Forwarded-For 最右一项（由 Caddy 追加，可信）。
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Unmap().IsLoopback() {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if last := strings.TrimSpace(parts[len(parts)-1]); last != "" {
				return last
			}
		}
	}
	return host
}

// isHTTPS：直连 TLS，或回环对端（Caddy）声明 X-Forwarded-Proto: https。
func isHTTPS(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback() && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, token string, exp time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: token, Path: "/", Expires: exp, MaxAge: int(time.Until(exp).Seconds()),
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode,
	})
}

func (s *Server) clearCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, Secure: isHTTPS(r), SameSite: http.SameSiteStrictMode})
}

func timePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

// ---- 前端静态文件（SPA） ----

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		fail(w, http.StatusMethodNotAllowed, "不支持的方法")
		return
	}
	if s.Static == nil {
		http.Error(w, "前端尚未构建：请运行 make web 后重新编译", http.StatusServiceUnavailable)
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/")
	if p != "" && !strings.HasSuffix(p, "/") {
		if f, err := s.Static.Open(p); err == nil {
			st, _ := f.Stat()
			f.Close()
			if st != nil && !st.IsDir() {
				if strings.HasPrefix(p, "assets/") {
					w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
				}
				http.ServeFileFS(w, r, s.Static, p)
				return
			}
		}
	}
	// 其余路径交给前端路由
	b, err := fs.ReadFile(s.Static, "index.html")
	if err != nil {
		http.Error(w, "前端尚未构建：请运行 make web 后重新编译", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Write(b)
}
