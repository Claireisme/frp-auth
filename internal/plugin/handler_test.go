package plugin

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"frp-auth/internal/cache"
	"frp-auth/internal/crypto"
	"frp-auth/internal/model"
	"frp-auth/internal/policy"
)

type fakeRecorder struct {
	mu      sync.Mutex
	delay   time.Duration
	audits  []model.AuditLog
	online  []model.Proxy
	offline []string
	logins  int
}

func (f *fakeRecorder) LoginOK(int64, string, time.Time) {
	time.Sleep(f.delay)
	f.mu.Lock()
	f.logins++
	f.mu.Unlock()
}
func (f *fakeRecorder) Audit(l model.AuditLog) {
	f.mu.Lock()
	f.audits = append(f.audits, l)
	f.mu.Unlock()
}
func (f *fakeRecorder) ProxyOnline(p model.Proxy, _ time.Time) {
	f.mu.Lock()
	f.online = append(f.online, p)
	f.mu.Unlock()
}
func (f *fakeRecorder) ProxyOffline(n string, _ time.Time) {
	f.mu.Lock()
	f.offline = append(f.offline, n)
	f.mu.Unlock()
}
func (f *fakeRecorder) lastAudit() model.AuditLog {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.audits[len(f.audits)-1]
}

const momToken = "mom-secret-token"

// tokens 是测试用户的明文 token，ui 构造携带登录 metas 的 UserInfo（frps 在后续回调中都会附上）。
var tokens = map[string]string{"mom": momToken, "dad": "dad-token", "old": "old-token", "kid": "kid-token"}

func ui(user string) map[string]any {
	return map[string]any{"user": user, "metas": map[string]string{"token": tokens[user]}, "run_id": "r1"}
}

func setup(t *testing.T) (*Handler, *fakeRecorder, *cache.Cache) {
	t.Helper()
	c := cache.New()
	past := time.Now().Add(-time.Hour)
	c.Load([]*model.User{
		{ID: 1, Username: "mom", TokenHash: crypto.HashToken(momToken), Status: "active", PortMin: 10100, PortMax: 10199,
			MaxProxies: 10, AllowedTypes: []string{"tcp", "http", "stcp"}, BandwidthLimit: "2MB"},
		{ID: 2, Username: "dad", TokenHash: crypto.HashToken("dad-token"), Status: "disabled", PortMin: 10200, PortMax: 10299,
			MaxProxies: 10, AllowedTypes: []string{"tcp"}, AllowedVisitorCIDRs: []string{"10.0.0.0/8"}},
		{ID: 3, Username: "old", TokenHash: crypto.HashToken("old-token"), Status: "active", ExpireAt: &past,
			PortMin: 10300, PortMax: 10399, MaxProxies: 10, AllowedTypes: []string{"tcp"}},
		{ID: 4, Username: "kid", TokenHash: crypto.HashToken("kid-token"), Status: "active", PortMin: 10400, PortMax: 10499,
			MaxProxies: 10, AllowedTypes: []string{"tcp"}, AllowedVisitorCIDRs: []string{"10.0.0.0/8"}},
	}, []model.Domain{{UserID: 1, Kind: model.DomainSubdomain, Value: "mom-nas"}})
	rec := &fakeRecorder{}
	return NewHandler(c, rec), rec, c
}

func call(t *testing.T, h http.Handler, op string, content any) (int, Response) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"version": "0.1.0", "op": op, "content": content})
	req := httptest.NewRequest("POST", "/handler?version=0.1.0&op="+op, strings.NewReader(string(b)))
	req.RemoteAddr = "127.0.0.1:40000"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	var resp Response
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	return w.Code, resp
}

func login(user, token, addr string) map[string]any {
	return map[string]any{"version": "0.72.0", "user": user, "metas": map[string]string{"token": token},
		"client_address": addr, "run_id": "r1", "privilege_key": "pk", "timestamp": 1}
}

