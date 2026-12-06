package api

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"frp-auth/internal/policy"
)

// /caddy/* 只给同机的 Caddy 调用：只看 TCP 对端是否为回环地址，不信任任何转发头。
func isLoopbackPeer(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func plain(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write([]byte(msg + "\n"))
}

// ownerOfHost 按 Host 找到分配了该域名的用户。
func (s *Server) ownerOfHost(host string) *policy.UserState {
	key, isSub := policy.HostOwnerKey(host, s.Cfg.Frps.SubdomainHost)
	if key == "" {
		return nil
	}
	if isSub {
		return s.Cache.OwnerOfSubdomain(key)
	}
	return s.Cache.OwnerOfCustomDomain(key)
}

// handleCaddyAsk：GET /caddy/ask?domain=，Caddy 按需签证书前询问。只为已分配给某个用户的域名签证书，
// 防止有人用任意子域名耗尽证书签发额度。账号是否禁用不影响签证书。
func (s *Server) handleCaddyAsk(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackPeer(r) {
		plain(w, http.StatusForbidden, "forbidden")
		return
	}
	if s.Cache == nil {
		plain(w, http.StatusServiceUnavailable, "not ready")
		return
	}
	d := r.URL.Query().Get("domain")
	if d == "" || s.ownerOfHost(d) == nil {
		plain(w, http.StatusNotFound, "domain not assigned")
		return
	}
	plain(w, http.StatusOK, "ok")
}

// handleCaddyAuth：Caddy forward_auth，补上 http 代理不触发 NewUserConn 的缺口（SPEC 5.7）。
// 按 Host 找到所属用户，检查账号状态与访问者 IP 白名单；只读内存缓存。
// 2xx 放行；其他状态码由 Caddy 原样返回给访问者。
func (s *Server) handleCaddyAuth(w http.ResponseWriter, r *http.Request) {
	if !isLoopbackPeer(r) {
		plain(w, http.StatusForbidden, "forbidden")
		return
	}
	if s.Cache == nil {
		plain(w, http.StatusServiceUnavailable, "service unavailable")
		return
	}
	host := r.Header.Get("X-Forwarded-Host")
	if host == "" {
		host = r.Host
	}
	u := s.ownerOfHost(host)
	if u == nil {
		plain(w, http.StatusNotFound, "site not found")
		return
	}
	// Caddy 对不受信任的上游会重写 X-Forwarded-For 为真实对端，取最右一项
	ip := ""
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		parts := strings.Split(xff, ",")
		ip = strings.TrimSpace(parts[len(parts)-1])
	}
	if ip == "" {
		// 拿不到访问者 IP 时 fail-closed
		plain(w, http.StatusForbidden, "access denied")
		return
	}
	if err := policy.CheckVisitor(u, ip, s.Now()); err != nil {
		var rj *policy.Reject
		if !errors.As(err, &rj) {
			slog.Error("forward_auth 内部错误", "err", err)
		}
		slog.Debug("拒绝 http 访问", "user", u.Username, "host", host, "ip", ip, "reason", err.Error())
		plain(w, http.StatusForbidden, "access denied")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
}
