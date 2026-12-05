package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=" // 32 字节

func writeCfg(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadOK(t *testing.T) {
	p := writeCfg(t, `
[security]
secret_key = "`+validKey+`"
[frps]
subdomain_host = "Home.Example.com."
allow_ports = "10000-10999"
[frps.dashboard]
password = "x"
`)
	t.Setenv("FRP_AUTH_FRPS_DASHBOARD_PASSWORD", "from-env")
	t.Setenv("FRP_AUTH_FRPS_BIND_PORT", "7001")
	t.Setenv("FRP_AUTH_FRPS_TLS", "false")
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.Frps.Dashboard.Password != "from-env" || c.Frps.BindPort != 7001 || c.Frps.TLS {
		t.Fatalf("环境变量覆盖未生效: %+v", c.Frps)
	}
	if c.AllowPortMin != 10000 || c.AllowPortMax != 10999 {
		t.Fatal("allow_ports 解析错误")
	}
	if c.Frps.SubdomainHost != "home.example.com" {
		t.Fatalf("subdomain_host 未规范化: %q", c.Frps.SubdomainHost)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := map[string]string{
		"secret_key 为空":  ``,
		"不是合法的 base64":    `[security]` + "\n" + `secret_key = "%%%"`,
		"至少需要 32 字节":      `[security]` + "\n" + `secret_key = "YWJj"`,
		"必须监听回环地址":        "[security]\nsecret_key = \"" + validKey + "\"\n[server]\nplugin_listen = \"0.0.0.0:7200\"",
		"allow_ports":     "[security]\nsecret_key = \"" + validKey + "\"\n[frps]\nallow_ports = \"9-1\"",
		"timezone 无效":     "timezone = \"Mars/Base\"\n[security]\nsecret_key = \"" + validKey + "\"",
		"poll_interval":   "[security]\nsecret_key = \"" + validKey + "\"\n[stats]\npoll_interval = \"abc\"",
	}
	for want, body := range cases {
		_, err := Load(writeCfg(t, body))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("期望错误包含 %q，实际 %v", want, err)
		}
	}
}

func TestEnvBadInt(t *testing.T) {
	t.Setenv("FRP_AUTH_FRPS_BIND_PORT", "abc")
	t.Setenv("FRP_AUTH_SECURITY_SECRET_KEY", validKey)
	if _, err := Load(""); err == nil {
		t.Fatal("非整数环境变量应报错")
	}
}

func TestRequireLoopback(t *testing.T) {
	for _, ok := range []string{"127.0.0.1:1", "[::1]:2"} {
		if err := RequireLoopback(ok); err != nil {
			t.Errorf("%s 应通过: %v", ok, err)
		}
	}
	for _, bad := range []string{"0.0.0.0:1", "localhost:1", ":7200", "10.0.0.1:1", "x"} {
		if err := RequireLoopback(bad); err == nil {
			t.Errorf("%s 应被拒绝", bad)
		}
	}
}
