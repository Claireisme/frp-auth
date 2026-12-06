package policy

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func ptr(t time.Time) *time.Time { return &t }

func baseUser() *UserState {
	return &UserState{
		ID: 1, Username: "mom", Status: "active",
		PortMin: 10100, PortMax: 10102, MaxProxies: 3,
		AllowedTypes:  NewSet([]string{"tcp", "udp", "http", "tcpmux", "stcp"}),
		Subdomains:    NewSet([]string{"mom-nas"}),
		CustomDomains: NewSet([]string{"photos.example.com"}),
	}
}

func with(f func(u *UserState)) *UserState {
	u := baseUser()
	f(u)
	return u
}

func reason(err error) string {
	if err == nil {
		return ""
	}
	if r, ok := err.(*Reject); ok {
		return r.Reason
	}
	return "非 Reject 错误: " + err.Error()
}

func TestCheckStatus(t *testing.T) {
	cases := []struct {
		name string
		u    *UserState
		want string
	}{
		{"正常", baseUser(), ""},
		{"不存在", nil, ReasonUnknownAccount},
		{"禁用", with(func(u *UserState) { u.Status = "disabled" }), ReasonDisabled},
		{"已过期", with(func(u *UserState) { u.ExpireAt = ptr(now.Add(-time.Second)) }), ReasonExpired},
		{"恰好到期", with(func(u *UserState) { u.ExpireAt = ptr(now) }), ReasonExpired},
		{"未到期", with(func(u *UserState) { u.ExpireAt = ptr(now.Add(time.Hour)) }), ""},
		{"超配额", with(func(u *UserState) { u.OverQuota = true }), ReasonOverQuota},
		{"禁用优先于过期", with(func(u *UserState) { u.Status = "disabled"; u.ExpireAt = ptr(now.Add(-time.Hour)) }), ReasonDisabled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := reason(CheckStatus(c.u, now)); got != c.want {
				t.Fatalf("得到 %q，期望 %q", got, c.want)
			}
		})
	}
}

func TestCheckLogin(t *testing.T) {
	cases := []struct {
		name    string
		user    string
		u       *UserState
		tokenOK bool
		want    string
	}{
		{"成功", "mom", baseUser(), true, ""},
		{"user 为空", "", baseUser(), true, ReasonUserRequired},
		{"用户不存在", "ghost", nil, false, ReasonInvalidCred},
		{"token 错误", "mom", baseUser(), false, ReasonInvalidCred},
		{"禁用", "mom", with(func(u *UserState) { u.Status = "disabled" }), true, ReasonDisabled},
		{"token 错误且禁用时不泄露状态", "mom", with(func(u *UserState) { u.Status = "disabled" }), false, ReasonInvalidCred},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := reason(CheckLogin(c.user, c.u, c.tokenOK, now)); got != c.want {
				t.Fatalf("得到 %q，期望 %q", got, c.want)
			}
		})
	}
}

func TestCheckSession(t *testing.T) {
	cases := []struct {
		name    string
		u       *UserState
		tokenOK bool
		want    string
	}{
		{"正常", baseUser(), true, ""},
		{"token 已重置", baseUser(), false, ReasonTokenReset},
		{"用户被删除", nil, false, ReasonUnknownAccount},
		{"禁用优先于 token", with(func(u *UserState) { u.Status = "disabled" }), false, ReasonDisabled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := reason(CheckSession(c.u, c.tokenOK, now)); got != c.want {
				t.Fatalf("得到 %q，期望 %q", got, c.want)
			}
		})
	}
}

func TestFullProxyName(t *testing.T) {
	cases := [][3]string{
		{"mom", "mom.ssh", "mom.ssh"},
		{"mom", "ssh", "mom.ssh"},
		{"mom", "momssh", "mom.momssh"},
		{"mom", "dad.ssh", "mom.dad.ssh"},
		{"", "ssh", "ssh"},
	}
	for _, c := range cases {
		if got := FullProxyName(c[0], c[1]); got != c[2] {
			t.Errorf("FullProxyName(%q,%q)=%q，期望 %q", c[0], c[1], got, c[2])
		}
	}
}

