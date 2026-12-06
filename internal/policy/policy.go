// Package policy 汇集插件与后台的全部校验规则，均为纯函数，便于表驱动测试。
// 拒绝原因会出现在 frpc 日志里，统一用英文、写清楚具体原因。
package policy

import (
	"fmt"
	"net/netip"
	"slices"
	"sort"
	"strings"
	"time"
)

// Reject 表示规则拒绝，Reason 会原样返回给 frps / frpc。
type Reject struct{ Reason string }

func (r *Reject) Error() string { return r.Reason }

func reject(format string, args ...any) error {
	return &Reject{Reason: fmt.Sprintf(format, args...)}
}

// 固定的拒绝原因
const (
	ReasonUserRequired   = "user is required"
	ReasonInvalidCred    = "invalid user or token"
	ReasonDisabled       = "account disabled"
	ReasonExpired        = "account expired"
	ReasonOverQuota      = "monthly traffic quota exceeded"
	ReasonUnknownAccount = "account not found"
	ReasonTokenReset     = "token has been reset, please use the new config"
)

// UserState 是缓存中一个用户的只读快照。
type UserState struct {
	ID             int64
	Username       string
	TokenHash      string
	Status         string
	ExpireAt       *time.Time
	PortMin        int
	PortMax        int
	MaxProxies     int
	AllowedTypes   map[string]bool
	BandwidthLimit string
	VisitorCIDRs   []netip.Prefix
	Subdomains     map[string]bool
	CustomDomains  map[string]bool
	MonthlyQuota   int64 // 字节，0 表示不限
	OverQuota      bool
}

// CheckStatus 依次检查禁用、过期、超配额，返回第一个命中的原因。
func CheckStatus(u *UserState, now time.Time) error {
	if u == nil {
		return reject(ReasonUnknownAccount)
	}
	if u.Status != "active" {
		return reject(ReasonDisabled)
	}
	if u.ExpireAt != nil && !now.Before(*u.ExpireAt) {
		return reject(ReasonExpired)
	}
	if u.OverQuota {
		return reject(ReasonOverQuota)
	}
	return nil
}

// CheckLogin 校验登录。u 为 nil 表示用户不存在；tokenOK 由调用方用常量时间比较得出。
// 用户不存在与 token 错误返回相同原因，避免泄露用户名是否存在。
func CheckLogin(user string, u *UserState, tokenOK bool, now time.Time) error {
	if user == "" {
		return reject(ReasonUserRequired)
	}
	if u == nil || !tokenOK {
		return reject(ReasonInvalidCred)
	}
	return CheckStatus(u, now)
}

// CheckSession 用于登录之后的回调（Ping / NewWorkConn / NewUserConn）：frps 会附上登录时的 metas，
// 其中的 token 与当前哈希不符说明管理员已重置 token，旧会话应被断开。tokenOK 由调用方常量时间比较得出。
func CheckSession(u *UserState, tokenOK bool, now time.Time) error {
	if err := CheckStatus(u, now); err != nil {
		return err
	}
	if !tokenOK {
		return reject(ReasonTokenReset)
	}
	return nil
}

// FullProxyName 返回 frps 内部的完整代理名 `用户名.代理名`。
// frp v0.72.0 中 frpc 已加好前缀；未带前缀时补上。
func FullProxyName(user, name string) string {
	if user == "" || strings.HasPrefix(name, user+".") {
		return name
	}
	return user + "." + name
}

// NewProxyInput 是 NewProxy 校验需要的全部输入。
type NewProxyInput struct {
	User          *UserState
	ProxyName     string
	ProxyType     string
	RemotePort    int
	Subdomain     string
	CustomDomains []string
	AllowUsers    []string
	Group         string
	// Online 为该用户当前在线代理：完整名称 → 远程端口（无端口为 0）
	Online map[string]int
	// Reserved 为已预占、尚未上线的端口
	Reserved map[int]bool
	Now      time.Time
	// NoHTTP：服务器没有域名（IP 模式），不提供 http / https / tcpmux 代理
	NoHTTP bool
}

// NewProxyResult 是放行时的结果。Patch 为需要改写的 JSON 字段，为空表示原样放行。
type NewProxyResult struct {
	FullName   string
	RemotePort int
	Patch      map[string]any
}

