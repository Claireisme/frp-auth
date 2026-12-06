package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"frp-auth/internal/auth"
	"frp-auth/internal/cache"
	"frp-auth/internal/config"
	"frp-auth/internal/crypto"
	"frp-auth/internal/frpsapi"
	"frp-auth/internal/model"
	"frp-auth/internal/store"
	"frp-auth/internal/usersvc"
)

type harness struct {
	t       *testing.T
	srv     *httptest.Server
	st      *store.Store
	auth    *auth.Manager
	cache   *cache.Cache
	server  *Server
	code    string
	changes int
}

func newHarness(t *testing.T, static fstest.MapFS) *harness {
	t.Helper()
	t.Setenv("FRP_AUTH_SECURITY_SECRET_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("FRP_AUTH_FRPS_ALLOW_PORTS", "10000-10299")
	t.Setenv("FRP_AUTH_FRPS_SUBDOMAIN_HOST", "home.example.com")
	t.Setenv("FRP_AUTH_FRPS_PUBLIC_ADDR", "frp.example.com")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	keys, _ := crypto.DeriveKeys(cfg.SecretKey)
	h := &harness{t: t, st: st, auth: auth.NewManager(st, keys.JWT), cache: cache.New()}
	svc := &usersvc.Service{Cfg: cfg, Store: st, Keys: keys, Actor: "admin"}
	svc.OnChange = func() {
		h.changes++
		users, _ := st.ListUsers()
		ds, _ := st.ListAllDomains()
		h.cache.Load(users, ds)
	}
	h.code, _ = h.auth.EnsureSetupCode()
	s := &Server{Cfg: cfg, Store: st, Auth: h.auth, Users: svc, Cache: h.cache, Version: "test"}
	if static != nil {
		s.Static = static
	}
	h.server = s
	h.srv = httptest.NewServer(s.Handler())
	t.Cleanup(h.srv.Close)
	return h
}

type client struct {
	h      *harness
	c      *http.Client
	origin string
}

func (h *harness) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{h: h, c: &http.Client{Jar: jar}, origin: h.srv.URL}
}

type resp struct {
	Status int
	Code   int             `json:"code"`
	Msg    string          `json:"msg"`
	Data   json.RawMessage `json:"data"`
	Raw    string
	Header http.Header
}

func (c *client) do(method, path string, body any) resp {
	c.h.t.Helper()
	var rd io.Reader
	if body != nil {
		if s, ok := body.(string); ok {
			rd = strings.NewReader(s)
		} else {
			b, _ := json.Marshal(body)
			rd = strings.NewReader(string(b))
		}
	}
	req, _ := http.NewRequest(method, c.h.srv.URL+path, rd)
	if c.origin != "" {
		req.Header.Set("Origin", c.origin)
	}
	req.Header.Set("Content-Type", "application/json")
	r, err := c.c.Do(req)
	if err != nil {
		c.h.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	out := resp{Status: r.StatusCode, Raw: string(b), Header: r.Header}
	_ = json.Unmarshal(b, &out)
	return out
}

func (r resp) into(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Data, v); err != nil {
		t.Fatalf("解析 data 失败: %v (%s)", err, r.Raw)
	}
}

func (c *client) mustOK(method, path string, body any) resp {
	c.h.t.Helper()
	r := c.do(method, path, body)
	if r.Status != 200 || r.Code != 0 {
		c.h.t.Fatalf("%s %s 期望成功，实际 %d %s", method, path, r.Status, r.Raw)
	}
	return r
}

// loggedIn 完成首次设置并返回已登录的客户端。
func (h *harness) loggedIn() *client {
	c := h.client()
	c.mustOK("POST", "/api/setup", map[string]string{"code": strings.ToLower(h.code), "username": "root", "password": "password123"})
	return c
}

