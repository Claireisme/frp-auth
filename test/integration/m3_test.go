//go:build integration

package integration

import (
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	bigSize = 8 << 20 // echo 容器里 /www/big 的大小
	midSize = 2 << 20 // /www/mid
)

// setupAdmin 完成首次设置并返回已登录的管理客户端。
func setupAdmin(t *testing.T) *adminClient {
	t.Helper()
	addr := strings.TrimSpace(mustCompose(t, "port", "frps", "7300"))
	c := newAdminClient(t, "http://"+addr)
	var m []string
	waitFor(t, "日志出现设置码", 20*time.Second, func() bool {
		m = setupCodeRe.FindStringSubmatch(logs("frp-auth"))
		return m != nil
	})
	c.must("POST", "/api/setup", map[string]string{"code": m[1], "username": "admin", "password": "it-admin-pass-1"}, nil)
	return c
}

// createUser 通过 API 创建用户，写出 frpc 配置（面板配置 + 管理接口 + 附加代理），返回用户 ID。
func createUser(t *testing.T, c *adminClient, name string, body map[string]any, proxies string) int64 {
	t.Helper()
	body["username"] = name
	var r struct {
		User struct {
			ID int64 `json:"id"`
		} `json:"user"`
	}
	c.must("POST", "/api/users", body, &r)
	cfg := c.text(fmt.Sprintf("/api/users/%d/frpc.toml", r.User.ID))
	full := "webServer.addr = \"0.0.0.0\"\nwebServer.port = 7400\nloginFailExit = true\n" + cfg + "\n" + proxies
	if err := os.WriteFile(filepath.Join(workDir, "cfg", name+".toml"), []byte(full), 0o644); err != nil {
		t.Fatal(err)
	}
	return r.User.ID
}

// updateUser 读取用户、修改若干字段后整体 PUT 回去。
func updateUser(t *testing.T, c *adminClient, id int64, change map[string]any) {
	t.Helper()
	var u map[string]any
	c.must("GET", fmt.Sprintf("/api/users/%d", id), nil, &u)
	body := map[string]any{}
	for _, k := range []string{"display_name", "status", "expire_at", "port_min", "port_max", "max_proxies", "allowed_types",
		"bandwidth_limit", "monthly_quota_bytes", "allowed_visitor_cidrs", "note"} {
		body[k] = u[k]
	}
	for k, v := range change {
		body[k] = v
	}
	c.must("PUT", fmt.Sprintf("/api/users/%d", id), body, nil)
}

type userTraffic struct {
	Month     int64 `json:"month_traffic_bytes"`
	OverQuota bool  `json:"over_quota"`
}

func traffic(t *testing.T, c *adminClient, id int64) userTraffic {
	t.Helper()
	var u userTraffic
	c.must("GET", fmt.Sprintf("/api/users/%d", id), nil, &u)
	return u
}

// download 从 tester 下载 URL 到 /dev/null；带 Host 头时用于访问 http 代理。返回错误输出。
func download(url string, headers ...string) (string, error) {
	args := []string{"exec", "-T", "tester", "wget", "-q", "-T", "60", "-O", "/dev/null"}
	for _, h := range headers {
		args = append(args, "--header", h)
	}
	return compose(append(args, url)...)
}

var busyboxRealRe = regexp.MustCompile(`real\s+(?:(\d+)m\s*)?([\d.]+)s`)

// timedDownload 在 tester 容器内用 busybox time 计时下载，排除 docker exec 本身的开销。
func timedDownload(t *testing.T, url string) time.Duration {
	t.Helper()
	out, err := compose("exec", "-T", "tester", "time", "wget", "-q", "-T", "60", "-O", "/dev/null", url)
	if err != nil {
		t.Fatalf("下载 %s 失败: %v %s", url, err, out)
	}
	m := busyboxRealRe.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("无法解析计时输出: %s", out)
	}
	min, _ := strconv.Atoi(m[1])
	sec, _ := strconv.ParseFloat(m[2], 64)
	return time.Duration((float64(min)*60 + sec) * float64(time.Second))
}

func waitRunning(t *testing.T, svc string, n int) {
	t.Helper()
	waitFor(t, svc+" 代理全部运行", 40*time.Second, func() bool {
		st := frpcStatus(t, svc)
		running := 0
		for _, p := range st {
			if p.Status == "running" {
				running++
			}
		}
		return running == n
	})
}

