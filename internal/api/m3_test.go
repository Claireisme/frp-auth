package api

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"frp-auth/internal/store"
	"frp-auth/internal/tlspin"
)

type userRef struct {
	User struct {
		ID int64 `json:"id"`
	} `json:"user"`
}

func (h *harness) rawGet(path string, hdr map[string]string) (int, string, http.Header) {
	h.t.Helper()
	req, _ := http.NewRequest("GET", h.srv.URL+path, nil)
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b), r.Header
}

func TestSummaryAndTraffic(t *testing.T) {
	h := newHarness(t, nil)
	c := h.loggedIn()
	sh := h.server.Cfg.Location
	h.server.Now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, sh) }
	var mom, dad userRef
	c.mustOK("POST", "/api/users", map[string]any{"username": "mom", "monthly_quota_bytes": 1000}).into(t, &mom)
	c.mustOK("POST", "/api/users", map[string]any{"username": "dad"}).into(t, &dad)
	h.st.ApplyTraffic("2026-11-30", []store.TrafficSample{{ProxyName: "mom.ssh", UserID: mom.User.ID, In: 7000}})
	h.st.ApplyTraffic("2026-12-01", []store.TrafficSample{{ProxyName: "mom.ssh", UserID: mom.User.ID, In: 10000, Out: 200}})
	h.st.ApplyTraffic("2026-12-06", []store.TrafficSample{
		{ProxyName: "mom.ssh", UserID: mom.User.ID, In: 10300, Out: 200}, {ProxyName: "dad.web", UserID: dad.User.ID, In: 50, Out: 50}})

	var sum struct {
		UsersTotal     int   `json:"users_total"`
		UsersOverQuota int   `json:"users_overquota"`
		TodayBytes     int64 `json:"today_bytes"`
		MonthBytes     int64 `json:"month_bytes"`
		Daily          []struct {
			Date    string `json:"date"`
			BytesIn int64  `json:"bytes_in"`
		} `json:"daily"`
		TopUsers []struct {
			Username string `json:"username"`
			Bytes    int64  `json:"bytes"`
		} `json:"top_users"`
	}
	c.mustOK("GET", "/api/dashboard/summary", nil).into(t, &sum)
	// 11-30 的游标让 12-01 只记增量 3000+200；12-06 记 300 + dad 100
	if sum.UsersTotal != 2 || sum.TodayBytes != 400 || sum.MonthBytes != 3600 || sum.UsersOverQuota != 1 {
		t.Fatalf("概览统计不符: %+v", sum)
	}
	if len(sum.Daily) != 7 || sum.Daily[0].Date != "2026-11-30" || sum.Daily[6].Date != "2026-12-06" || sum.Daily[0].BytesIn != 7000 {
		t.Fatalf("近 7 天不符: %+v", sum.Daily)
	}
	if len(sum.TopUsers) != 2 || sum.TopUsers[0].Username != "mom" || sum.TopUsers[0].Bytes != 3500 {
		t.Fatalf("排行不符: %+v", sum.TopUsers)
	}

	var tr struct {
		From  string `json:"from"`
		Items []struct {
			Period    string `json:"period"`
			Date      string `json:"date"`
			ProxyName string `json:"proxy_name"`
			BytesIn   int64  `json:"bytes_in"`
		} `json:"items"`
	}
	c.mustOK("GET", "/api/traffic", nil).into(t, &tr)
	if tr.From != "2026-11-07" || len(tr.Items) != 30 {
		t.Fatalf("默认最近 30 天，补全每一天: from=%s n=%d", tr.From, len(tr.Items))
	}
	c.mustOK("GET", "/api/traffic?user_id=1&group=month&by=proxy", nil).into(t, &tr)
	if len(tr.Items) != 2 || tr.Items[0].Period != "2026-11" || tr.Items[1].ProxyName != "mom.ssh" {
		t.Fatalf("按月按代理不符: %+v", tr.Items)
	}
	for _, q := range []string{"?from=2026-13-01", "?from=2026-12-06&to=2026-12-01", "?group=week", "?from=2020-01-01", "?user_id=x"} {
		if r := c.do("GET", "/api/traffic"+q, nil); r.Status != 400 {
			t.Errorf("%s 应 400，实际 %d", q, r.Status)
		}
	}
	var u struct {
		OverQuota bool `json:"over_quota"`
	}
	c.mustOK("GET", "/api/users/1", nil).into(t, &u)
	if !u.OverQuota {
		t.Fatal("用户详情应标记超配额")
	}
}