var authedRoutes = [][2]string{
	{"GET", "/api/auth/me"}, {"PUT", "/api/auth/password"},
	{"GET", "/api/server/info"}, {"GET", "/api/settings"},
	{"GET", "/api/users"}, {"POST", "/api/users"}, {"GET", "/api/users/1"}, {"PUT", "/api/users/1"},
	{"DELETE", "/api/users/1"}, {"POST", "/api/users/1/enable"}, {"POST", "/api/users/1/disable"},
	{"POST", "/api/users/1/reset-token"}, {"GET", "/api/users/1/domains"}, {"POST", "/api/users/1/domains"},
	{"DELETE", "/api/users/1/domains/1"}, {"GET", "/api/users/1/frpc.toml"},
	{"GET", "/api/proxies"}, {"GET", "/api/logs"},
	{"GET", "/api/dashboard/summary"}, {"GET", "/api/traffic"}, {"POST", "/api/users/1/install-links"},
}

func TestUnauthenticatedReturns401(t *testing.T) {
	h := newHarness(t, nil)
	c := h.client()
	for _, rt := range authedRoutes {
		if r := c.do(rt[0], rt[1], "{}"); r.Status != 401 || r.Code != 401 {
			t.Errorf("%s %s 未登录应返回 401，实际 %d", rt[0], rt[1], r.Status)
		}
	}
	// 伪造 / 过期 cookie 同样 401
	u, _ := http.NewRequest("GET", h.srv.URL, nil)
	c.c.Jar.SetCookies(u.URL, []*http.Cookie{{Name: cookieName, Value: "forged"}})
	if r := c.do("GET", "/api/users", nil); r.Status != 401 {
		t.Fatalf("伪造 cookie 应 401，实际 %d", r.Status)
	}
}

func TestSetupLoginAndPassword(t *testing.T) {
	h := newHarness(t, nil)
	c := h.client()
	var st struct {
		NeedsSetup bool `json:"needs_setup"`
	}
	c.mustOK("GET", "/api/setup/status", nil).into(t, &st)
	if !st.NeedsSetup {
		t.Fatal("初始应需要设置")
	}
	if r := c.do("POST", "/api/setup", map[string]string{"code": "WRONG123", "username": "root", "password": "password123"}); r.Status != 403 {
		t.Fatalf("错误设置码应 403: %d", r.Status)
	}
	if r := c.do("POST", "/api/setup", map[string]string{"code": h.code, "username": "root", "password": "123"}); r.Status != 400 {
		t.Fatalf("弱密码应 400: %d", r.Status)
	}
	r := c.mustOK("POST", "/api/setup", map[string]string{"code": h.code, "username": "root", "password": "password123"})
	ck := r.Header.Get("Set-Cookie")
	if !strings.Contains(ck, "HttpOnly") || !strings.Contains(ck, "SameSite=Strict") || strings.Contains(ck, "Secure") {
		t.Fatalf("cookie 属性不符（HTTP 下不应带 Secure）: %s", ck)
	}
	c.mustOK("GET", "/api/users", nil)
	if r := h.client().do("POST", "/api/setup", map[string]string{"code": h.code, "username": "x", "password": "password123"}); r.Status != 409 {
		t.Fatalf("已设置后应 409: %d", r.Status)
	}
	c.mustOK("GET", "/api/setup/status", nil).into(t, &st)
	if st.NeedsSetup {
		t.Fatal("设置后不应再需要设置")
	}

	// 登录
	c2 := h.client()
	if r := c2.do("POST", "/api/auth/login", map[string]string{"username": "root", "password": "bad-password"}); r.Status != 401 {
		t.Fatalf("错误密码应 401: %d", r.Status)
	}
	c2.mustOK("POST", "/api/auth/login", map[string]string{"username": "root", "password": "password123"})
	var me map[string]any
	c2.mustOK("GET", "/api/auth/me", nil).into(t, &me)
	if me["username"] != "root" {
		t.Fatal("me 不符")
	}

	// 改密码：c2 改密后，c 的旧会话失效，c2 拿到新会话
	if r := c2.do("PUT", "/api/auth/password", map[string]string{"old_password": "wrong-old", "new_password": "newpassword1"}); r.Status != 401 {
		t.Fatalf("旧密码错误应 401: %d", r.Status)
	}
	c2.mustOK("PUT", "/api/auth/password", map[string]string{"old_password": "password123", "new_password": "newpassword1"})
	c2.mustOK("GET", "/api/users", nil)
	if r := c.do("GET", "/api/users", nil); r.Status != 401 {
		t.Fatalf("改密码后其他会话应失效: %d", r.Status)
	}

	// 退出登录
	c2.mustOK("POST", "/api/auth/logout", nil)
	if r := c2.do("GET", "/api/users", nil); r.Status != 401 {
		t.Fatalf("退出后应 401: %d", r.Status)
	}

	// 登录限流：每 IP 每分钟最多 5 次失败
	c3 := h.client()
	for i := 0; i < 5; i++ {
		c3.do("POST", "/api/auth/login", map[string]string{"username": "root", "password": "bad-password"})
	}
	if r := c3.do("POST", "/api/auth/login", map[string]string{"username": "root", "password": "newpassword1"}); r.Status != 429 {
		t.Fatalf("超过 5 次失败应 429: %d", r.Status)
	}
}

