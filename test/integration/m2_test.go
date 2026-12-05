//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// adminClient 通过发布到本机的管理端口调用 REST API，带 cookie 与同源 Origin。
type adminClient struct {
	t    *testing.T
	base string
	http *http.Client
}

func newAdminClient(t *testing.T, base string) *adminClient {
	jar, _ := cookiejar.New(nil)
	return &adminClient{t: t, base: base, http: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

// do 发送请求，返回 HTTP 状态码与解出的 data（非 JSON 时返回原文）。
func (c *adminClient) do(method, path string, body any) (int, json.RawMessage, string) {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.base+path, r)
	req.Header.Set("Origin", c.base)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env struct {
		Code int             `json:"code"`
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil {
		return resp.StatusCode, env.Data, env.Msg
	}
	return resp.StatusCode, nil, string(raw)
}

func (c *adminClient) must(method, path string, body any, out any) {
	c.t.Helper()
	code, data, msg := c.do(method, path, body)
	if code != http.StatusOK {
		c.t.Fatalf("%s %s 期望 200，得到 %d：%s", method, path, code, msg)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			c.t.Fatalf("解析 %s 响应失败: %v", path, err)
		}
	}
}

func (c *adminClient) text(path string) string {
	c.t.Helper()
	req, _ := http.NewRequest("GET", c.base+path, nil)
	resp, err := c.http.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		c.t.Fatalf("GET %s: %d %s", path, resp.StatusCode, b)
	}
	return string(b)
}

var setupCodeRe = regexp.MustCompile(`"setup_code":"([A-Z0-9]{8})"`)