func TestCheckNewProxy(t *testing.T) {
	type tc struct {
		name      string
		in        NewProxyInput
		want      string // 期望拒绝原因（包含即可），空表示放行
		wantPatch map[string]any
		wantPort  int
	}
	in := func(f func(*NewProxyInput)) NewProxyInput {
		x := NewProxyInput{User: baseUser(), ProxyName: "mom.ssh", ProxyType: "tcp", RemotePort: 10100, Now: now}
		f(&x)
		return x
	}
	cases := []tc{
		{name: "tcp 端口段内放行", in: in(func(x *NewProxyInput) {}), wantPort: 10100},
		{name: "禁用用户", in: in(func(x *NewProxyInput) { x.User.Status = "disabled" }), want: ReasonDisabled},
		{name: "类型未授权", in: in(func(x *NewProxyInput) { x.ProxyType = "xtcp" }), want: `proxy type "xtcp" is not allowed`},
		{name: "类型大写也识别", in: in(func(x *NewProxyInput) { x.ProxyType = "TCP" })},
		{name: "端口低于范围", in: in(func(x *NewProxyInput) { x.RemotePort = 10099 }), want: "remote port 10099 not in your range 10100-10102"},
		{name: "端口高于范围", in: in(func(x *NewProxyInput) { x.RemotePort = 8080 }), want: "remote port 8080 not in your range"},
		{name: "udp 也检查端口", in: in(func(x *NewProxyInput) { x.ProxyType = "udp"; x.RemotePort = 53 }), want: "not in your range"},
		{
			name: "端口 0 自动分配首个空闲", wantPort: 10100,
			in:        in(func(x *NewProxyInput) { x.RemotePort = 0 }),
			wantPatch: map[string]any{"remote_port": 10100},
		},
		{
			name: "端口 0 跳过在线与预占端口", wantPort: 10102,
			in: in(func(x *NewProxyInput) {
				x.RemotePort = 0
				x.Online = map[string]int{"mom.a": 10100}
				x.Reserved = map[int]bool{10101: true}
			}),
			wantPatch: map[string]any{"remote_port": 10102},
		},
		{
			name: "端口 0 重连时可复用自己原来的端口", wantPort: 10100,
			in: in(func(x *NewProxyInput) {
				x.RemotePort = 0
				x.Online = map[string]int{"mom.ssh": 10100}
			}),
			wantPatch: map[string]any{"remote_port": 10100},
		},
		{
			name: "端口段已满",
			in: in(func(x *NewProxyInput) {
				x.RemotePort = 0
				x.User.MaxProxies = 10
				x.Online = map[string]int{"mom.a": 10100, "mom.b": 10101, "mom.c": 10102}
			}),
			want: "no free port left in your range 10100-10102",
		},
		{name: "http 自己的子域名", in: in(func(x *NewProxyInput) { x.ProxyType = "http"; x.Subdomain = "Mom-NAS" })},
		{name: "IP 模式拒绝 http", in: in(func(x *NewProxyInput) { x.ProxyType = "http"; x.Subdomain = "Mom-NAS"; x.NoHTTP = true }), want: "IP mode"},
		{name: "IP 模式拒绝 tcpmux", in: in(func(x *NewProxyInput) { x.ProxyType = "tcpmux"; x.Subdomain = "Mom-NAS"; x.NoHTTP = true }), want: "IP mode"},
		{name: "IP 模式 tcp 照常", in: in(func(x *NewProxyInput) { x.NoHTTP = true }), wantPort: 10100},
		{name: "http 别人的子域名", in: in(func(x *NewProxyInput) { x.ProxyType = "http"; x.Subdomain = "dad-nas" }), want: `subdomain "dad-nas" is not assigned to you, yours: mom-nas`},
		{name: "http 自己的自定义域名", in: in(func(x *NewProxyInput) { x.ProxyType = "http"; x.CustomDomains = []string{"Photos.Example.com."} })},
		{name: "http 别人的自定义域名", in: in(func(x *NewProxyInput) {
			x.ProxyType = "http"
			x.CustomDomains = []string{"photos.example.com", "evil.example.com"}
		}), want: `custom domain "evil.example.com" is not assigned to you`},
		{name: "http 子域名与域名都为空", in: in(func(x *NewProxyInput) { x.ProxyType = "http" }), want: "subdomain or customDomains is required"},
		{name: "tcpmux 同样检查域名", in: in(func(x *NewProxyInput) { x.ProxyType = "tcpmux"; x.Subdomain = "x" }), want: "is not assigned to you"},
		{name: "stcp 空 allowUsers", in: in(func(x *NewProxyInput) { x.ProxyType = "stcp" })},
		{name: "stcp 只允许自己", in: in(func(x *NewProxyInput) { x.ProxyType = "stcp"; x.AllowUsers = []string{"mom"} })},
		{name: "stcp 允许所有人被拒", in: in(func(x *NewProxyInput) { x.ProxyType = "stcp"; x.AllowUsers = []string{"*"} }), want: `allowUsers may only contain yourself (mom), got "*"`},
		{name: "stcp 允许他人被拒", in: in(func(x *NewProxyInput) { x.ProxyType = "stcp"; x.AllowUsers = []string{"mom", "dad"} }), want: `got "dad"`},
		{
			name: "group 加用户名前缀", wantPort: 10100,
			in:        in(func(x *NewProxyInput) { x.Group = "web" }),
			wantPatch: map[string]any{"group": "mom.web"},
		},
		{name: "group 已带前缀不改", wantPort: 10100, in: in(func(x *NewProxyInput) { x.Group = "mom.web" })},
		{
			name: "达到 max_proxies",
			in:   in(func(x *NewProxyInput) { x.Online = map[string]int{"mom.a": 0, "mom.b": 0, "mom.c": 0} }),
			want: "too many proxies: limit is 3",
		},
		{
			name: "同名重连不重复计数", wantPort: 10100,
			in: in(func(x *NewProxyInput) { x.Online = map[string]int{"mom.a": 0, "mom.b": 0, "mom.ssh": 10100} }),
		},
		{
			name: "max_proxies 为 0 表示不限", wantPort: 10100,
			in: in(func(x *NewProxyInput) {
				x.User.MaxProxies = 0
				x.Online = map[string]int{"mom.a": 0, "mom.b": 0, "mom.c": 0, "mom.d": 0}
			}),
		},
		{
			name: "带宽改写为服务端限速", wantPort: 10100,
			in:        in(func(x *NewProxyInput) { x.User.BandwidthLimit = "2MB" }),
			wantPatch: map[string]any{"bandwidth_limit": "2MB", "bandwidth_limit_mode": "server"},
		},
		{
			name: "代理名不带前缀时补齐", wantPort: 10100,
			in: in(func(x *NewProxyInput) { x.ProxyName = "ssh" }),
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res, err := CheckNewProxy(c.in)
			got := reason(err)
			if c.want == "" {
				if err != nil {
					t.Fatalf("期望放行，实际拒绝: %v", err)
				}
				if !reflect.DeepEqual(res.Patch, c.wantPatch) {
					t.Fatalf("patch=%v，期望 %v", res.Patch, c.wantPatch)
				}
				if c.wantPort != 0 && res.RemotePort != c.wantPort {
					t.Fatalf("端口=%d，期望 %d", res.RemotePort, c.wantPort)
				}
				if res.FullName != "mom.ssh" {
					t.Fatalf("完整名称=%q", res.FullName)
				}
				return
			}
			if !strings.Contains(got, c.want) {
				t.Fatalf("拒绝原因 %q 不包含 %q", got, c.want)
			}
		})
	}
}