func TestMustChangePassword(t *testing.T) {
	h := newHarness(t, nil)
	h.loggedIn()
	pw, err := auth.ResetPassword(h.st, "root")
	if err != nil {
		t.Fatal(err)
	}
	c := h.client()
	c.mustOK("POST", "/api/auth/login", map[string]string{"username": "root", "password": pw})
	r := c.do("GET", "/api/users", nil)
	if r.Status != 403 || !strings.Contains(r.Raw, "must_change_password") {
		t.Fatalf("未改初始密码时应 403: %d %s", r.Status, r.Raw)
	}
	var me map[string]any
	c.mustOK("GET", "/api/auth/me", nil).into(t, &me)
	if me["must_change_password"] != true {
		t.Fatal("me 应标记 must_change_password")
	}
	c.mustOK("PUT", "/api/auth/password", map[string]string{"old_password": pw, "new_password": "brandnewpass"})
	c.mustOK("GET", "/api/users", nil)
}

func TestOriginCheck(t *testing.T) {
	h := newHarness(t, nil)
	c := h.loggedIn()
	for _, origin := range []string{"", "https://evil.example.com", "not a url"} {
		c.origin = origin
		if r := c.do("POST", "/api/users", map[string]string{"username": "mom"}); r.Status != 403 {
			t.Errorf("Origin %q 应被拒: %d", origin, r.Status)
		}
	}
	c.origin = h.srv.URL
	c.mustOK("POST", "/api/users", map[string]string{"username": "mom"})
	// GET 不校验 Origin
	c.origin = ""
	c.mustOK("GET", "/api/users", nil)
}

type userResp struct {
	ID                int64    `json:"id"`
	Username          string   `json:"username"`
	DisplayName       string   `json:"display_name"`
	Status            string   `json:"status"`
	Expired           bool     `json:"expired"`
	PortMin           int      `json:"port_min"`
	PortMax           int      `json:"port_max"`
	AllowedTypes      []string `json:"allowed_types"`
	OnlineProxies     int      `json:"online_proxies"`
	MonthTrafficBytes int64    `json:"month_traffic_bytes"`
	Domains           []struct {
		ID    int64  `json:"id"`
		Kind  string `json:"kind"`
		Value string `json:"value"`
	} `json:"domains"`
}