func TestLogin(t *testing.T) {
	h, rec, _ := setup(t)
	cases := []struct {
		name, user, token, want string
	}{
		{"成功", "mom", momToken, ""},
		{"user 为空", "", "x", "user is required"},
		{"token 错误", "mom", "wrong", "invalid user or token"},
		{"用户不存在", "ghost", "x", "invalid user or token"},
		{"已禁用", "dad", "dad-token", "account disabled"},
		{"已过期", "old", "old-token", "account expired"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, resp := call(t, h, OpLogin, login(c.user, c.token, "1.2.3.4:5000"))
			if c.want == "" {
				if resp.Reject || !resp.Unchange {
					t.Fatalf("应放行: %+v", resp)
				}
				if a := rec.lastAudit(); a.Action != "login_ok" || a.IP != "1.2.3.4" || *a.UserID != 1 {
					t.Fatalf("审计不符: %+v", a)
				}
				return
			}
			if !resp.Reject || resp.RejectReason != c.want {
				t.Fatalf("得到 %+v，期望拒绝 %q", resp, c.want)
			}
			a := rec.lastAudit()
			if a.Action != "login_reject" || !strings.Contains(a.Detail, c.want) {
				t.Fatalf("审计不符: %+v", a)
			}
			if strings.Contains(a.Detail, c.token) && c.token != "x" {
				t.Fatal("审计中不得出现 token")
			}
		})
	}
}

func TestLoginRateLimit(t *testing.T) {
	h, _, _ := setup(t)
	for i := 0; i < 11; i++ {
		call(t, h, OpLogin, login("mom", "wrong", "9.9.9.9:1"))
	}
	_, resp := call(t, h, OpLogin, login("mom", momToken, "9.9.9.9:2"))
	if resp.RejectReason != reasonTooMany {
		t.Fatalf("同一用户名+IP 超过 10 次后应被封禁: %+v", resp)
	}
	// 同一 NAT 下的其他家人不受影响
	_, resp = call(t, h, OpLogin, login("kid", "kid-token", "9.9.9.9:3"))
	if resp.Reject {
		t.Fatalf("其他用户不应被封: %+v", resp)
	}
	// 换 IP 的同一用户也不受影响
	_, resp = call(t, h, OpLogin, login("mom", momToken, "8.8.8.8:1"))
	if resp.Reject {
		t.Fatalf("其他 IP 不应被封: %+v", resp)
	}
	// 单 IP 换用户名爆破：超过 60 次后整个 IP 被封
	for i := 0; i < 61; i++ {
		call(t, h, OpLogin, login("u"+string(rune('a'+i%26))+string(rune('a'+i/26)), "x", "7.7.7.7:1"))
	}
	_, resp = call(t, h, OpLogin, login("kid", "kid-token", "7.7.7.7:9"))
	if resp.RejectReason != reasonTooMany {
		t.Fatalf("单 IP 超限后应封禁: %+v", resp)
	}
	h.CleanupLimiters()
}

func newProxy(user, name, typ string, extra map[string]any) map[string]any {
	m := map[string]any{"user": ui(user),
		"proxy_name": name, "proxy_type": typ}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func TestNewProxyRewritePreservesUnknownFields(t *testing.T) {
	h, rec, c := setup(t)
	_, resp := call(t, h, OpNewProxy, newProxy("mom", "mom.ssh", "tcp", map[string]any{
		"remote_port": 0, "use_encryption": true, "future_field": map[string]any{"x": 1}, "annotations": map[string]string{"a": "b"},
	}))
	if resp.Reject || resp.Unchange {
		t.Fatalf("应改写放行: %+v", resp)
	}
	var got map[string]any
	if err := json.Unmarshal(resp.Content, &got); err != nil {
		t.Fatal(err)
	}
	if got["remote_port"].(float64) != 10100 || got["bandwidth_limit"] != "2MB" || got["bandwidth_limit_mode"] != "server" {
		t.Fatalf("改写字段不符: %v", got)
	}
	if got["use_encryption"] != true || got["future_field"].(map[string]any)["x"].(float64) != 1 ||
		got["annotations"].(map[string]any)["a"] != "b" || got["user"].(map[string]any)["user"] != "mom" {
		t.Fatalf("未知字段或原字段丢失: %v", got)
	}
	if c.OnlineCount("mom") != 1 || rec.online[0].Name != "mom.ssh" || rec.online[0].RemotePort != 10100 {
		t.Fatalf("在线记录不符: %+v", rec.online)
	}

	// 下一个 remote_port=0 的代理分配到下一个端口
	_, resp = call(t, h, OpNewProxy, newProxy("mom", "mom.rdp", "tcp", map[string]any{"remote_port": 0}))
	json.Unmarshal(resp.Content, &got)
	if got["remote_port"].(float64) != 10101 {
		t.Fatalf("第二个端口应为 10101: %v", got)
	}

	// CloseProxy 始终放行并移出在线集合
	_, resp = call(t, h, OpCloseProxy, map[string]any{"user": map[string]any{"user": "mom"}, "proxy_name": "mom.ssh"})
	if resp.Reject || !resp.Unchange || c.OnlineCount("mom") != 1 || rec.offline[0] != "mom.ssh" {
		t.Fatalf("CloseProxy 处理不符: %+v %v", resp, rec.offline)
	}
	_, resp = call(t, h, OpCloseProxy, "garbage")
	if resp.Reject {
		t.Fatal("CloseProxy 内容错误时也应放行")
	}
}

func TestNewProxyRejects(t *testing.T) {
	h, rec, _ := setup(t)
	cases := []struct {
		name string
		body map[string]any
		want string
	}{
		{"端口段外", newProxy("mom", "mom.a", "tcp", map[string]any{"remote_port": 8080}), "remote port 8080 not in your range 10100-10199"},
		{"别人的子域名", newProxy("mom", "mom.b", "http", map[string]any{"subdomain": "dad-nas"}), `subdomain "dad-nas" is not assigned to you`},
		{"未授权类型", newProxy("mom", "mom.c", "udp", map[string]any{"remote_port": 10150}), `proxy type "udp" is not allowed`},
		{"stcp 对所有人开放", newProxy("mom", "mom.d", "stcp", map[string]any{"allow_users": []string{"*"}}), "allowUsers may only contain yourself"},
		{"禁用用户", newProxy("dad", "dad.a", "tcp", map[string]any{"remote_port": 10200}), "account disabled"},
		{"未知用户", newProxy("ghost", "ghost.a", "tcp", nil), "account not found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, resp := call(t, h, OpNewProxy, c.body)
			if !resp.Reject || !strings.Contains(resp.RejectReason, c.want) {
				t.Fatalf("得到 %+v，期望 %q", resp, c.want)
			}
			if a := rec.lastAudit(); a.Action != "proxy_reject" {
				t.Fatalf("应写审计 proxy_reject: %+v", a)
			}
		})
	}
	// 子域名正确时放行，且有带宽改写
	_, resp := call(t, h, OpNewProxy, newProxy("mom", "mom.web", "http", map[string]any{"subdomain": "mom-nas"}))
	if resp.Reject || resp.Unchange {
		t.Fatalf("应改写放行: %+v", resp)
	}
}

