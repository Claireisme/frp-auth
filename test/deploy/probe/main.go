// probe 是部署端到端测试（test/deploy/e2e.sh）用的小工具，运行在与套装相同的网络命名空间里，
// 所有连接都拨到 127.0.0.1（相当于 DNS 已指向本机），通过 Caddy 的 HTTPS 访问管理面板。
// 管理员密码从环境变量 PROBE_PASSWORD 读取，不出现在命令行与输出中。
// IP 模式：PROBE_PANEL 指定面板地址（如 https://127.0.0.1:8444），PROBE_PIN 指定证书公钥指纹（sha256//...），
// 设置后只接受该公钥的证书，与家人端 curl --pinnedpubkey 的校验方式相同。
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"strings"
	"time"
)

var panel = envOr("PROBE_PANEL", "https://panel.e2e.test")

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// pinCheck 只接受公钥指纹等于 PROBE_PIN 的证书（未设置时不校验，测试用 Caddy 自签证书）
func pinCheck(cs tls.ConnectionState) error {
	pin := os.Getenv("PROBE_PIN")
	if pin == "" {
		return nil
	}
	sum := sha256.Sum256(cs.PeerCertificates[0].RawSubjectPublicKeyInfo)
	if got := "sha256//" + base64.StdEncoding.EncodeToString(sum[:]); got != pin {
		return fmt.Errorf("证书公钥指纹不符：%s", got)
	}
	return nil
}

func client() *http.Client {
	jar, _ := cookiejar.New(nil)
	d := &net.Dialer{Timeout: 5 * time.Second}
	return &http.Client{
		Jar:     jar,
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			// 测试用 Caddy 自签证书（local_certs）
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true, VerifyConnection: pinCheck},
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				_, port, _ := net.SplitHostPort(addr)
				return d.DialContext(ctx, network, "127.0.0.1:"+port)
			},
		},
	}
}