func TestUserCRUD(t *testing.T) {
	h := newHarness(t, nil)
	c := h.loggedIn()

	var created struct {
		User  userResp `json:"user"`
		Token string   `json:"token"`
	}
	c.mustOK("POST", "/api/users", map[string]any{
		"username": "mom", "display_name": "妈妈", "allowed_types": []string{"tcp", "http"},
		"bandwidth_limit": "2MB", "monthly_quota_bytes": 107374182400, "subdomains": []string{"mom-nas"},
	}).into(t, &created)
	if created.Token == "" || created.User.PortMin != 10000 || created.User.Username != "mom" {
		t.Fatalf("创建结果不符: %+v", created)
	}
	if h.cache.Get("mom") == nil {
		t.Fatal("创建后应立即刷新缓存")
	}
	id := created.User.ID
	idp := "/api/users/" + itoa(id)

	// 冲突
	r := c.do("POST", "/api/users", map[string]any{"username": "dad", "port_min": 10050, "port_max": 10150})
	if r.Status != 409 || !strings.Contains(r.Msg, "mom") {
		t.Fatalf("端口重叠应 409 并指出用户: %d %s", r.Status, r.Msg)
	}
	if r := c.do("POST", "/api/users", map[string]any{"username": "mom", "port_min": 10200, "port_max": 10210}); r.Status != 409 {
		t.Fatalf("重复用户名应 409: %d", r.Status)
	}
	if r := c.do("POST", "/api/users", map[string]any{"username": "Bad Name"}); r.Status != 400 {
		t.Fatalf("非法用户名应 400: %d", r.Status)
	}
	if r := c.do("POST", "/api/users", `{bad json`); r.Status != 400 {
		t.Fatalf("非法 JSON 应 400: %d", r.Status)
	}
	if r := c.do("POST", "/api/users", map[string]any{"username": "kid", "expire_at": "tomorrow"}); r.Status != 400 {
		t.Fatalf("非法时间应 400: %d", r.Status)
	}

	var dad struct {
		User userResp `json:"user"`
	}
	c.mustOK("POST", "/api/users", map[string]any{"username": "dad", "display_name": "爸爸", "expire_at": "2020-01-01T00:00:00Z"}).into(t, &dad)

	// 列表筛选
	var l struct {
		Items []userResp `json:"items"`
		Total int        `json:"total"`
	}
	c.mustOK("GET", "/api/users?q=妈", nil).into(t, &l)
	if l.Total != 1 || l.Items[0].Username != "mom" {
		t.Fatalf("按显示名搜索不符: %+v", l)
	}
	c.mustOK("GET", "/api/users?status=expired", nil).into(t, &l)
	if l.Total != 1 || l.Items[0].Username != "dad" || !l.Items[0].Expired {
		t.Fatalf("过期筛选不符: %+v", l)
	}
	c.mustOK("GET", "/api/users?page=2&page_size=1", nil).into(t, &l)
	if l.Total != 2 || len(l.Items) != 1 || l.Items[0].Username != "dad" {
		t.Fatalf("分页不符: %+v", l)
	}
	c.mustOK("GET", "/api/users?page=9", nil).into(t, &l)
	if len(l.Items) != 0 {
		t.Fatal("超出页数应为空")
	}

	// 月流量汇总
	h.st.DB().Exec(`INSERT INTO traffic_daily (proxy_name, date, user_id, bytes_in, bytes_out) VALUES ('mom.a', ?, ?, 100, 50)`,
		time.Now().In(time.FixedZone("CST", 8*3600)).Format("2006-01-02"), id)

	var u userResp
	c.mustOK("GET", idp, nil).into(t, &u)
	if len(u.Domains) != 1 || u.Domains[0].Value != "mom-nas" || u.MonthTrafficBytes != 150 {
		t.Fatalf("详情不符: %+v", u)
	}

	// 修改
	c.mustOK("PUT", idp, map[string]any{"display_name": "妈", "allowed_types": []string{"tcp"}, "port_min": 10000, "port_max": 10049}).into(t, &u)
	if u.DisplayName != "妈" || u.PortMax != 10049 || len(u.AllowedTypes) != 1 || len(u.Domains) != 1 {
		t.Fatalf("修改结果不符: %+v", u)
	}
	if r := c.do("PUT", idp, map[string]any{"port_min": 10000, "port_max": 10150}); r.Status != 409 {
		t.Fatalf("修改端口与 dad 重叠应 409: %d %s", r.Status, r.Raw)
	}
	if r := c.do("PUT", "/api/users/999", map[string]any{}); r.Status != 404 {
		t.Fatalf("不存在应 404: %d", r.Status)
	}
	if r := c.do("GET", "/api/users/abc", nil); r.Status != 400 {
		t.Fatalf("非法 ID 应 400: %d", r.Status)
	}

	// 启用 / 禁用
	c.mustOK("POST", idp+"/disable", nil).into(t, &u)
	if u.Status != "disabled" || h.cache.Get("mom").Status != "disabled" {
		t.Fatal("禁用后状态与缓存应立即更新")
	}
	c.mustOK("POST", idp+"/enable", nil).into(t, &u)
	if u.Status != "active" {
		t.Fatal("启用失败")
	}

	// 域名
	var d struct {
		ID int64 `json:"id"`
	}
	c.mustOK("POST", idp+"/domains", map[string]string{"kind": "custom", "value": "Photos.Example.com"}).into(t, &d)
	if r := c.do("POST", "/api/users/"+itoa(dad.User.ID)+"/domains", map[string]string{"kind": "custom", "value": "photos.example.com"}); r.Status != 409 || !strings.Contains(r.Msg, "mom") {
		t.Fatalf("域名冲突应 409 并指出用户: %d %s", r.Status, r.Msg)
	}
	if r := c.do("POST", idp+"/domains", map[string]string{"kind": "custom", "value": "x.home.example.com"}); r.Status != 400 {
		t.Fatalf("落在子域名后缀下应 400: %d", r.Status)
	}
	var ds []map[string]any
	c.mustOK("GET", idp+"/domains", nil).into(t, &ds)
	if len(ds) != 2 {
		t.Fatalf("域名数应为 2: %v", ds)
	}
	if r := c.do("DELETE", "/api/users/"+itoa(dad.User.ID)+"/domains/"+itoa(d.ID), nil); r.Status != 404 {
		t.Fatalf("不能删除他人域名: %d", r.Status)
	}
	c.mustOK("DELETE", idp+"/domains/"+itoa(d.ID), nil)
	if r := c.do("DELETE", idp+"/domains/x", nil); r.Status != 400 {
		t.Fatal("非法域名 ID 应 400")
	}

	// 配置下载与重置 token
	cfgResp, _ := c.c.Get(h.srv.URL + idp + "/frpc.toml?example=ssh,web&download=1")
	body, _ := io.ReadAll(cfgResp.Body)
	cfgResp.Body.Close()
	if !strings.Contains(string(body), created.Token) || !strings.Contains(cfgResp.Header.Get("Content-Disposition"), "frpc-mom.toml") {
		t.Fatalf("配置下载不符: %s", body)
	}
	if r := c.do("GET", idp+"/frpc.toml?example=ftp", nil); r.Status != 400 {
		t.Fatalf("未知示例应 400: %d", r.Status)
	}
	var tok struct {
		Token string `json:"token"`
	}
	c.mustOK("POST", idp+"/reset-token", nil).into(t, &tok)
	if tok.Token == "" || tok.Token == created.Token {
		t.Fatal("重置 token 失败")
	}
	cfgResp, _ = c.c.Get(h.srv.URL + idp + "/frpc.toml")
	body, _ = io.ReadAll(cfgResp.Body)
	cfgResp.Body.Close()
	if strings.Contains(string(body), created.Token) || !strings.Contains(string(body), tok.Token) {
		t.Fatal("重置后配置应包含新 token")
	}
	if !crypto.VerifyToken(tok.Token, h.cache.Get("mom").TokenHash) {
		t.Fatal("重置后缓存应立即使用新 token")
	}

	// 删除
	c.mustOK("DELETE", idp, nil)
	if r := c.do("DELETE", idp, nil); r.Status != 404 {
		t.Fatalf("重复删除应 404: %d", r.Status)
	}
	if h.cache.Get("mom") != nil {
		t.Fatal("删除后缓存应移除该用户")
	}
	if h.changes < 8 {
		t.Fatalf("缓存刷新次数不足: %d", h.changes)
	}
}