func TestCaddyEndpoints(t *testing.T) {
	h := newHarness(t, nil)
	c := h.loggedIn()
	c.mustOK("POST", "/api/users", map[string]any{"username": "mom", "subdomains": []string{"mom-nas"},
		"custom_domains": []string{"photos.example.org"}, "allowed_visitor_cidrs": []string{"203.0.113.0/24"}})
	c.mustOK("POST", "/api/users", map[string]any{"username": "dad", "subdomains": []string{"dad-nas"}})

	for d, want := range map[string]int{"mom-nas.home.example.com": 200, "PHOTOS.example.org": 200, "nobody.home.example.com": 404,
		"a.mom-nas.home.example.com": 404, "evil.com": 404, "": 404} {
		if code, _, _ := h.rawGet("/caddy/ask?domain="+d, nil); code != want {
			t.Errorf("ask %q: %d，期望 %d", d, code, want)
		}
	}
	auth := func(host, xff string) int {
		code, _, _ := h.rawGet("/caddy/auth", map[string]string{"X-Forwarded-Host": host, "X-Forwarded-For": xff})
		return code
	}
	if auth("mom-nas.home.example.com", "203.0.113.9") != 200 || auth("photos.example.org", "198.51.100.1, 203.0.113.9") != 200 {
		t.Fatal("白名单内应放行")
	}
	if auth("mom-nas.home.example.com", "198.51.100.1") != 403 || auth("mom-nas.home.example.com", "") != 403 {
		t.Fatal("白名单外或缺少访问者 IP 应拒绝")
	}
	if auth("dad-nas.home.example.com", "198.51.100.1") != 200 || auth("ghost.home.example.com", "1.1.1.1") != 404 {
		t.Fatal("无白名单应放行；未分配域名应 404")
	}
	// 没有 X-Forwarded-Host 时用 Host
	if code, _, _ := h.rawGet("/caddy/auth", map[string]string{"Host": "dad-nas.home.example.com", "X-Forwarded-For": "1.1.1.1"}); code != 200 {
		t.Fatalf("应按 Host 识别: %d", code)
	}
	// 禁用后立即拒绝
	c.mustOK("POST", "/api/users/2/disable", nil)
	if auth("dad-nas.home.example.com", "198.51.100.1") != 403 {
		t.Fatal("禁用后 http 新请求应立即被拒")
	}
	// 非回环来源一律拒绝（不信任转发头）
	for _, p := range []string{"/caddy/auth", "/caddy/ask?domain=mom-nas.home.example.com"} {
		req := httptest.NewRequest("GET", p, nil)
		req.RemoteAddr = "192.0.2.10:5555"
		req.Header.Set("X-Forwarded-For", "127.0.0.1")
		req.Header.Set("X-Forwarded-Host", "mom-nas.home.example.com")
		rec := httptest.NewRecorder()
		h.server.Handler().ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Fatalf("%s 非回环来源应 403，实际 %d", p, rec.Code)
		}
	}
}