// CheckNewProxy 实现 SPEC 5.3 的全部规则。
func CheckNewProxy(in NewProxyInput) (*NewProxyResult, error) {
	u := in.User
	if err := CheckStatus(u, in.Now); err != nil {
		return nil, err
	}
	res := &NewProxyResult{
		FullName:   FullProxyName(u.Username, in.ProxyName),
		RemotePort: in.RemotePort,
		Patch:      map[string]any{},
	}
	typ := strings.ToLower(in.ProxyType)
	if !u.AllowedTypes[typ] {
		return nil, reject("proxy type %q is not allowed for you, allowed: %s", in.ProxyType, joinKeys(u.AllowedTypes))
	}

	switch typ {
	case "tcp", "udp":
		if in.RemotePort == 0 {
			port, ok := AllocatePort(u.PortMin, u.PortMax, func(p int) bool {
				return in.Reserved[p] || portUsedByOther(in.Online, res.FullName, p)
			})
			if !ok {
				return nil, reject("no free port left in your range %d-%d", u.PortMin, u.PortMax)
			}
			res.RemotePort = port
			res.Patch["remote_port"] = port
		} else if in.RemotePort < u.PortMin || in.RemotePort > u.PortMax {
			return nil, reject("remote port %d not in your range %d-%d", in.RemotePort, u.PortMin, u.PortMax)
		}
	case "http", "https", "tcpmux":
		if in.NoHTTP {
			return nil, reject("proxy type %q is unavailable: this server has no domain (IP mode), use tcp with a remotePort instead", in.ProxyType)
		}
		if in.Subdomain == "" && len(in.CustomDomains) == 0 {
			return nil, reject("subdomain or customDomains is required")
		}
		if in.Subdomain != "" && !u.Subdomains[NormalizeDomain(in.Subdomain)] {
			return nil, reject("subdomain %q is not assigned to you, yours: %s", in.Subdomain, joinKeys(u.Subdomains))
		}
		for _, d := range in.CustomDomains {
			if !u.CustomDomains[NormalizeDomain(d)] {
				return nil, reject("custom domain %q is not assigned to you", d)
			}
		}
	case "stcp", "sudp", "xtcp":
		for _, a := range in.AllowUsers {
			if a != u.Username {
				return nil, reject("allowUsers may only contain yourself (%s), got %q", u.Username, a)
			}
		}
	}

	if in.Group != "" && !strings.HasPrefix(in.Group, u.Username+".") {
		res.Patch["group"] = u.Username + "." + in.Group
	}

	// 同名代理重新注册（断线重连）不重复计数
	count := len(in.Online)
	if _, ok := in.Online[res.FullName]; ok {
		count--
	}
	if u.MaxProxies > 0 && count >= u.MaxProxies {
		return nil, reject("too many proxies: limit is %d", u.MaxProxies)
	}

	if u.BandwidthLimit != "" {
		res.Patch["bandwidth_limit"] = u.BandwidthLimit
		res.Patch["bandwidth_limit_mode"] = "server"
	}
	if len(res.Patch) == 0 {
		res.Patch = nil
	}
	return res, nil
}

func portUsedByOther(online map[string]int, self string, port int) bool {
	for name, p := range online {
		if p == port && name != self {
			return true
		}
	}
	return false
}

// AllocatePort 从 min 往上找第一个未被占用的端口。
func AllocatePort(min, max int, used func(int) bool) (int, bool) {
	for p := min; p <= max; p++ {
		if !used(p) {
			return p, true
		}
	}
	return 0, false
}

// CheckVisitor 实现 SPEC 5.7：账号状态 + 访问者 IP 白名单。
func CheckVisitor(u *UserState, remoteAddr string, now time.Time) error {
	if err := CheckStatus(u, now); err != nil {
		return err
	}
	if len(u.VisitorCIDRs) == 0 {
		return nil
	}
	ip, err := parseRemoteIP(remoteAddr)
	if err != nil {
		return reject("cannot parse visitor address %q", remoteAddr)
	}
	for _, p := range u.VisitorCIDRs {
		if p.Contains(ip) {
			return nil
		}
	}
	return reject("visitor %s is not in the allowed list", ip)
}

func parseRemoteIP(s string) (netip.Addr, error) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), nil
	}
	ip, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, err
	}
	return ip.Unmap(), nil
}

// RemoteIP 从 "ip:port" 中取出 IP 字符串，解析失败时原样返回。
func RemoteIP(addr string) string {
	if ip, err := parseRemoteIP(addr); err == nil {
		return ip.String()
	}
	return addr
}

func joinKeys(m map[string]bool) string {
	if len(m) == 0 {
		return "(none)"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return strings.Join(keys, ",")
}

// NewSet 把列表转为集合（键做小写化处理）。
func NewSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[strings.ToLower(strings.TrimSpace(s))] = true
	}
	return m
}

// HasType 判断类型是否在列表中。
func HasType(types []string, t string) bool { return slices.Contains(types, t) }