func TestProxiesAndLogs(t *testing.T) {
	h := newHarness(t, nil)
	c := h.loggedIn()
	var created struct {
		User userResp `json:"user"`
	}
	c.mustOK("POST", "/api/users", map[string]any{"username": "mom", "display_name": "妈妈"}).into(t, &created)
	id := created.User.ID
	now := time.Now()
	h.st.UpsertProxyOnline(model.Proxy{UserID: id, Name: "mom.ssh", Type: "tcp", RemotePort: 10000}, now)
	h.st.UpsertProxyOnline(model.Proxy{UserID: id, Name: "mom.web", Type: "http", Subdomain: "mom"}, now)
	h.st.SetProxyOffline("mom.web", now)

	var l struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	c.mustOK("GET", "/api/proxies", nil).into(t, &l)
	if l.Total != 2 || l.Items[0]["name"] != "mom.ssh" || l.Items[0]["display_name"] != "妈妈" {
		t.Fatalf("代理列表不符: %+v", l)
	}
	c.mustOK("GET", "/api/proxies?online=false", nil).into(t, &l)
	if l.Total != 1 || l.Items[0]["name"] != "mom.web" {
		t.Fatalf("在线筛选不符: %+v", l)
	}
	c.mustOK("GET", "/api/proxies?type=tcp&user_id="+itoa(id), nil).into(t, &l)
	if l.Total != 1 {
		t.Fatalf("类型筛选不符: %+v", l)
	}

	h.st.InsertAudit(model.AuditLog{Time: now, Actor: "plugin", UserID: &id, Action: "login_reject", Detail: `{"reason":"x"}`, IP: "1.2.3.4"})
	h.st.InsertAudit(model.AuditLog{Time: now, Actor: "plugin", Action: "login_reject", Detail: `not json`})
	c.mustOK("GET", "/api/logs?action=login_reject", nil).into(t, &l)
	if l.Total != 2 {
		t.Fatalf("动作筛选不符: %+v", l)
	}
	c.mustOK("GET", "/api/logs?user_id="+itoa(id)+"&action=login_reject", nil).into(t, &l)
	if l.Total != 1 || l.Items[0]["username"] != "mom" || l.Items[0]["detail"].(map[string]any)["reason"] != "x" {
		t.Fatalf("用户筛选不符: %+v", l)
	}
	from := now.Add(-time.Minute).UTC().Format(time.RFC3339)
	c.mustOK("GET", "/api/logs?from="+from+"&page_size=1", nil).into(t, &l)
	if len(l.Items) != 1 || l.Total < 3 {
		t.Fatalf("时间筛选与分页不符: %+v", l)
	}
	if r := c.do("GET", "/api/logs?from=yesterday", nil); r.Status != 400 {
		t.Fatal("非法时间应 400")
	}
	// 后台操作写审计，带管理员与 IP
	c.mustOK("GET", "/api/logs?action=user_create", nil).into(t, &l)
	if l.Total != 1 || l.Items[0]["actor"] != "admin:root" || l.Items[0]["ip"] != "127.0.0.1" {
		t.Fatalf("后台审计不符: %+v", l)
	}
}

