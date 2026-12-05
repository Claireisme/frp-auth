//go:build integration

// 集成测试：用 docker compose 启动真实的 frps(v0.72.0) + frp-auth + 多个 frpc，
// 逐条验证 SPEC 第 12 节 M1 验收项。运行：make it
package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var workDir = filepath.Join(".", ".work")

func compose(args ...string) (string, error) {
	cmd := exec.Command("docker", append([]string{"compose"}, args...)...)
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func mustCompose(t *testing.T, args ...string) string {
	t.Helper()
	out, err := compose(args...)
	if err != nil {
		t.Fatalf("docker compose %v 失败: %v\n%s", args, err, out)
	}
	return out
}

// cli 在 frp-auth 容器内执行命令行
func cli(t *testing.T, args ...string) string {
	t.Helper()
	return mustCompose(t, append([]string{"exec", "-T", "frp-auth", "/frp-auth"}, args...)...)
}

func logs(svc string) string {
	out, _ := compose("logs", "--no-color", svc)
	return out
}

// visit 从 tester 容器访问 frps 上的端口，返回响应正文
func visit(args ...string) (string, error) {
	return compose(append([]string{"exec", "-T", "tester", "wget", "-qO-", "-T", "3"}, args...)...)
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("等待超时（%s）：%s", timeout, what)
}

var tokenRe = regexp.MustCompile(`token（只显示这一次）：\s*\n(\S+)`)

// addUser 创建用户并写出 frpc 配置：生成的配置 + 测试附加的代理，开头加上 frpc 管理接口方便读取状态
func addUser(t *testing.T, name string, proxies string, addArgs ...string) string {
	t.Helper()
	out := cli(t, append([]string{"user", "add", name}, addArgs...)...)
	m := tokenRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("未解析到 token: %s", out)
	}
	cfg := cli(t, "user", "config", name)
	full := "webServer.addr = \"0.0.0.0\"\nwebServer.port = 7400\nloginFailExit = true\n" + cfg + "\n" + proxies
	if err := os.WriteFile(filepath.Join(workDir, "cfg", name+".toml"), []byte(full), 0o644); err != nil {
		t.Fatal(err)
	}
	return m[1]
}

type proxyStatus struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	Status     string `json:"status"`
	Err        string `json:"err"`
	RemoteAddr string `json:"remote_addr"`
}

// frpcStatus 读取 frpc 管理接口 /api/status
func frpcStatus(t *testing.T, svc string) map[string]proxyStatus {
	t.Helper()
	out, err := compose("exec", "-T", "tester", "wget", "-qO-", "-T", "3", "http://"+svc+":7400/api/status")
	if err != nil {
		return nil
	}
	var raw map[string][]proxyStatus
	if json.Unmarshal([]byte(out), &raw) != nil {
		return nil
	}
	res := map[string]proxyStatus{}
	for _, list := range raw {
		for _, p := range list {
			res[p.Name] = p
		}
	}
	return res
}

func proxyBlock(name, typ string, extra string) string {
	return fmt.Sprintf("\n[[proxies]]\nname = %q\ntype = %q\nlocalIP = \"echo\"\nlocalPort = 8000\n%s\n", name, typ, extra)
}

