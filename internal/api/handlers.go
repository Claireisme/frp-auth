package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"frp-auth/internal/config"
	"frp-auth/internal/frpsapi"
	"frp-auth/internal/model"
	"frp-auth/internal/policy"
	"frp-auth/internal/store"
	"frp-auth/internal/usersvc"
)

// ---- 首次设置与登录 ----

func (s *Server) handleSetupStatus(w http.ResponseWriter, r *http.Request) {
	need, err := s.Auth.NeedsSetup()
	if err != nil {
		s.internalError(w, err)
		return
	}
	ok(w, map[string]any{"needs_setup": need})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code     string `json:"code"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(r, &body); err != nil {
		s.handleErr(w, err)
		return
	}
	a, err := s.Auth.Setup(strings.ToUpper(strings.TrimSpace(body.Code)), body.Username, body.Password, clientIP(r))
	if err != nil {
		s.handleErr(w, err)
		return
	}
	s.auditAdmin(a, r, "admin_setup")
	s.startSession(w, r, a)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(r, &body); err != nil {
		s.handleErr(w, err)
		return
	}
	a, err := s.Auth.Login(body.Username, body.Password, clientIP(r))
	if err != nil {
		s.handleErr(w, err)
		return
	}
	s.auditAdmin(a, r, "admin_login")
	s.startSession(w, r, a)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, a *model.Admin) {
	tok, exp, err := s.Auth.IssueToken(a)
	if err != nil {
		s.internalError(w, err)
		return
	}
	s.setCookie(w, r, tok, exp)
	ok(w, adminJSON(a))
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	s.clearCookie(w, r)
	ok(w, nil)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	ok(w, adminJSON(adminFrom(r)))
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var body struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decode(r, &body); err != nil {
		s.handleErr(w, err)
		return
	}
	a, err := s.Auth.ChangePassword(adminFrom(r), body.OldPassword, body.NewPassword, clientIP(r))
	if err != nil {
		s.handleErr(w, err)
		return
	}
	s.auditAdmin(a, r, "admin_password")
	// 旧会话全部失效，给当前浏览器换发新会话
	s.startSession(w, r, a)
}

func adminJSON(a *model.Admin) map[string]any {
	return map[string]any{"id": a.ID, "username": a.Username, "must_change_password": a.MustChangePassword}
}

func (s *Server) auditAdmin(a *model.Admin, r *http.Request, action string) {
	_ = s.Store.InsertAudit(model.AuditLog{Time: s.Now(), Actor: "admin:" + a.Username, Action: action, IP: clientIP(r)})
}

// ---- 服务器信息与设置 ----

func (s *Server) handleServerInfo(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{"reachable": false, "tested_versions": frpsapi.TestedVersions}
	if s.Frps == nil {
		data["error"] = "未配置 frps Dashboard"
		ok(w, data)
		return
	}
	info, err := s.Frps.ServerInfo(r.Context())
	if err != nil {
		data["error"] = err.Error()
		ok(w, data)
		return
	}
	data["reachable"] = true
	data["tested"] = frpsapi.IsTested(info.Version)
	data["info"] = info
	ok(w, data)
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	c := s.Cfg
	ok(w, map[string]any{
		"public_addr":        c.Frps.PublicAddr,
		"bind_port":          c.Frps.BindPort,
		"subdomain_host":     c.Frps.SubdomainHost,
		"allow_ports":        c.Frps.AllowPorts,
		"default_port_block": c.Frps.DefaultPortBlock,
		"tls":                c.Frps.TLS,
		"timezone":           c.Timezone,
		"version":            s.Version,
		"frp_tested":         frpsapi.TestedVersions,
		"all_proxy_types":    model.AllProxyTypes,
		"default_types":      model.DefaultTypes(c.Frps.HTTPProxies),
		"http_proxies":       c.Frps.HTTPProxies,
		"fingerprint":        fingerprint(c),
	})
}

// ---- 用户 ----

type userJSON struct {
	ID                  int64     `json:"id"`
	Username            string    `json:"username"`
	DisplayName         string    `json:"display_name"`
	Status              string    `json:"status"`
	Expired             bool      `json:"expired"`
	OverQuota           bool      `json:"over_quota"`
	ExpireAt            *string   `json:"expire_at"`
	PortMin             int       `json:"port_min"`
	PortMax             int       `json:"port_max"`
	MaxProxies          int       `json:"max_proxies"`
	AllowedTypes        []string  `json:"allowed_types"`
	BandwidthLimit      string    `json:"bandwidth_limit"`
	MonthlyQuotaBytes   int64     `json:"monthly_quota_bytes"`
	AllowedVisitorCIDRs []string  `json:"allowed_visitor_cidrs"`
	Note                string    `json:"note"`
	LastLoginAt         *string   `json:"last_login_at"`
	LastLoginIP         string    `json:"last_login_ip"`
	CreatedAt           string    `json:"created_at"`
	UpdatedAt           string    `json:"updated_at"`
	OnlineProxies       int       `json:"online_proxies"`
	MonthTrafficBytes   int64     `json:"month_traffic_bytes"`
	Domains             []domJSON `json:"domains,omitempty"`
}

type domJSON struct {
	ID    int64  `json:"id"`
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (s *Server) toUserJSON(u *model.User, monthTraffic map[int64]int64) userJSON {
	j := userJSON{
		ID: u.ID, Username: u.Username, DisplayName: u.DisplayName, Status: u.Status,
		Expired:  u.ExpireAt != nil && !s.Now().Before(*u.ExpireAt),
		ExpireAt: timePtr(u.ExpireAt), PortMin: u.PortMin, PortMax: u.PortMax, MaxProxies: u.MaxProxies,
		AllowedTypes: nonNil(u.AllowedTypes), BandwidthLimit: u.BandwidthLimit, MonthlyQuotaBytes: u.MonthlyQuotaBytes,
		AllowedVisitorCIDRs: nonNil(u.AllowedVisitorCIDRs), Note: u.Note, LastLoginAt: timePtr(u.LastLoginAt),
		LastLoginIP: u.LastLoginIP, CreatedAt: u.CreatedAt.UTC().Format(time.RFC3339), UpdatedAt: u.UpdatedAt.UTC().Format(time.RFC3339),
		MonthTrafficBytes: monthTraffic[u.ID],
		OverQuota:         policy.IsOverQuota(u.MonthlyQuotaBytes, monthTraffic[u.ID]),
	}
	if s.Cache != nil {
		j.OnlineProxies = s.Cache.OnlineCount(u.Username)
	}
	return j
}

// monthRange 返回本月第一天与最后一天（配置时区）。
func (s *Server) monthRange() (string, string) {
	return policy.MonthRange(s.Now(), s.Cfg.Location)
}

func (s *Server) monthTraffic() (map[int64]int64, error) {
	from, to := s.monthRange()
	return s.Store.MonthTrafficByUser(from, to)
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.Store.ListUsers()
	if err != nil {
		s.internalError(w, err)
		return
	}
	traffic, err := s.monthTraffic()
	if err != nil {
		s.internalError(w, err)
		return
	}
	q := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	status := r.URL.Query().Get("status")
	var items []userJSON
	for _, u := range users {
		if q != "" && !strings.Contains(strings.ToLower(u.Username), q) && !strings.Contains(strings.ToLower(u.DisplayName), q) {
			continue
		}
		j := s.toUserJSON(u, traffic)
		switch status {
		case "":
		case "expired":
			if !j.Expired {
				continue
			}
		default:
			if u.Status != status {
				continue
			}
		}
		items = append(items, j)
	}
	page, size := pageParams(r)
	ok(w, list{Items: paginate(items, page, size), Total: len(items)})
}

func (s *Server) loadUser(w http.ResponseWriter, r *http.Request) (*model.User, bool) {
	id, valid := pathID(r, "id")
	if !valid {
		fail(w, http.StatusBadRequest, "用户 ID 无效")
		return nil, false
	}
	u, err := s.Store.GetUser(id)
	if err != nil {
		s.handleErr(w, err)
		return nil, false
	}
	return u, true
}

func (s *Server) userDetail(w http.ResponseWriter, u *model.User) {
	traffic, err := s.monthTraffic()
	if err != nil {
		s.internalError(w, err)
		return
	}
	j := s.toUserJSON(u, traffic)
	ds, err := s.Store.ListDomains(u.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	j.Domains = []domJSON{}
	for _, d := range ds {
		j.Domains = append(j.Domains, domJSON{ID: d.ID, Kind: d.Kind, Value: d.Value})
	}
	ok(w, j)
}

func (s *Server) handleGetUser(w http.ResponseWriter, r *http.Request) {
	if u, valid := s.loadUser(w, r); valid {
		s.userDetail(w, u)
	}
}

// userBody 是创建 / 修改用户的请求体（SPEC 第 6 节），subdomains / custom_domains 仅创建时可选。
type userBody struct {
	Username            string   `json:"username"`
	DisplayName         string   `json:"display_name"`
	Status              string   `json:"status"`
	ExpireAt            *string  `json:"expire_at"`
	PortMin             int      `json:"port_min"`
	PortMax             int      `json:"port_max"`
	MaxProxies          int      `json:"max_proxies"`
	AllowedTypes        []string `json:"allowed_types"`
	BandwidthLimit      string   `json:"bandwidth_limit"`
	MonthlyQuotaBytes   int64    `json:"monthly_quota_bytes"`
	AllowedVisitorCIDRs []string `json:"allowed_visitor_cidrs"`
	Note                string   `json:"note"`
	Subdomains          []string `json:"subdomains"`
	CustomDomains       []string `json:"custom_domains"`
}

func (b *userBody) params() (usersvc.Params, error) {
	p := usersvc.Params{
		DisplayName: strings.TrimSpace(b.DisplayName), Status: b.Status, PortMin: b.PortMin, PortMax: b.PortMax,
		MaxProxies: b.MaxProxies, AllowedTypes: b.AllowedTypes, BandwidthLimit: strings.TrimSpace(b.BandwidthLimit),
		MonthlyQuotaBytes: b.MonthlyQuotaBytes, AllowedVisitorCIDRs: b.AllowedVisitorCIDRs, Note: b.Note,
	}
	if b.ExpireAt != nil && *b.ExpireAt != "" {
		t, err := time.Parse(time.RFC3339, *b.ExpireAt)
		if err != nil {
			return p, fmt.Errorf("%w: expire_at 应为 RFC3339 时间", usersvc.ErrInvalid)
		}
		p.ExpireAt = &t
	}
	return p, nil
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var b userBody
	if err := decode(r, &b); err != nil {
		s.handleErr(w, err)
		return
	}
	p, err := b.params()
	if err != nil {
		s.handleErr(w, err)
		return
	}
	u, token, err := s.usersFor(r).Create(usersvc.CreateParams{
		Params: p, Username: strings.TrimSpace(b.Username), Subdomains: b.Subdomains, CustomDomains: b.CustomDomains,
	})
	if err != nil {
		s.handleErr(w, err)
		return
	}
	j := s.toUserJSON(u, nil)
	// 明文 token 只在这里返回一次
	ok(w, map[string]any{"user": j, "token": token})
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	id, valid := pathID(r, "id")
	if !valid {
		fail(w, http.StatusBadRequest, "用户 ID 无效")
		return
	}
	var b userBody
	if err := decode(r, &b); err != nil {
		s.handleErr(w, err)
		return
	}
	p, err := b.params()
	if err != nil {
		s.handleErr(w, err)
		return
	}
	u, err := s.usersFor(r).Update(id, p)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	s.userDetail(w, u)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, valid := pathID(r, "id")
	if !valid {
		fail(w, http.StatusBadRequest, "用户 ID 无效")
		return
	}
	if err := s.usersFor(r).Delete(id); err != nil {
		s.handleErr(w, err)
		return
	}
	ok(w, nil)
}

func (s *Server) handleSetStatus(status string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, valid := pathID(r, "id")
		if !valid {
			fail(w, http.StatusBadRequest, "用户 ID 无效")
			return
		}
		if err := s.usersFor(r).SetStatus(id, status); err != nil {
			s.handleErr(w, err)
			return
		}
		u, err := s.Store.GetUser(id)
		if err != nil {
			s.handleErr(w, err)
			return
		}
		s.userDetail(w, u)
	}
}

func (s *Server) handleResetToken(w http.ResponseWriter, r *http.Request) {
	id, valid := pathID(r, "id")
	if !valid {
		fail(w, http.StatusBadRequest, "用户 ID 无效")
		return
	}
	tok, err := s.usersFor(r).ResetToken(id)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	ok(w, map[string]any{"token": tok})
}

// ---- 域名 ----

func (s *Server) handleListDomains(w http.ResponseWriter, r *http.Request) {
	u, valid := s.loadUser(w, r)
	if !valid {
		return
	}
	ds, err := s.Store.ListDomains(u.ID)
	if err != nil {
		s.internalError(w, err)
		return
	}
	out := []domJSON{}
	for _, d := range ds {
		out = append(out, domJSON{ID: d.ID, Kind: d.Kind, Value: d.Value})
	}
	ok(w, out)
}

func (s *Server) handleAddDomain(w http.ResponseWriter, r *http.Request) {
	id, valid := pathID(r, "id")
	if !valid {
		fail(w, http.StatusBadRequest, "用户 ID 无效")
		return
	}
	var b struct {
		Kind  string `json:"kind"`
		Value string `json:"value"`
	}
	if err := decode(r, &b); err != nil {
		s.handleErr(w, err)
		return
	}
	d, err := s.usersFor(r).AddDomain(id, b.Kind, b.Value)
	if err != nil {
		s.handleErr(w, err)
		return
	}
	ok(w, domJSON{ID: d.ID, Kind: d.Kind, Value: d.Value})
}

func (s *Server) handleDeleteDomain(w http.ResponseWriter, r *http.Request) {
	id, v1 := pathID(r, "id")
	did, v2 := pathID(r, "domainId")
	if !v1 || !v2 {
		fail(w, http.StatusBadRequest, "ID 无效")
		return
	}
	if err := s.usersFor(r).RemoveDomain(id, did); err != nil {
		s.handleErr(w, err)
		return
	}
	ok(w, nil)
}

// ---- frpc 配置下载 ----

func (s *Server) handleFrpcConfig(w http.ResponseWriter, r *http.Request) {
	u, valid := s.loadUser(w, r)
	if !valid {
		return
	}
	var examples []string
	for _, e := range strings.Split(r.URL.Query().Get("example"), ",") {
		if e = strings.TrimSpace(e); e != "" {
			examples = append(examples, e)
		}
	}
	b, err := s.Users.RenderConfig(u.ID, examples, s.Now())
	if err != nil {
		s.handleErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="frpc-%s.toml"`, u.Username))
	}
	w.Write(b)
}