func TestServerInfoAndSettings(t *testing.T) {
	h := newHarness(t, nil)
	c := h.loggedIn()
	var info map[string]any
	c.mustOK("GET", "/api/server/info", nil).into(t, &info)
	if info["reachable"] != false {
		t.Fatal("未配置 frps 时应不可达")
	}

	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		if u != "admin" || p != "pw" {
			w.WriteHeader(401)
			return
		}
		w.Write([]byte(`{"version":"0.72.0","bindPort":7000,"clientCounts":2,"proxyTypeCount":{"tcp":3}}`))
	}))
	defer fake.Close()
	srv := h.srv.Config.Handler
	_ = srv
	// 重新构造带 frps 客户端的服务
	cfg, _ := config.Load("")
	keys, _ := crypto.DeriveKeys(cfg.SecretKey)
	s := &Server{Cfg: cfg, Store: h.st, Auth: h.auth, Users: &usersvc.Service{Cfg: cfg, Store: h.st, Keys: keys},
		Frps: frpsapi.New(config.DashboardConfig{URL: fake.URL, User: "admin", Password: "pw"})}
	h.srv.Config.Handler = s.Handler()
	c.mustOK("GET", "/api/server/info", nil).into(t, &info)
	if info["reachable"] != true || info["tested"] != true || info["info"].(map[string]any)["clientCounts"].(float64) != 2 {
		t.Fatalf("服务器信息不符: %+v", info)
	}
	s.Frps = frpsapi.New(config.DashboardConfig{URL: fake.URL, User: "admin", Password: "wrong"})
	c.mustOK("GET", "/api/server/info", nil).into(t, &info)
	if info["reachable"] != false || !strings.Contains(info["error"].(string), "认证失败") {
		t.Fatalf("认证失败应提示: %+v", info)
	}

	var st map[string]any
	c.mustOK("GET", "/api/settings", nil).into(t, &st)
	if st["public_addr"] != "frp.example.com" || st["allow_ports"] != "10000-10299" {
		t.Fatalf("设置不符: %+v", st)
	}
}