func hostGet(url, ua string) (int, string) {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("User-Agent", ua)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestM3 逐条验证 SPEC 第 12 节 M3 验收项中需要真实 frps / frpc / Caddy 的部分。
func TestM3(t *testing.T) {
	if os.Getenv("FRP_VERSION") == "" {
		os.Setenv("FRP_VERSION", "v0.72.0")
	}
	os.RemoveAll(filepath.Join(workDir, "cfg"))
	os.RemoveAll(filepath.Join(workDir, "data"))
	os.MkdirAll(filepath.Join(workDir, "cfg"), 0o755)
	os.MkdirAll(filepath.Join(workDir, "data"), 0o777)
	os.Chmod(filepath.Join(workDir, "data"), 0o777)

	compose("--profile", "clients", "down", "-v", "--remove-orphans")
	mustCompose(t, "up", "-d", "--build", "frps", "frp-auth", "caddy", "echo", "tester")
	t.Cleanup(func() {
		if t.Failed() {
			for _, s := range []string{"frps", "frp-auth", "caddy", "frpc-tr", "frpc-qt", "frpc-web"} {
				t.Logf("==== %s 日志 ====\n%s", s, tail(logs(s), 30))
			}
		}
		if os.Getenv("IT_KEEP") == "" {
			compose("--profile", "clients", "down", "-v", "--remove-orphans")
		}
	})
	waitFor(t, "frp-auth 启动", 30*time.Second, func() bool { return strings.Contains(logs("frp-auth"), "插件接口已启动") })
	c := setupAdmin(t)

	tr := createUser(t, c, "tr", map[string]any{"port_min": 11000, "port_max": 11099, "allowed_types": []string{"tcp"}},
		proxyBlock("dl", "tcp", "remotePort = 11000"))
	createUser(t, c, "bw", map[string]any{"port_min": 11100, "port_max": 11199, "allowed_types": []string{"tcp"}, "bandwidth_limit": "512KB"},
		proxyBlock("dl", "tcp", "remotePort = 11100"))
	qt := createUser(t, c, "qt", map[string]any{"port_min": 11200, "port_max": 11299, "allowed_types": []string{"tcp"}, "monthly_quota_bytes": 3 << 20},
		proxyBlock("dl", "tcp", "remotePort = 11200"))
	web := createUser(t, c, "web", map[string]any{"port_min": 11300, "port_max": 11399, "allowed_types": []string{"tcp", "http"},
		"subdomains": []string{"web3"}, "allowed_visitor_cidrs": []string{"10.255.255.0/24"}},
		proxyBlock("site", "http", `subdomain = "web3"`)+proxyBlock("ssh", "tcp", "remotePort = 11300"))

	mustCompose(t, "--profile", "clients", "up", "-d", "frpc-tr", "frpc-bw", "frpc-qt", "frpc-web")
	waitRunning(t, "frpc-tr", 1)
	waitRunning(t, "frpc-bw", 1)
	waitRunning(t, "frpc-qt", 1)
	waitRunning(t, "frpc-web", 2)

	t.Run("统计流量与实际流量误差小于 5%", func(t *testing.T) {
		if out, err := download("http://frps:11000/big"); err != nil {
			t.Fatalf("下载失败: %v %s", err, out)
		}
		var got int64
		waitFor(t, "流量入库", 20*time.Second, func() bool {
			got = traffic(t, c, tr).Month
			return got >= bigSize
		})
		time.Sleep(4 * time.Second) // 再多等一轮，确认不会继续增长
		got = traffic(t, c, tr).Month
		errPct := math.Abs(float64(got-bigSize)) / bigSize * 100
		t.Logf("实际 %d 字节，统计 %d 字节，误差 %.3f%%", bigSize, got, errPct)
		if errPct >= 5 {
			t.Fatalf("误差 %.2f%% 超过 5%%", errPct)
		}
	})

	t.Run("带宽限制：实测速度不超过上限的 110%", func(t *testing.T) {
		// frp 用令牌桶限速，桶容量为 1 秒的额度：开头 512 KB 会瞬间发出，之后按上限匀速。
		// 用 8 MiB 下载让突发部分的影响降到 7% 以内，测的是持续速度。
		d := timedDownload(t, "http://frps:11100/big")
		limit := 512.0 * 1024
		speed := float64(bigSize) / d.Seconds()
		t.Logf("下载 %d 字节用时 %.2f 秒，平均 %.0f KB/s，上限 512 KB/s（%.0f%%）", bigSize, d.Seconds(), speed/1024, speed/limit*100)
		if speed > limit*1.1 {
			t.Fatalf("速度 %.0f KB/s 超过上限的 110%%", speed/1024)
		}
		// 对照：不限速的用户明显更快，说明限速确实来自配置
		d2 := timedDownload(t, "http://frps:11000/big")
		t.Logf("不限速对照：%.2f 秒", d2.Seconds())
		if d2*3 > d {
			t.Fatalf("不限速对照应明显更快")
		}
	})

	t.Run("超出配额后新访问连接与新登录被拒，调整配额立即恢复", func(t *testing.T) {
		if out, err := download("http://frps:11200/big"); err != nil {
			t.Fatalf("下载失败: %v %s", err, out)
		}
		waitFor(t, "标记为超配额", 15*time.Second, func() bool { return traffic(t, c, qt).OverQuota })
		if _, err := download("http://frps:11200/"); err == nil {
			t.Fatal("超配额后新访问连接应被拒")
		}
		waitFor(t, "frpc-qt 心跳被拒", 45*time.Second, func() bool {
			return strings.Contains(logs("frpc-qt"), "monthly traffic quota exceeded")
		})
		mustCompose(t, "--profile", "clients", "up", "-d", "--force-recreate", "frpc-qt")
		waitFor(t, "重新登录被拒", 30*time.Second, func() bool {
			l := logs("frpc-qt")
			return strings.Contains(l, "monthly traffic quota exceeded") && !strings.Contains(l, "login to server success")
		})
		var logsResp struct {
			Total int `json:"total"`
		}
		c.must("GET", fmt.Sprintf("/api/logs?action=quota_exceeded&user_id=%d", qt), nil, &logsResp)
		if logsResp.Total != 1 {
			t.Fatalf("quota_exceeded 应记录一次，实际 %d", logsResp.Total)
		}
		// 次月自动恢复由单元测试覆盖（stats.TestQuotaExceededAndNextMonth）；这里验证调高配额立即生效
		updateUser(t, c, qt, map[string]any{"monthly_quota_bytes": 0})
		mustCompose(t, "--profile", "clients", "up", "-d", "--force-recreate", "frpc-qt")
		waitFor(t, "取消配额后重新登录", 30*time.Second, func() bool { return strings.Contains(logs("frpc-qt"), "login to server success") })
	})

	viaCaddy := func() (string, error) {
		return compose("exec", "-T", "tester", "wget", "-qO-", "-T", "5", "--header", "Host: web3.home.example.com", "http://frps:8081/")
	}
	t.Run("白名单之外的 IP 被拒（tcp 经 NewUserConn，http 经 Caddy forward_auth）", func(t *testing.T) {
		if out, err := visit("http://frps:11300/"); err == nil && strings.Contains(out, "hello-from-echo") {
			t.Fatal("tcp：白名单外应被拒")
		}
		out, err := viaCaddy()
		if err == nil || !strings.Contains(out, "403") {
			t.Fatalf("http：白名单外应 403，得到 %v %s", err, out)
		}
		updateUser(t, c, web, map[string]any{"allowed_visitor_cidrs": []string{"0.0.0.0/0"}})
		if out, err := visit("http://frps:11300/"); err != nil || !strings.Contains(out, "hello-from-echo") {
			t.Fatalf("tcp：放开白名单后应可访问: %v %s", err, out)
		}
		if out, err := viaCaddy(); err != nil || !strings.Contains(out, "hello-from-echo") {
			t.Fatalf("http：放开白名单后应可访问: %v %s", err, out)
		}
	})

	t.Run("禁用用户后 http 子域名的新请求立即被拒", func(t *testing.T) {
		c.must("POST", fmt.Sprintf("/api/users/%d/disable", web), nil, nil)
		t0 := time.Now()
		out, err := viaCaddy()
		if err == nil || !strings.Contains(out, "403") {
			t.Fatalf("禁用后应立即 403，得到 %v %s", err, out)
		}
		t.Logf("禁用后 %.2f 秒内 http 请求已被拒", time.Since(t0).Seconds())
		c.must("POST", fmt.Sprintf("/api/users/%d/enable", web), nil, nil)
	})

	t.Run("Caddy 按需证书询问只放行已分配域名，且只接受回环来源", func(t *testing.T) {
		ask := func(d string) error {
			_, err := compose("exec", "-T", "caddy", "wget", "-qO-", "-T", "3", "http://127.0.0.1:7300/caddy/ask?domain="+d)
			return err
		}
		if ask("web3.home.example.com") != nil {
			t.Fatal("已分配的子域名应放行")
		}
		if ask("nobody.home.example.com") == nil {
			t.Fatal("未分配的子域名应拒绝")
		}
		if code, _ := hostGet(c.base+"/caddy/ask?domain=web3.home.example.com", "curl/8"); code != 403 {
			t.Fatalf("非回环来源应 403，得到 %d", code)
		}
	})

	t.Run("一次性安装链接用过一次后失效，生成的配置通过 frpc verify", func(t *testing.T) {
		var link struct {
			Path string `json:"path"`
		}
		c.must("POST", fmt.Sprintf("/api/users/%d/install-links", tr), map[string]any{"platform": "linux", "examples": []string{"ssh"}}, &link)
		if code, body := hostGet(c.base+link.Path, "Mozilla/5.0 (WeChat)"); code != 200 || strings.Contains(body, "metadatas.token") {
			t.Fatalf("浏览器打开应只显示提示: %d", code)
		}
		code, script := hostGet(c.base+link.Path, "curl/8.5.0")
		if code != 200 || !strings.HasPrefix(script, "#!/bin/sh") {
			t.Fatalf("应下发脚本: %d", code)
		}
		cmd := exec.Command("docker", "compose", "exec", "-T", "tester", "sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("脚本语法错误: %v %s", err, out)
		}
		if code, _ := hostGet(c.base+link.Path, "curl/8.5.0"); code != 410 {
			t.Fatalf("用过一次后应 410，得到 %d", code)
		}

		c.must("POST", fmt.Sprintf("/api/users/%d/install-links", tr), map[string]any{"platform": "docker", "examples": []string{"ssh", "nas"}}, &link)
		code, cfg := hostGet(c.base+link.Path, "curl/8.5.0")
		if code != 200 {
			t.Fatalf("docker 平台应下发配置: %d", code)
		}
		os.WriteFile(filepath.Join(workDir, "cfg", "inst.toml"), []byte(cfg), 0o644)
		res := mustCompose(t, "run", "--rm", "--no-deps", "--entrypoint", "/usr/bin/frpc", "frpc-tr", "verify", "-c", "/cfg/inst.toml")
		if !strings.Contains(res, "syntax is ok") {
			t.Fatalf("frpc verify 未通过: %s", res)
		}
		if code, _ := hostGet(c.base+link.Path, "curl/8.5.0"); code != 410 {
			t.Fatalf("用过一次后应 410，得到 %d", code)
		}
	})

	t.Run("重启 frps 后当天流量不丢失、不重复累加", func(t *testing.T) {
		before := traffic(t, c, tr).Month
		// frp-auth 与 Caddy 共享 frps 的网络命名空间，需随之重启；生产中 network_mode: host 只需重启 frps
		mustCompose(t, "restart", "frps")
		mustCompose(t, "restart", "frp-auth", "caddy")
		c.base = "http://" + strings.TrimSpace(mustCompose(t, "port", "frps", "7300")) // 重启后宿主机端口会变
		waitFor(t, "管理面板恢复", 30*time.Second, func() bool {
			code, _ := hostGet(c.base+"/healthz", "curl/8")
			return code == 200
		})
		waitFor(t, "frpc-tr 重新上线", 90*time.Second, func() bool {
			out, err := visit("http://frps:11000/")
			return err == nil && strings.Contains(out, "hello-from-echo")
		})
		time.Sleep(7 * time.Second) // 至少两轮采集
		after := traffic(t, c, tr).Month
		t.Logf("重启前 %d，重启后 %d", before, after)
		if after < before || after > before+64<<10 {
			t.Fatalf("重启后统计应基本不变（只多出少量探测流量）：%d → %d", before, after)
		}
		if out, err := download("http://frps:11000/big"); err != nil {
			t.Fatalf("下载失败: %v %s", err, out)
		}
		var final int64
		waitFor(t, "新流量入库", 20*time.Second, func() bool {
			final = traffic(t, c, tr).Month
			return final >= after+bigSize
		})
		if final > after+bigSize+bigSize/20 {
			t.Fatalf("重启后新流量统计偏大：%d → %d", after, final)
		}
		t.Logf("重启后再下载 8 MiB：%d → %d", after, final)
	})

	t.Run("日志中不含 token", func(t *testing.T) {
		b, _ := os.ReadFile(filepath.Join(workDir, "cfg", "tr.toml"))
		tok := regexp.MustCompile(`metadatas.token = "(.+)"`).FindSubmatch(b)
		if tok == nil {
			t.Fatal("配置中没有 token")
		}
		if strings.Contains(logs("frp-auth"), string(tok[1])) || strings.Contains(logs("caddy"), string(tok[1])) {
			t.Fatal("日志中出现了 token")
		}
	})
}