// ---- 代理 ----

type proxyJSON struct {
	ID            int64   `json:"id"`
	UserID        int64   `json:"user_id"`
	Username      string  `json:"username"`
	DisplayName   string  `json:"display_name"`
	Name          string  `json:"name"`
	Type          string  `json:"type"`
	RemotePort    int     `json:"remote_port"`
	Subdomain     string  `json:"subdomain"`
	CustomDomains string  `json:"custom_domains"`
	Online        bool    `json:"online"`
	LastStartAt   *string `json:"last_start_at"`
	LastCloseAt   *string `json:"last_close_at"`
	TodayTraffic  int64   `json:"today_traffic_bytes"`
}

func (s *Server) handleListProxies(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	uid, _ := strconv.ParseInt(q.Get("user_id"), 10, 64)
	ps, err := s.Store.ListProxies(uid)
	if err != nil {
		s.internalError(w, err)
		return
	}
	users, err := s.Store.ListUsers()
	if err != nil {
		s.internalError(w, err)
		return
	}
	byID := map[int64]*model.User{}
	for _, u := range users {
		byID[u.ID] = u
	}
	today, err := s.Store.TrafficByProxyOn(s.Now().In(s.Cfg.Location).Format("2006-01-02"))
	if err != nil {
		s.internalError(w, err)
		return
	}
	items := []proxyJSON{}
	for _, p := range ps {
		if t := q.Get("type"); t != "" && p.Type != t {
			continue
		}
		if o := q.Get("online"); o != "" && strconv.FormatBool(p.Online) != o {
			continue
		}
		j := proxyJSON{ID: p.ID, UserID: p.UserID, Name: p.Name, Type: p.Type, RemotePort: p.RemotePort,
			Subdomain: p.Subdomain, CustomDomains: p.CustomDomains, Online: p.Online,
			LastStartAt: timePtr(p.LastStartAt), LastCloseAt: timePtr(p.LastCloseAt), TodayTraffic: today[p.Name]}
		if u := byID[p.UserID]; u != nil {
			j.Username, j.DisplayName = u.Username, u.DisplayName
		}
		items = append(items, j)
	}
	// 在线的排在前面
	sort.SliceStable(items, func(i, j int) bool { return items[i].Online && !items[j].Online })
	page, size := pageParams(r)
	ok(w, list{Items: paginate(items, page, size), Total: len(items)})
}