func TestStaticAndHeaders(t *testing.T) {
	h := newHarness(t, fstest.MapFS{
		"index.html":     {Data: []byte("<html>app</html>")},
		"assets/app.js":  {Data: []byte("console.log(1)")},
		"favicon.svg":    {Data: []byte("<svg/>")},
		"assets/sub/x.j": {Data: []byte("x")},
	})
	get := func(path string) (*http.Response, string) {
		r, err := http.Get(h.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return r, string(b)
	}
	r, body := get("/users/3/edit")
	if body != "<html>app</html>" || r.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("前端路由应返回 index.html: %s", body)
	}
	for _, hd := range []string{"Content-Security-Policy", "X-Frame-Options", "X-Content-Type-Options"} {
		if r.Header.Get(hd) == "" {
			t.Errorf("缺少安全响应头 %s", hd)
		}
	}
	if r.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatal("X-Frame-Options 应为 DENY")
	}
	r, body = get("/assets/app.js")
	if body != "console.log(1)" || !strings.Contains(r.Header.Get("Cache-Control"), "immutable") {
		t.Fatalf("静态资源不符: %s %s", body, r.Header.Get("Cache-Control"))
	}
	if _, body = get("/assets/sub"); body != "<html>app</html>" {
		t.Fatal("目录应回退到 index.html")
	}
	r, _ = get("/api/nothing")
	if r.StatusCode != 404 {
		t.Fatalf("未知接口应 404: %d", r.StatusCode)
	}
	if r, _ = get("/healthz"); r.StatusCode != 200 {
		t.Fatal("healthz 应 200")
	}
	req, _ := http.NewRequest("POST", h.srv.URL+"/whatever", nil)
	req.Header.Set("Origin", h.srv.URL)
	pr, _ := http.DefaultClient.Do(req)
	if pr.StatusCode != 405 {
		t.Fatalf("静态路径 POST 应 405: %d", pr.StatusCode)
	}

	// 未构建前端
	h2 := newHarness(t, nil)
	r, _ = http.Get(h2.srv.URL + "/")
	if r.StatusCode != 503 {
		t.Fatalf("未构建前端应 503: %d", r.StatusCode)
	}
	h3 := newHarness(t, fstest.MapFS{"other.txt": {Data: []byte("x")}})
	r, _ = http.Get(h3.srv.URL + "/")
	if r.StatusCode != 503 {
		t.Fatalf("缺少 index.html 应 503: %d", r.StatusCode)
	}
}

func TestClientIPAndHTTPS(t *testing.T) {
	mk := func(remote, xff, proto string) *http.Request {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		return r
	}
	if ip := clientIP(mk("127.0.0.1:5", "6.6.6.6, 1.2.3.4", "")); ip != "1.2.3.4" {
		t.Fatalf("回环对端应取 XFF 最右项: %s", ip)
	}
	if ip := clientIP(mk("9.9.9.9:5", "1.2.3.4", "")); ip != "9.9.9.9" {
		t.Fatalf("非回环对端不信任 XFF: %s", ip)
	}
	if ip := clientIP(mk("bad", "", "")); ip != "bad" {
		t.Fatal("无法解析时原样返回")
	}
	if !isHTTPS(mk("127.0.0.1:5", "", "https")) || isHTTPS(mk("9.9.9.9:5", "", "https")) || isHTTPS(mk("127.0.0.1:5", "", "")) {
		t.Fatal("isHTTPS 判断不符")
	}
}

func itoa(n int64) string { return strings.TrimSpace(strings.Replace(jsonNum(n), "\n", "", -1)) }

func jsonNum(n int64) string { b, _ := json.Marshal(n); return string(b) }
