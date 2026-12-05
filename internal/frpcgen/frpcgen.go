// Package frpcgen 渲染家庭成员的 frpc.toml。所有值都经过 TOML 转义，防止注入额外配置项。
package frpcgen

import (
	"bytes"
	"fmt"
	"strings"
	"text/template"
	"unicode"
)

// Example 是一个示例代理。
type Example struct {
	Name       string
	Type       string
	LocalPort  int
	RemotePort int
	Subdomain  string
}

// Data 是模板数据。
type Data struct {
	DisplayName   string
	GeneratedAt   string
	PortMin       int
	PortMax       int
	Subdomains    []string
	SubdomainHost string
	ServerAddr    string
	ServerPort    int
	Username      string
	GlobalToken   string
	UserToken     string
	TLS           bool
	Examples      []Example
}

const tmplText = `# {{c .DisplayName}} 的 frp 客户端配置，生成于 {{c .GeneratedAt}}
# 用户名：{{c .Username}}
# 可用端口：{{.PortMin}}-{{.PortMax}}
{{- if .Subdomains}}
# 可用子域名：{{range .Subdomains}}{{c .}}.{{c $.SubdomainHost}} {{end}}
{{- end}}
# 本文件含登录凭证，请勿外传。

serverAddr = {{q .ServerAddr}}
serverPort = {{.ServerPort}}
user = {{q .Username}}

auth.method = "token"
auth.token = {{q .GlobalToken}}
metadatas.token = {{q .UserToken}}

transport.tls.enable = {{.TLS}}
transport.heartbeatInterval = 30
transport.heartbeatTimeout = 90
{{range .Examples}}
[[proxies]]
name = {{q .Name}}
type = {{q .Type}}
localIP = "127.0.0.1"
localPort = {{.LocalPort}}
{{- if .RemotePort}}
remotePort = {{.RemotePort}}
{{- end}}
{{- if .Subdomain}}
subdomain = {{q .Subdomain}}
{{- end}}
{{end}}`

var tmpl = template.Must(template.New("frpc").Funcs(template.FuncMap{
	"q": QuoteTOML,
	"c": CommentSafe,
}).Parse(tmplText))

// Render 渲染 frpc.toml。
func Render(d Data) ([]byte, error) {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, d); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// QuoteTOML 把字符串编码为 TOML 基本字符串（带双引号）。
func QuoteTOML(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if unicode.IsControl(r) || r == unicode.ReplacementChar {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// CommentSafe 去掉换行与控制字符，用于注释行。
func CommentSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

// 可选示例代理：SSH、远程桌面、Web、NAS（SPEC 第 7 节）
var exampleDefs = map[string]Example{
	"ssh": {Name: "ssh", Type: "tcp", LocalPort: 22},
	"rdp": {Name: "rdp", Type: "tcp", LocalPort: 3389},
	"web": {Name: "web", Type: "http", LocalPort: 80},
	"nas": {Name: "nas", Type: "tcp", LocalPort: 5000},
}

// ExampleKeys 是支持的示例名，按固定顺序。
var ExampleKeys = []string{"ssh", "rdp", "web", "nas"}

// BuildExamples 按 keys 生成示例代理；tcp 端口从用户端口段起依次取用，web 使用第一个子域名。
func BuildExamples(keys []string, portMin, portMax int, subdomains []string) ([]Example, error) {
	var out []Example
	next := portMin
	seen := map[string]bool{}
	for _, k := range keys {
		k = strings.TrimSpace(strings.ToLower(k))
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		ex, ok := exampleDefs[k]
		if !ok {
			return nil, fmt.Errorf("未知的示例 %q，可选：%s", k, strings.Join(ExampleKeys, ","))
		}
		if ex.Type == "http" {
			if len(subdomains) == 0 {
				return nil, fmt.Errorf("示例 web 需要该用户至少有一个子域名")
			}
			ex.Subdomain = subdomains[0]
		} else {
			if next > portMax {
				return nil, fmt.Errorf("端口段 %d-%d 不够分配示例代理", portMin, portMax)
			}
			ex.RemotePort = next
			next++
		}
		out = append(out, ex)
	}
	return out, nil
}