func call(c *http.Client, method, path string, body any) (int, json.RawMessage, string) {
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, panel+path, r)
	req.Header.Set("Origin", panel)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.Do(req)
	if err != nil {
		fail("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var env struct {
		Msg  string          `json:"msg"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(raw, &env) == nil && env.Data != nil {
		return resp.StatusCode, env.Data, env.Msg
	}
	return resp.StatusCode, nil, string(raw)
}

func must(c *http.Client, method, path string, body, out any) {
	code, data, msg := call(c, method, path, body)
	if code != http.StatusOK {
		fail("%s %s 期望 200，得到 %d：%s", method, path, code, msg)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			fail("解析 %s 响应失败: %v", path, err)
		}
	}
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "probe: "+format+"\n", a...)
	os.Exit(1)
}

func login(c *http.Client) {
	must(c, "POST", "/api/auth/login", map[string]string{"username": "admin", "password": os.Getenv("PROBE_PASSWORD")}, nil)
}

func main() {
	if len(os.Args) < 2 {
		fail("用法：probe setup <设置码> | login | adduser <用户名> <子域名> | users | get <URL>")
	}
	c := client()
	switch os.Args[1] {
	case "setup":
		must(c, "POST", "/api/setup", map[string]string{"code": os.Args[2], "username": "admin", "password": os.Getenv("PROBE_PASSWORD")}, nil)
	case "login":
		login(c)
	case "adduser":
		// 创建用户并输出完整的 frpc.toml：一个 tcp 代理（用户端口段第一个端口）+ 一个 http 子域名，都指向本机面板
		login(c)
		var r struct {
			User struct {
				ID      int64 `json:"id"`
				PortMin int   `json:"port_min"`
			} `json:"user"`
		}
		must(c, "POST", "/api/users", map[string]any{
			"username": os.Args[2], "max_proxies": 5, "allowed_types": []string{"tcp", "http"}, "subdomains": []string{os.Args[3]},
		}, &r)
		code, _, cfg := call(c, "GET", fmt.Sprintf("/api/users/%d/frpc.toml", r.User.ID), nil)
		if code != 200 {
			fail("下载配置失败 %d", code)
		}
		// 两个代理都指向本机管理面板（PROBE_LOCAL_PORT，默认 7300）
		local := os.Getenv("PROBE_LOCAL_PORT")
		if local == "" {
			local = "7300"
		}
		fmt.Print(cfg)
		fmt.Printf("\n[[proxies]]\nname = \"tcp\"\ntype = \"tcp\"\nlocalIP = \"127.0.0.1\"\nlocalPort = %s\nremotePort = %d\n", local, r.User.PortMin)
		fmt.Printf("\n[[proxies]]\nname = \"web\"\ntype = \"http\"\nlocalIP = \"127.0.0.1\"\nlocalPort = %s\nsubdomain = %q\n", local, os.Args[3])
		fmt.Fprintf(os.Stderr, "port=%d\n", r.User.PortMin)
	case "users":
		login(c)
		var users []struct {
			Username string `json:"username"`
		}
		code, data, msg := call(c, "GET", "/api/users", nil)
		if code != 200 {
			fail("列出用户失败 %d %s", code, msg)
		}
		// 兼容 {items:[...]} 与直接数组两种形态
		var wrap struct {
			Items json.RawMessage `json:"items"`
		}
		if json.Unmarshal(data, &wrap) == nil && wrap.Items != nil {
			data = wrap.Items
		}
		if err := json.Unmarshal(data, &users); err != nil {
			fail("解析用户列表失败: %v", err)
		}
		for _, u := range users {
			fmt.Println(u.Username)
		}
	case "ipmode":
		// IP 模式检查：设置页显示证书指纹且不提供 http 代理；用户 alice（id 1）的安装链接带公钥指纹，
		// 脚本从本机 /dl/frpc/ 下载 frpc，且该文件可下载
		ver, arch := os.Args[2], os.Args[3]
		login(c)
		var st struct {
			HTTPProxies  bool     `json:"http_proxies"`
			DefaultTypes []string `json:"default_types"`
			Fingerprint  string   `json:"fingerprint"`
		}
		must(c, "GET", "/api/settings", nil, &st)
		if st.HTTPProxies || st.Fingerprint == "" || strings.Join(st.DefaultTypes, ",") != "tcp,udp" {
			fail("设置不符: %+v", st)
		}
		var link struct {
			Path string `json:"path"`
			Pin  string `json:"pin"`
		}
		must(c, "POST", "/api/users/1/install-links", map[string]any{"platform": "linux"}, &link)
		if link.Pin != os.Getenv("PROBE_PIN") {
			fail("安装链接的指纹 %q 与证书不符", link.Pin)
		}
		req, _ := http.NewRequest("GET", panel+link.Path, nil)
		req.Header.Set("User-Agent", "curl/8.5.0")
		resp, err := c.Do(req)
		if err != nil {
			fail("下载安装脚本: %v", err)
		}
		script, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		base := panel + "/dl/frpc"
		if !strings.Contains(string(script), `PIN="`+link.Pin+`"`) || !strings.Contains(string(script), `DOWNLOAD_BASE="`+base+`"`) {
			fail("安装脚本没有按指纹从本机下载 frpc")
		}
		pkg := fmt.Sprintf("%s/v%s/frp_%s_linux_%s.tar.gz", base, ver, ver, arch)
		resp, err = c.Get(pkg)
		if err != nil {
			fail("下载 %s: %v", pkg, err)
		}
		n, _ := io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || n < 1<<20 {
			fail("下载 %s：状态 %d，%d 字节", pkg, resp.StatusCode, n)
		}
		fmt.Printf("frpc=%d\n", n)
	case "get":
		resp, err := c.Get(os.Args[2])
		if err != nil {
			fail("%v", err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		fmt.Println(strings.TrimSpace(string(b)))
		if resp.StatusCode != 200 {
			fail("状态码 %d", resp.StatusCode)
		}
	default:
		fail("未知命令 %s", os.Args[1])
	}
}