func TestCheckVisitor(t *testing.T) {
	cidrs, err := ParseCIDRs([]string{"192.168.1.0/24", "2001:db8::/32", "8.8.8.8"})
	if err != nil {
		t.Fatal(err)
	}
	withList := with(func(u *UserState) { u.VisitorCIDRs = cidrs })
	cases := []struct {
		name string
		u    *UserState
		addr string
		want string
	}{
		{"无白名单放行", baseUser(), "1.2.3.4:5555", ""},
		{"禁用拒绝", with(func(u *UserState) { u.Status = "disabled" }), "1.2.3.4:5555", ReasonDisabled},
		{"白名单内", withList, "192.168.1.9:5555", ""},
		{"单 IP 白名单", withList, "8.8.8.8:1", ""},
		{"IPv6 白名单内", withList, "[2001:db8::1]:443", ""},
		{"4in6 地址", withList, "[::ffff:192.168.1.9]:80", ""},
		{"不带端口", withList, "192.168.1.9", ""},
		{"白名单外", withList, "10.0.0.1:5555", "visitor 10.0.0.1 is not in the allowed list"},
		{"地址无法解析时拒绝", withList, "garbage", "cannot parse visitor address"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := reason(CheckVisitor(c.u, c.addr, now)); !strings.Contains(got, c.want) || (c.want == "" && got != "") {
				t.Fatalf("得到 %q，期望 %q", got, c.want)
			}
		})
	}
	if RemoteIP("[::ffff:1.2.3.4]:80") != "1.2.3.4" || RemoteIP("bad") != "bad" {
		t.Fatal("RemoteIP 结果不符")
	}
}

func TestAllocatePort(t *testing.T) {
	used := map[int]bool{1: true, 2: true}
	if p, ok := AllocatePort(1, 3, func(p int) bool { return used[p] }); !ok || p != 3 {
		t.Fatalf("得到 %d %v", p, ok)
	}
	if _, ok := AllocatePort(1, 2, func(p int) bool { return used[p] }); ok {
		t.Fatal("应无空闲端口")
	}
}

func TestParseCIDRs(t *testing.T) {
	ps, err := ParseCIDRs([]string{" 10.1.2.3/8 ", "", "::1"})
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("::1/128")}
	if !reflect.DeepEqual(ps, want) {
		t.Fatalf("得到 %v", ps)
	}
	if _, err := ParseCIDRs([]string{"10.0.0.0/33"}); err == nil {
		t.Fatal("非法 CIDR 应报错")
	}
}