func TestNewProxyUnchangeWithoutPatch(t *testing.T) {
	h, _, _ := setup(t)
	_, resp := call(t, h, OpNewProxy, newProxy("kid", "kid.ssh", "tcp", map[string]any{"remote_port": 10400}))
	if resp.Reject || !resp.Unchange || resp.Content != nil {
		t.Fatalf("无需改写时应 unchange: %+v", resp)
	}
}

func TestPingAndWorkConn(t *testing.T) {
	h, _, _ := setup(t)
	for _, op := range []string{OpPing, OpNewWorkConn} {
		_, resp := call(t, h, op, map[string]any{"user": ui("mom"), "timestamp": 1})
		if resp.Reject {
			t.Fatalf("%s 正常用户应放行", op)
		}
		_, resp = call(t, h, op, map[string]any{"user": ui("dad")})
		if resp.RejectReason != "account disabled" {
			t.Fatalf("%s 禁用用户应拒绝: %+v", op, resp)
		}
		_, resp = call(t, h, op, map[string]any{"user": ui("old")})
		if resp.RejectReason != "account expired" {
			t.Fatalf("%s 过期用户应拒绝: %+v", op, resp)
		}
	}
}

func TestTokenResetKicksOldSession(t *testing.T) {
	h, _, c := setup(t)
	// 模拟管理员重置 mom 的 token：缓存中的哈希变化，旧会话携带的仍是旧 token
	c.Load([]*model.User{{ID: 1, Username: "mom", TokenHash: crypto.HashToken("new-token"), Status: "active",
		PortMin: 10100, PortMax: 10199, MaxProxies: 10, AllowedTypes: []string{"tcp"}}}, nil)
	old := ui("mom")
	for _, op := range []string{OpPing, OpNewWorkConn} {
		if _, resp := call(t, h, op, map[string]any{"user": old}); resp.RejectReason != policy.ReasonTokenReset {
			t.Fatalf("%s 旧 token 应被拒: %+v", op, resp)
		}
	}
	if _, resp := call(t, h, OpNewUserConn, map[string]any{"user": old, "proxy_name": "mom.ssh", "remote_addr": "1.2.3.4:1"}); resp.RejectReason != policy.ReasonTokenReset {
		t.Fatalf("NewUserConn 旧 token 应被拒: %+v", resp)
	}
	if _, resp := call(t, h, OpNewProxy, newProxy("mom", "mom.ssh", "tcp", map[string]any{"remote_port": 10100})); resp.RejectReason != policy.ReasonTokenReset {
		t.Fatalf("NewProxy 旧 token 应被拒: %+v", resp)
	}
	fresh := map[string]any{"user": "mom", "metas": map[string]string{"token": "new-token"}}
	if _, resp := call(t, h, OpPing, map[string]any{"user": fresh}); resp.Reject {
		t.Fatalf("新 token 应放行: %+v", resp)
	}
}