// ---- 审计日志 ----

type logJSON struct {
	ID       int64           `json:"id"`
	Time     string          `json:"time"`
	Actor    string          `json:"actor"`
	UserID   *int64          `json:"user_id"`
	Username string          `json:"username"`
	Action   string          `json:"action"`
	Detail   json.RawMessage `json:"detail"`
	IP       string          `json:"ip"`
}

func (s *Server) handleListLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, size := pageParams(r)
	f := store.AuditFilter{Action: q.Get("action"), Offset: (page - 1) * size, Limit: size}
	f.UserID, _ = strconv.ParseInt(q.Get("user_id"), 10, 64)
	for name, dst := range map[string]**time.Time{"from": &f.From, "to": &f.To} {
		if v := q.Get(name); v != "" {
			t, err := time.Parse(time.RFC3339, v)
			if err != nil {
				fail(w, http.StatusBadRequest, name+" 应为 RFC3339 时间")
				return
			}
			*dst = &t
		}
	}
	logs, total, err := s.Store.QueryAudit(f)
	if err != nil {
		s.internalError(w, err)
		return
	}
	users, err := s.Store.ListUsers()
	if err != nil {
		s.internalError(w, err)
		return
	}
	names := map[int64]string{}
	for _, u := range users {
		names[u.ID] = u.Username
	}
	items := []logJSON{}
	for _, l := range logs {
		j := logJSON{ID: l.ID, Time: l.Time.UTC().Format(time.RFC3339), Actor: l.Actor, UserID: l.UserID,
			Action: l.Action, Detail: json.RawMessage(l.Detail), IP: l.IP}
		if !json.Valid(j.Detail) {
			j.Detail = json.RawMessage("{}")
		}
		if l.UserID != nil {
			j.Username = names[*l.UserID]
		}
		items = append(items, j)
	}
	ok(w, list{Items: items, Total: total})
}

// fingerprint 返回 IP 模式下管理面板自签证书的 SHA-256 指纹（AB:CD:...），域名模式为空。
func fingerprint(c *config.Config) string {
	if c.Pins == nil {
		return ""
	}
	return c.Pins.Fingerprint()
}