func TestInstallLinks(t *testing.T) {
	h := newHarness(t, nil)
	c := h.loggedIn()
	c.mustOK("POST", "/api/users", map[string]any{"username": "mom", "subdomains": []string{"mom-nas"}})
	var link struct {
		Code, Path, Platform string
		ExpireAt             string `json:"expire_at"`
	}
	if r := c.do("POST", "/api/users/1/install-links", map[string]any{"platform": "beos"}); r.Status != 400 {
		t.Fatalf("未知平台应 400: %d", r.Status)
	}
	if r := c.do("POST", "/api/users/1/install-links", map[string]any{"platform": "linux", "examples": []string{"nope"}}); r.Status != 400 {
		t.Fatalf("未知示例应 400: %d", r.Status)
	}
	if r := c.do("POST", "/api/users/9/install-links", map[string]any{"platform": "linux"}); r.Status != 404 {
		t.Fatalf("用户不存在应 404: %d", r.Status)
	}
	c.mustOK("POST", "/api/users/1/install-links", map[string]any{"platform": "linux", "examples": []string{"ssh", "web"}}).into(t, &link)
	if !strings.HasPrefix(link.Path, "/i/") || len(link.Code) < 20 {
		t.Fatalf("链接格式不符: %+v", link)
	}
	// 浏览器打开只显示提示，不消耗
	code, body, _ := h.rawGet(link.Path, map[string]string{"User-Agent": "Mozilla/5.0 WeChat"})
	if code != 200 || !strings.Contains(body, "终端") || strings.Contains(body, "metadatas.token") {
		t.Fatalf("浏览器应看到提示页: %d", code)
	}
	code, body, hdr := h.rawGet(link.Path, map[string]string{"User-Agent": "curl/8.5.0"})
	if code != 200 || !strings.HasPrefix(body, "#!/bin/sh") || !strings.Contains(body, "metadatas.token") ||
		!strings.Contains(body, `subdomain = "mom-nas"`) || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("应下发安装脚本: %d %s", code, body[:min(len(body), 200)])
	}
	if code, _, _ := h.rawGet(link.Path, map[string]string{"User-Agent": "curl/8.5.0"}); code != 410 {
		t.Fatalf("用过一次后应 410: %d", code)
	}
	if code, _, _ := h.rawGet("/i/short", nil); code != 404 {
		t.Fatalf("格式错误应 404: %d", code)
	}

	// Windows 安装包：浏览器下载即消耗
	c.mustOK("POST", "/api/users/1/install-links", map[string]any{"platform": "windows"}).into(t, &link)
	code, body, hdr = h.rawGet(link.Path, map[string]string{"User-Agent": "Mozilla/5.0"})
	if code != 200 || hdr.Get("Content-Type") != "application/zip" || !strings.Contains(hdr.Get("Content-Disposition"), "frpc-mom.zip") {
		t.Fatalf("应下载 zip: %d %v", code, hdr)
	}
	if _, err := zip.NewReader(bytes.NewReader([]byte(body)), int64(len(body))); err != nil {
		t.Fatal("zip 无效")
	}

	// 过期
	c.mustOK("POST", "/api/users/1/install-links", map[string]any{"platform": "docker"}).into(t, &link)
	real := h.server.Now
	h.server.Now = func() time.Time { return real().Add(installLinkTTL + time.Second) }
	if code, _, _ := h.rawGet(link.Path, map[string]string{"User-Agent": "curl/8"}); code != 410 {
		t.Fatalf("过期后应 410: %d", code)
	}
	h.server.Now = real

	// 重置 token 后未使用的链接作废
	c.mustOK("POST", "/api/users/1/install-links", map[string]any{"platform": "docker"}).into(t, &link)
	c.mustOK("POST", "/api/users/1/reset-token", nil)
	if code, _, _ := h.rawGet(link.Path, map[string]string{"User-Agent": "curl/8"}); code != 410 {
		t.Fatalf("重置 token 后旧链接应 410: %d", code)
	}

	// 审计中不含下载码与 token
	logs, _, _ := h.st.QueryAudit(store.AuditFilter{Limit: 100})
	used := 0
	for _, l := range logs {
		if strings.Contains(l.Detail, link.Code) || strings.Contains(l.Detail, "token\":\"") {
			t.Fatalf("审计泄露敏感信息: %s", l.Detail)
		}
		if l.Action == "install_link_used" {
			used++
		}
	}
	if used != 2 {
		t.Fatalf("应有 2 条使用记录，实际 %d", used)
	}
}

// IP 模式：安装链接响应带公钥指纹，下发的脚本按指纹下载；设置页显示证书指纹，默认类型不含 http
func TestInstallLinksIPMode(t *testing.T) {
	h := newHarness(t, nil)
	h.server.Cfg.Pins = &tlspin.Pins{PubKey: "sha256//pin=", CertSHA256: strings.Repeat("0A", 32)}
	h.server.Cfg.Frps.HTTPProxies = false
	c := h.loggedIn()
	var st struct {
		DefaultTypes []string `json:"default_types"`
		HTTPProxies  bool     `json:"http_proxies"`
		Fingerprint  string
	}
	c.mustOK("GET", "/api/settings", nil).into(t, &st)
	if st.HTTPProxies || strings.Join(st.DefaultTypes, ",") != "tcp,udp" || !strings.HasPrefix(st.Fingerprint, "0A:0A:") {
		t.Fatalf("IP 模式设置不符: %+v", st)
	}
	c.mustOK("POST", "/api/users", map[string]any{"username": "mom"})
	var link struct {
		Path, Pin, Fingerprint string
	}
	c.mustOK("POST", "/api/users/1/install-links", map[string]any{"platform": "linux"}).into(t, &link)
	if link.Pin != "sha256//pin=" || link.Fingerprint == "" {
		t.Fatalf("响应应带指纹: %+v", link)
	}
	_, body, _ := h.rawGet(link.Path, map[string]string{"User-Agent": "curl/8.5.0"})
	if !strings.Contains(body, `PIN="sha256//pin="`) {
		t.Fatal("脚本应带公钥指纹")
	}
}