func TestNewUserConn(t *testing.T) {
	h, _, _ := setup(t)
	uc := func(user, addr string) map[string]any {
		return map[string]any{"user": ui(user), "proxy_name": user + ".ssh", "proxy_type": "tcp", "remote_addr": addr}
	}
	cases := []struct {
		name, user, addr, want string
	}{
		{"无白名单", "mom", "1.2.3.4:1", ""},
		{"白名单内", "kid", "10.1.2.3:1", ""},
		{"白名单外", "kid", "1.2.3.4:1", "visitor 1.2.3.4 is not in the allowed list"},
		{"用户禁用", "dad", "10.1.2.3:1", "account disabled"},
		{"用户被删除", "ghost", "1.2.3.4:1", "account not found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, resp := call(t, h, OpNewUserConn, uc(c.user, c.addr))
			if resp.RejectReason != c.want || resp.Reject != (c.want != "") {
				t.Fatalf("得到 %+v，期望 %q", resp, c.want)
			}
		})
	}
}

func TestTransportGuards(t *testing.T) {
	h, rec, _ := setup(t)
	mux := h.Mux()

	// 非回环来源 403
	req := httptest.NewRequest("POST", "/handler", strings.NewReader(`{}`))
	req.RemoteAddr = "192.168.1.2:1234"
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("非回环应 403，实际 %d", w.Code)
	}
	// IPv6 回环允许
	req = httptest.NewRequest("POST", "/handler", strings.NewReader(`{"op":"Ping","content":{"user":{"user":"mom","metas":{"token":"`+momToken+`"}}}}`))
	req.RemoteAddr = "[::1]:1234"
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 || strings.Contains(w.Body.String(), `"reject":true`) {
		t.Fatalf("IPv6 回环应放行: %d %s", w.Code, w.Body.String())
	}
	// 健康检查
	req = httptest.NewRequest("GET", "/healthz", nil)
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Body.String() != "ok" {
		t.Fatal("healthz 应返回 ok")
	}
	// 格式错误、未知 op 都拒绝（fail-closed）
	for _, body := range []string{`not json`, `{"op":"Login"}`} {
		req = httptest.NewRequest("POST", "/handler", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1"
		w = httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if !strings.Contains(w.Body.String(), `"reject":true`) {
			t.Fatalf("%q 应拒绝: %s", body, w.Body.String())
		}
	}
	if _, resp := call(t, h, "SomethingNew", map[string]any{}); !resp.Reject {
		t.Fatal("未知 op 应拒绝")
	}
	// op 只在 URL 中时也能识别
	req = httptest.NewRequest("POST", "/handler?op=Ping", strings.NewReader(`{"content":{"user":{"user":"mom","metas":{"token":"`+momToken+`"}}}}`))
	req.RemoteAddr = "127.0.0.1:1"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if strings.Contains(w.Body.String(), `"reject":true`) {
		t.Fatalf("应从 URL 读取 op: %s", w.Body.String())
	}
	// 内容字段类型错误时各 op 拒绝
	for _, op := range []string{OpLogin, OpNewProxy, OpPing, OpNewUserConn} {
		if _, resp := call(t, h, op, "string-content"); !resp.Reject {
			t.Fatalf("%s 内容错误应拒绝", op)
		}
	}

	// 处理超时 → 拒绝
	rec.delay = 300 * time.Millisecond
	start := time.Now()
	_, resp := call(t, h, OpLogin, login("mom", momToken, "1.1.1.1:1"))
	if !resp.Reject || resp.RejectReason != reasonInternal {
		t.Fatalf("超时应拒绝: %+v", resp)
	}
	if time.Since(start) > 250*time.Millisecond {
		t.Fatal("超时响应应在 150ms 左右返回")
	}
}

func TestPatchContentBadJSON(t *testing.T) {
	if _, err := patchContent([]byte(`[1]`), map[string]any{"a": 1}); err == nil {
		t.Fatal("非对象内容应报错")
	}
	if _, err := patchContent([]byte(`{}`), map[string]any{"a": make(chan int)}); err == nil {
		t.Fatal("无法序列化的值应报错")
	}
}