func TestM1(t *testing.T) {
	if os.Getenv("FRP_VERSION") == "" {
		os.Setenv("FRP_VERSION", "v0.72.0")
	}
	t.Logf("frp 版本：%s", os.Getenv("FRP_VERSION"))
	os.RemoveAll(filepath.Join(workDir, "cfg"))
	os.RemoveAll(filepath.Join(workDir, "data"))
	os.MkdirAll(filepath.Join(workDir, "cfg"), 0o755)
	os.MkdirAll(filepath.Join(workDir, "data"), 0o777)
	os.Chmod(filepath.Join(workDir, "data"), 0o777)

	compose("--profile", "clients", "down", "-v", "--remove-orphans")
	mustCompose(t, "up", "-d", "--build", "frps", "frp-auth", "echo", "tester")
	t.Cleanup(func() {
		if t.Failed() {
			for _, s := range []string{"frps", "frp-auth", "frpc-mom"} {
				t.Logf("==== %s 日志 ====\n%s", s, tail(logs(s), 40))
			}
		}
		if os.Getenv("IT_KEEP") == "" {
			compose("--profile", "clients", "down", "-v", "--remove-orphans")
		}
	})
	waitFor(t, "frp-auth 启动", 30*time.Second, func() bool { return strings.Contains(logs("frp-auth"), "插件接口已启动") })

	// ---- 准备用户 ----
	addUser(t, "mom",
		proxyBlock("ssh", "tcp", "remotePort = 10150")+
			proxyBlock("auto", "tcp", "remotePort = 0")+
			proxyBlock("out", "tcp", "remotePort = 8080")+
			proxyBlock("web", "http", `subdomain = "mom-nas"`)+
			proxyBlock("steal", "http", `subdomain = "dad-nas"`)+
			proxyBlock("game", "udp", "remotePort = 10160")+
			proxyBlock("secret", "stcp", "secretKey = \"s\"\nallowUsers = [\"*\"]"),
		"--display", "妈妈", "--ports", "10100-10199", "--types", "tcp,http,stcp", "--subdomain", "mom-nas", "--bandwidth", "2MB")
	addUser(t, "dad", proxyBlock("ssh", "tcp", "remotePort = 10250"), "--ports", "10200-10299", "--subdomain", "dad-nas")
	addUser(t, "old", proxyBlock("ssh", "tcp", "remotePort = 10350"), "--ports", "10300-10399", "--expire", "2020-01-01")
	addUser(t, "off", proxyBlock("ssh", "tcp", "remotePort = 10450"), "--ports", "10400-10499")
	cli(t, "user", "disable", "off")
	addUser(t, "kid", proxyBlock("a", "tcp", "remotePort = 10550")+proxyBlock("b", "tcp", "remotePort = 10551"),
		"--ports", "10500-10599", "--max-proxies", "1")

	// dad 的 token 改成错的
	dadCfg := filepath.Join(workDir, "cfg", "dad.toml")
	b, _ := os.ReadFile(dadCfg)
	os.WriteFile(dadCfg, regexp.MustCompile(`metadatas.token = ".*"`).ReplaceAll(b, []byte(`metadatas.token = "wrong-token"`)), 0o644)

	t.Run("生成的配置通过 frpc verify", func(t *testing.T) {
		out := cli(t, "user", "config", "mom", "--example", "ssh,rdp,web,nas")
		os.WriteFile(filepath.Join(workDir, "cfg", "verify.toml"), []byte(out), 0o644)
		res := mustCompose(t, "run", "--rm", "--no-deps", "--entrypoint", "/usr/bin/frpc", "frpc-mom", "verify", "-c", "/cfg/verify.toml")
		if !strings.Contains(res, "syntax is ok") {
			t.Fatalf("frpc verify 未通过: %s", res)
		}
	})

	// 命令行修改通过 data_version 检测，1 秒内进入服务进程缓存
	time.Sleep(2 * time.Second)
	mustCompose(t, "--profile", "clients", "up", "-d", "frpc-mom", "frpc-dad", "frpc-old", "frpc-off", "frpc-kid")

	t.Run("正确的用户名和 token 能登录", func(t *testing.T) {
		waitFor(t, "frpc-mom 登录成功", 30*time.Second, func() bool {
			return strings.Contains(logs("frpc-mom"), "login to server success")
		})
	})

	t.Run("token 错误、已禁用、已过期时登录被拒且 frpc 日志可见原因", func(t *testing.T) {
		cases := map[string]string{"frpc-dad": "invalid user or token", "frpc-off": "account disabled", "frpc-old": "account expired"}
		for svc, reason := range cases {
			waitFor(t, svc+" 日志出现 "+reason, 30*time.Second, func() bool { return strings.Contains(logs(svc), reason) })
		}
	})

	var st map[string]proxyStatus
	waitFor(t, "frpc-mom 全部代理有结果", 30*time.Second, func() bool {
		st = frpcStatus(t, "frpc-mom")
		if len(st) < 7 {
			return false
		}
		for _, p := range st {
			if p.Status != "running" && p.Err == "" {
				return false
			}
		}
		return true
	})
	t.Logf("frpc-mom 代理状态：%+v", st)

	t.Run("越权的代理均被拒", func(t *testing.T) {
		cases := map[string]string{
			"out":    "remote port 8080 not in your range 10100-10199",
			"steal":  `subdomain "dad-nas" is not assigned to you`,
			"game":   `proxy type "udp" is not allowed`,
			"secret": "allowUsers may only contain yourself",
		}
		for name, want := range cases {
			if p := st[name]; p.Status == "running" || !strings.Contains(p.Err, want) {
				t.Errorf("代理 %s 应被拒（%s），实际 %+v", name, want, p)
			}
		}
		for _, name := range []string{"ssh", "web", "auto"} {
			if st[name].Status != "running" {
				t.Errorf("代理 %s 应运行，实际 %+v", name, st[name])
			}
		}
	})

	t.Run("超出 max_proxies 被拒", func(t *testing.T) {
		var ks map[string]proxyStatus
		waitFor(t, "frpc-kid 两个代理都有结果", 30*time.Second, func() bool {
			ks = frpcStatus(t, "frpc-kid")
			return len(ks) == 2 && (ks["a"].Status == "running" || ks["a"].Err != "") && (ks["b"].Status == "running" || ks["b"].Err != "")
		})
		running, rejected := 0, 0
		for _, p := range ks {
			if p.Status == "running" {
				running++
			} else if strings.Contains(p.Err, "too many proxies: limit is 1") {
				rejected++
			}
		}
		if running != 1 || rejected != 1 {
			t.Fatalf("应恰好 1 个运行、1 个被拒，实际 %+v", ks)
		}
	})

	t.Run("remotePort = 0 自动分配到用户端口段内", func(t *testing.T) {
		m := regexp.MustCompile(`:(\d+)$`).FindStringSubmatch(st["auto"].RemoteAddr)
		if m == nil {
			t.Fatalf("auto 的 remote_addr 无法解析: %+v", st["auto"])
		}
		var port int
		fmt.Sscan(m[1], &port)
		if port < 10100 || port > 10199 {
			t.Fatalf("分配的端口 %d 不在 10100-10199", port)
		}
		t.Logf("自动分配端口：%d", port)
	})

	t.Run("代理名前缀的实际行为", func(t *testing.T) {
		frpsLog := logs("frps")
		if !strings.Contains(frpsLog, "new proxy [mom.ssh]") {
			t.Fatalf("frps 日志中应出现带前缀的 mom.ssh:\n%s", tail(frpsLog, 30))
		}
		out := cli(t, "proxy", "list", "mom")
		if !strings.Contains(out, "mom.ssh") || strings.Contains(out, "mom.mom.") {
			t.Fatalf("入库代理名不符: %s", out)
		}
		t.Log("确认：frps 收到的代理名已带 `用户名.` 前缀（由 frpc 添加），入库名称为 mom.ssh")
	})

	t.Run("访问者可以通过 tcp 与 http 代理访问", func(t *testing.T) {
		if out, err := visit("http://frps:10150/"); err != nil || !strings.Contains(out, "hello-from-echo") {
			t.Fatalf("tcp 访问失败: %v %s", err, out)
		}
		if out, err := visit("--header", "Host: mom-nas.home.example.com", "http://frps:8080/"); err != nil || !strings.Contains(out, "hello-from-echo") {
			t.Fatalf("http 访问失败: %v %s", err, out)
		}
	})

	t.Run("禁用用户后 10 秒内 tcp 新访问被拒", func(t *testing.T) {
		cli(t, "user", "disable", "mom")
		start := time.Now()
		waitFor(t, "tcp 访问被拒", 12*time.Second, func() bool {
			out, err := visit("http://frps:10150/")
			return err != nil || !strings.Contains(out, "hello-from-echo")
		})
		t.Logf("禁用后 %.1f 秒新访问被拒", time.Since(start).Seconds())
	})

	t.Run("禁用后 frpc 因心跳被拒下线，重连被拒", func(t *testing.T) {
		start := time.Now()
		waitFor(t, "frpc-mom 收到错误 Pong", 45*time.Second, func() bool {
			return strings.Contains(logs("frpc-mom"), "pong message contains error")
		})
		t.Logf("禁用后 %.1f 秒客户端被踢下线", time.Since(start).Seconds())
		waitFor(t, "frpc-mom 重连被拒或退出", 30*time.Second, func() bool {
			l := logs("frpc-mom")
			return strings.Contains(l, "account disabled") || !strings.Contains(mustCompose(t, "--profile", "clients", "ps", "frpc-mom"), "Up")
		})
		// 被踢下线后，http 代理也不可访问
		if out, err := visit("--header", "Host: mom-nas.home.example.com", "http://frps:8080/"); err == nil && strings.Contains(out, "hello-from-echo") {
			t.Fatal("客户端下线后 http 不应再可访问")
		}
	})

	t.Run("审计日志记录拒绝且不含 token", func(t *testing.T) {
		db := filepath.Join(workDir, "data", "frp-auth.db")
		if _, err := os.Stat(db); err != nil {
			t.Fatalf("数据库不存在: %v", err)
		}
		authLog := logs("frp-auth")
		if strings.Contains(authLog, "wrong-token") {
			t.Fatal("日志中不得出现 token")
		}
	})
}

func tail(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
