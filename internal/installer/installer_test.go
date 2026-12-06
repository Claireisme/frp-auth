package installer

import (
	"archive/zip"
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var params = Params{
	User: "mom", Version: "0.72.0", DownloadBase: "https://github.com/fatedier/frp/releases/download",
	Config: []byte("serverAddr = \"frp.example.com\"\n# 含 $HOME 和 `反引号` 与 $(whoami)\nmetadatas.token = \"abc\"\n"),
	Now:    time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC),
}

func TestScript(t *testing.T) {
	out, err := Build(Linux, params)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out.Body)
	if !strings.HasPrefix(s, "#!/bin/sh") || !strings.Contains(s, `FRP_VERSION="0.72.0"`) {
		t.Fatalf("脚本头部不符:\n%s", s[:200])
	}
	// 配置原样写入 quoted heredoc，不会被 shell 展开
	if !strings.Contains(s, string(bytes.TrimRight(params.Config, "\n"))) || !strings.Contains(s, "<<'FRPC_TOML_") {
		t.Fatal("配置未以 quoted heredoc 写入")
	}
	// 语法检查（系统有 sh 时）
	if sh, err := exec.LookPath("sh"); err == nil {
		p := filepath.Join(t.TempDir(), "i.sh")
		os.WriteFile(p, out.Body, 0o600)
		if b, err := exec.Command(sh, "-n", p).CombinedOutput(); err != nil {
			t.Fatalf("sh -n 失败: %v %s", err, b)
		}
	}
	// 从脚本中提取 heredoc，确认与原配置逐字节一致
	start := strings.Index(s, "<<'") + 3
	eof := s[start : start+strings.Index(s[start:], "'")]
	body := s[strings.Index(s, eof+"'\n")+len(eof)+2:]
	body = body[:strings.Index(body, "\n"+eof+"\n")]
	if body+"\n" != string(params.Config) {
		t.Fatalf("heredoc 内容与配置不一致:\n%q", body)
	}
}

func TestWindowsZip(t *testing.T) {
	out, err := Build(Windows, params)
	if err != nil {
		t.Fatal(err)
	}
	if out.Filename != "frpc-mom.zip" || out.ContentType != "application/zip" {
		t.Fatalf("输出不符: %+v", out.Filename)
	}
	zr, err := zip.NewReader(bytes.NewReader(out.Body), int64(len(out.Body)))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		var b bytes.Buffer
		b.ReadFrom(rc)
		rc.Close()
		got[f.Name] = b.String()
	}
	for _, n := range []string{"install.bat", "install.ps1", "frpc.toml", "README.txt"} {
		if _, ok := got["frpc-mom/"+n]; !ok {
			t.Fatalf("缺少 %s", n)
		}
	}
	if got["frpc-mom/frpc.toml"] != string(params.Config) {
		t.Fatal("frpc.toml 应与配置一致")
	}
	ps1 := got["frpc-mom/install.ps1"]
	if !strings.HasPrefix(ps1, "\xef\xbb\xbf") || !strings.Contains(ps1, "\r\n") || !strings.Contains(ps1, "$Version = '0.72.0'") {
		t.Fatal("install.ps1 应带 BOM、CRLF 并写入版本")
	}
	if strings.Contains(got["frpc-mom/install.bat"], "\n") && !strings.Contains(got["frpc-mom/install.bat"], "\r\n") {
		t.Fatal("install.bat 应为 CRLF")
	}
}

func TestDockerAndInvalid(t *testing.T) {
	out, err := Build(Docker, params)
	if err != nil || string(out.Body) != string(params.Config) || out.Filename != "" {
		t.Fatalf("docker 应直接返回配置: %v", err)
	}
	if _, err := Build("plan9", params); err == nil {
		t.Fatal("未知平台应报错")
	}
	if !ValidPlatform("darwin") || ValidPlatform("x") || IsScript(Windows) || !IsScript(Docker) {
		t.Fatal("平台判断错误")
	}
}
