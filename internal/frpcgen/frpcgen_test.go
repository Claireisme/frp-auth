package frpcgen

import (
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestRenderAndParse(t *testing.T) {
	ex, err := BuildExamples([]string{"ssh", "web", "nas", "ssh"}, 10100, 10199, []string{"mom-nas"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := Render(Data{
		DisplayName: "妈妈\n[[proxies]]\nname = \"evil\"", GeneratedAt: "2026-12-05", PortMin: 10100, PortMax: 10199,
		Subdomains: []string{"mom-nas"}, SubdomainHost: "home.example.com", ServerAddr: "frp.example.com", ServerPort: 7000,
		Username: "mom", GlobalToken: `g"lo\bal`, UserToken: "tok", TLS: true, Examples: ex,
	})
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		ServerAddr string `toml:"serverAddr"`
		User       string `toml:"user"`
		Auth       struct {
			Token string `toml:"token"`
		} `toml:"auth"`
		Metadatas map[string]string `toml:"metadatas"`
		Transport struct {
			HeartbeatInterval int `toml:"heartbeatInterval"`
		} `toml:"transport"`
		Proxies []struct {
			Name       string `toml:"name"`
			Type       string `toml:"type"`
			RemotePort int    `toml:"remotePort"`
			Subdomain  string `toml:"subdomain"`
		} `toml:"proxies"`
	}
	if _, err := toml.Decode(string(out), &parsed); err != nil {
		t.Fatalf("生成的配置不是合法 TOML: %v\n%s", err, out)
	}
	if parsed.Auth.Token != `g"lo\bal` || parsed.Metadatas["token"] != "tok" || parsed.User != "mom" || parsed.Transport.HeartbeatInterval != 30 {
		t.Fatalf("解析结果不符: %+v", parsed)
	}
	if len(parsed.Proxies) != 3 {
		t.Fatalf("显示名中的换行不应注入代理，实际 %d 个: %+v", len(parsed.Proxies), parsed.Proxies)
	}
	if parsed.Proxies[0].RemotePort != 10100 || parsed.Proxies[1].Subdomain != "mom-nas" || parsed.Proxies[2].RemotePort != 10101 {
		t.Fatalf("示例代理不符: %+v", parsed.Proxies)
	}
	if !strings.Contains(string(out), "mom-nas.home.example.com") {
		t.Fatal("注释中应列出完整子域名")
	}
}

func TestBuildExamplesErrors(t *testing.T) {
	if _, err := BuildExamples([]string{"ftp"}, 1, 10, nil); err == nil {
		t.Fatal("未知示例应报错")
	}
	if _, err := BuildExamples([]string{"web"}, 1, 10, nil); err == nil {
		t.Fatal("无子域名时 web 应报错")
	}
	if _, err := BuildExamples([]string{"ssh", "rdp"}, 1, 1, nil); err == nil {
		t.Fatal("端口不够应报错")
	}
	ex, err := BuildExamples(nil, 1, 1, nil)
	if err != nil || len(ex) != 0 {
		t.Fatal("空列表应返回空")
	}
}

func TestQuoteTOML(t *testing.T) {
	cases := map[string]string{
		"a":      `"a"`,
		"a\"b":   `"a\"b"`,
		"a\\b":   `"a\\b"`,
		"a\nb\t": `"a\nb\t"`,
		"\r\x01": `"\r\u0001"`,
		"中文":     `"中文"`,
	}
	for in, want := range cases {
		if got := QuoteTOML(in); got != want {
			t.Errorf("QuoteTOML(%q)=%s，期望 %s", in, got, want)
		}
	}
	if CommentSafe("a\nb\x00") != "a b " {
		t.Fatal("CommentSafe 结果不符")
	}
}
