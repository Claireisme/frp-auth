// Package installer 生成家人端一键安装内容（SPEC 7、11.8）：Linux / macOS 安装脚本、Windows 安装包、NAS 用的配置文件。
// 生成内容都内嵌了该用户的 frpc.toml（含 token），只通过一次性链接下发。
package installer

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"fmt"
	"strings"
	"text/template"
	"time"
)

// 平台
const (
	Linux   = "linux"
	Darwin  = "darwin"
	Windows = "windows"
	Docker  = "docker"
)

// Platforms 是允许生成安装链接的平台。
var Platforms = []string{Linux, Darwin, Windows, Docker}

func ValidPlatform(p string) bool {
	for _, v := range Platforms {
		if v == p {
			return true
		}
	}
	return false
}

// IsScript 表示该平台的下载内容由命令行工具（curl / wget）读取，而不是浏览器。
func IsScript(p string) bool { return p != Windows }

//go:embed install.sh.tmpl
var shTmplSrc string

//go:embed install.ps1.tmpl
var ps1TmplSrc string

var (
	shTmpl  = template.Must(template.New("sh").Parse(shTmplSrc))
	ps1Tmpl = template.Must(template.New("ps1").Parse(ps1TmplSrc))
)

const batSrc = `@echo off
setlocal
cd /d "%~dp0"
net session >nul 2>&1
if %errorlevel% neq 0 (
  echo Requesting administrator permission...
  powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
  exit /b
)
powershell -NoProfile -ExecutionPolicy Bypass -File "%~dp0install.ps1"
pause
`

// Params 是生成安装内容所需的数据。Version、DownloadBase 已在加载配置时严格校验。
type Params struct {
	User         string // 用户名（已符合 ^[a-z0-9_-]{2,32}$）
	Version      string
	DownloadBase string
	Config       []byte // 渲染好的 frpc.toml
	Now          time.Time
	// IP 模式：DownloadBase 是本服务器的自签 HTTPS 地址，下载时按证书指纹校验（DECISIONS 第 59 条）
	PinPubKey     string // curl --pinnedpubkey 格式 sha256//<base64>
	PinCertSHA256 string // 证书 SHA-256（64 位大写十六进制），Windows 校验用
}

// Output 是 /i/:code 的响应内容。
type Output struct {
	ContentType string
	Filename    string // 非空时作为附件下载
	Body        []byte
}

// Build 按平台生成安装内容。
func Build(platform string, p Params) (*Output, error) {
	switch platform {
	case Linux, Darwin:
		b, err := Script(p)
		if err != nil {
			return nil, err
		}
		return &Output{ContentType: "text/x-shellscript; charset=utf-8", Body: b}, nil
	case Windows:
		b, err := WindowsZip(p)
		if err != nil {
			return nil, err
		}
		return &Output{ContentType: "application/zip", Filename: "frpc-" + p.User + ".zip", Body: b}, nil
	case Docker:
		return &Output{ContentType: "text/plain; charset=utf-8", Body: p.Config}, nil
	}
	return nil, fmt.Errorf("不支持的平台 %q", platform)
}

// Script 生成 Linux / macOS 通用的安装脚本。配置用带随机定界符的 quoted heredoc 写入，不做任何 shell 展开。
func Script(p Params) ([]byte, error) {
	eof, err := delimiter(p.Config)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	err = shTmpl.Execute(&buf, map[string]any{
		"User": p.User, "Version": p.Version, "DownloadBase": p.DownloadBase, "PinPubKey": p.PinPubKey,
		"Config": strings.TrimRight(string(p.Config), "\n"), "EOF": eof,
	})
	return buf.Bytes(), err
}

// delimiter 生成不会出现在配置中的 heredoc 定界符。
func delimiter(config []byte) (string, error) {
	for i := 0; i < 5; i++ {
		b := make([]byte, 8)
		if _, err := rand.Read(b); err != nil {
			return "", err
		}
		d := "FRPC_TOML_" + strings.ToUpper(hex.EncodeToString(b))
		if !bytes.Contains(config, []byte(d)) {
			return d, nil
		}
	}
	return "", fmt.Errorf("无法生成定界符")
}

// WindowsZip 生成 Windows 安装包：install.bat（双击，自动请求管理员权限）+ install.ps1 + frpc.toml。
// frpc.exe 由 install.ps1 从 DownloadBase 下载，不打包进来（见 DECISIONS 第 36 条）。
func WindowsZip(p Params) ([]byte, error) {
	var ps1 bytes.Buffer
	ps1.WriteString("\xef\xbb\xbf") // Windows PowerShell 5.1 需要 BOM 才按 UTF-8 读取中文
	if err := ps1Tmpl.Execute(&ps1, map[string]any{"User": p.User, "Version": p.Version, "DownloadBase": p.DownloadBase, "PinCertSHA256": p.PinCertSHA256}); err != nil {
		return nil, err
	}
	readme := "双击 install.bat，按提示允许管理员权限即可完成安装。\r\n" +
		"安装后 frpc 会在后台运行并开机自动启动。\r\n" +
		"frpc.toml 含连接凭据，安装完成后请删除本文件夹，不要转发给他人。\r\n"
	files := []struct {
		name string
		body []byte
	}{
		{"install.bat", crlf([]byte(batSrc))},
		{"install.ps1", crlf(ps1.Bytes())},
		{"frpc.toml", p.Config},
		{"README.txt", append([]byte("\xef\xbb\xbf"), readme...)},
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	dir := "frpc-" + p.User + "/"
	for _, f := range files {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: dir + f.name, Method: zip.Deflate, Modified: p.Now})
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(f.body); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func crlf(b []byte) []byte {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	return []byte(strings.ReplaceAll(s, "\n", "\r\n"))
}