// writeAPICfg 写出 frpc-api 的配置：面板下载的配置 + 管理接口 + 两个代理。
func writeAPICfg(t *testing.T, cfg string, port int) {
	t.Helper()
	full := "webServer.addr = \"0.0.0.0\"\nwebServer.port = 7400\nloginFailExit = true\n" + cfg +
		proxyBlock("ssh", "tcp", fmt.Sprintf("remotePort = %d", port)) +
		proxyBlock("site", "http", `subdomain = "web1"`)
	if err := os.WriteFile(filepath.Join(workDir, "cfg", "api.toml"), []byte(full), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestM2 验证 SPEC 第 12 节 M2 验收项中需要真实 frps / frpc 的部分。
func TestM2(t *testing.T) {
	if os.Getenv("FRP_VERSION") == "" {
		os.Setenv("FRP_VERSION", "v0.72.0")
	}
	os.RemoveAll(filepath.Join(workDir, "cfg"))
	os.RemoveAll(filepath.Join(workDir, "data"))
	os.MkdirAll(filepath.Join(workDir, "cfg"), 0o755)
	os.MkdirAll(filepath.Join(workDir, "data"), 0o777)
	os.Chmod(filepath.Join(workDir, "data"), 0o777)

	compose("--profile", "clients", "down", "-v", "--remove-orphans")
	mustCompose(t, "up", "-d", "--build", "frps", "frp-auth", "echo", "tester")
	t.Cleanup(func() {
		if t.Failed() {
			for _, s := range []string{"frps", "frp-auth", "frpc-api"} {
				t.Logf("==== %s 日志 ====\n%s", s, tail(logs(s), 40))
			}
		}
		if os.Getenv("IT_KEEP") == "" {
			compose("--profile", "clients", "down", "-v", "--remove-orphans")
		}
	})
	waitFor(t, "frp-auth 启动", 30*time.Second, func() bool { return strings.Contains(logs("frp-auth"), "插件接口已启动") })
	addr := strings.TrimSpace(mustCompose(t, "port", "frps", "7300"))
	c := newAdminClient(t, "http://"+addr)
	t.Logf("管理面板：%s", c.base)

	password := "it-admin-pass-1"
	t.Run("首次启动生成设置码，网页向导创建管理员", func(t *testing.T) {
		m := setupCodeRe.FindStringSubmatch(logs("frp-auth"))
		if m == nil {
			t.Fatal("日志中没有设置码")
		}
		var st struct {
			NeedsSetup bool `json:"needs_setup"`
		}
		c.must("GET", "/api/setup/status", nil, &st)
		if !st.NeedsSetup {
			t.Fatal("应处于待设置状态")
		}
		if code, _, _ := c.do("POST", "/api/setup", map[string]string{"code": "WRONGCOD", "username": "admin", "password": password}); code == 200 {
			t.Fatal("错误的设置码不应通过")
		}
		c.must("POST", "/api/setup", map[string]string{"code": m[1], "username": "admin", "password": password}, nil)
		if code, _, _ := c.do("POST", "/api/setup", map[string]string{"code": m[1], "username": "x", "password": password}); code == 200 {
			t.Fatal("设置完成后不能再次设置")
		}
	})

	t.Run("未登录访问接口返回 401", func(t *testing.T) {
		anon := newAdminClient(t, c.base)
		if code, _, _ := anon.do("GET", "/api/users", nil); code != 401 {
			t.Fatalf("期望 401，得到 %d", code)
		}
	})

	t.Run("显示 frps 版本并判断是否已测试", func(t *testing.T) {
		var info struct {
			Reachable bool `json:"reachable"`
			Tested    bool `json:"tested"`
			Info      struct {
				Version string `json:"version"`
			} `json:"info"`
		}
		c.must("GET", "/api/server/info", nil, &info)
		want := strings.TrimPrefix(os.Getenv("FRP_VERSION"), "v")
		if !info.Reachable || info.Info.Version != want {
			t.Fatalf("frps 信息不符: %+v", info)
		}
		t.Logf("frps %s，已测试=%v", info.Info.Version, info.Tested)
		if !info.Tested && !strings.Contains(logs("frp-auth"), "frps 版本不在已测试列表中") {
			t.Fatal("未测试的版本应在日志中告警")
		}
	})

	type userResp struct {
		ID      int64 `json:"id"`
		PortMin int   `json:"port_min"`
	}
	var user userResp
	start := time.Now()
	t.Run("创建用户", func(t *testing.T) {
		var r struct {
			User  userResp `json:"user"`
			Token string   `json:"token"`
		}
		c.must("POST", "/api/users", map[string]any{
			"username": "web1", "display_name": "网页创建", "max_proxies": 5,
			"allowed_types": []string{"tcp", "http"}, "subdomains": []string{"web1"},
		}, &r)
		user = r.User
		if user.PortMin == 0 || r.Token == "" {
			t.Fatalf("创建结果不符: %+v", r)
		}
	})

	t.Run("端口段与域名冲突返回 409 且指出冲突用户", func(t *testing.T) {
		code, _, msg := c.do("POST", "/api/users", map[string]any{
			"username": "web2", "port_min": user.PortMin, "port_max": user.PortMin + 9, "allowed_types": []string{"tcp"},
		})
		if code != 409 || !strings.Contains(msg, "web1") {
			t.Fatalf("端口冲突期望 409 并提到 web1，得到 %d %s", code, msg)
		}
		code, _, msg = c.do("POST", "/api/users", map[string]any{"username": "web3", "subdomains": []string{"web1"}})
		if code != 409 || !strings.Contains(msg, "web1") {
			t.Fatalf("域名冲突期望 409，得到 %d %s", code, msg)
		}
		t.Logf("冲突提示：%s", msg)
	})

	cfgPath := fmt.Sprintf("/api/users/%d/frpc.toml", user.ID)
	oldCfg := c.text(cfgPath)
	writeAPICfg(t, oldCfg, user.PortMin)

	t.Run("复制配置启动 frpc，2 分钟内在代理列表看到在线", func(t *testing.T) {
		mustCompose(t, "--profile", "clients", "up", "-d", "frpc-api")
		waitFor(t, "两个代理在线", 2*time.Minute-time.Since(start), func() bool {
			var r struct {
				Total int `json:"total"`
			}
			c.must("GET", fmt.Sprintf("/api/proxies?user_id=%d&online=true", user.ID), nil, &r)
			return r.Total == 2
		})
		t.Logf("从创建用户到代理在线：%.1f 秒", time.Since(start).Seconds())
		if out, err := visit(fmt.Sprintf("http://frps:%d/", user.PortMin)); err != nil || !strings.Contains(out, "hello-from-echo") {
			t.Fatalf("tcp 访问失败: %v %s", err, out)
		}
	})

	t.Run("重置 token 后旧会话被断开，旧配置无法登录", func(t *testing.T) {
		c.must("POST", fmt.Sprintf("/api/users/%d/reset-token", user.ID), nil, nil)
		t0 := time.Now()
		waitFor(t, "tcp 新访问被拒", 12*time.Second, func() bool {
			out, err := visit(fmt.Sprintf("http://frps:%d/", user.PortMin))
			return err != nil || !strings.Contains(out, "hello-from-echo")
		})
		t.Logf("重置后 %.1f 秒新访问被拒", time.Since(t0).Seconds())
		waitFor(t, "frpc-api 心跳被拒", 45*time.Second, func() bool {
			return strings.Contains(logs("frpc-api"), "pong message contains error")
		})
		if l := logs("frpc-api"); !strings.Contains(l, "token has been reset") {
			t.Errorf("frpc 日志应包含拒绝原因:\n%s", tail(l, 10))
		}
		t.Logf("重置后 %.1f 秒旧客户端被踢", time.Since(t0).Seconds())
		// loginFailExit = true：用旧配置重连被拒后 frpc 退出
		mustCompose(t, "--profile", "clients", "up", "-d", "--force-recreate", "frpc-api")
		waitFor(t, "旧配置登录被拒", 30*time.Second, func() bool {
			return strings.Contains(logs("frpc-api"), "invalid user or token")
		})
	})

	t.Run("下载新配置后可重新上线", func(t *testing.T) {
		newCfg := c.text(cfgPath + "?download=1")
		if newCfg == oldCfg {
			t.Fatal("重置后配置应变化")
		}
		writeAPICfg(t, newCfg, user.PortMin)
		mustCompose(t, "--profile", "clients", "up", "-d", "--force-recreate", "frpc-api")
		waitFor(t, "frpc-api 重新登录", 30*time.Second, func() bool {
			return strings.Contains(logs("frpc-api"), "login to server success")
		})
	})

	t.Run("修改密码后旧会话失效", func(t *testing.T) {
		other := newAdminClient(t, c.base)
		other.must("POST", "/api/auth/login", map[string]string{"username": "admin", "password": password}, nil)
		c.must("PUT", "/api/auth/password", map[string]string{"old_password": password, "new_password": "it-admin-pass-2"}, nil)
		if code, _, _ := other.do("GET", "/api/users", nil); code != 401 {
			t.Fatalf("其他会话应失效，得到 %d", code)
		}
		if code, _, _ := c.do("GET", "/api/users", nil); code != 200 {
			t.Fatalf("当前浏览器应换发新会话，得到 %d", code)
		}
	})

	t.Run("审计与日志不含 token", func(t *testing.T) {
		tok := regexp.MustCompile(`metadatas.token = "(.+)"`).FindStringSubmatch(oldCfg)
		if tok == nil {
			t.Fatal("配置中没有 token")
		}
		if strings.Contains(logs("frp-auth"), tok[1]) {
			t.Fatal("frp-auth 日志中出现了 token")
		}
	})
}
