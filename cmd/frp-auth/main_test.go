package main

import (
	"bytes"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"
)

func setEnv(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("FRP_AUTH_SECURITY_SECRET_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("FRP_AUTH_DATABASE_PATH", filepath.Join(dir, "t.db"))
	t.Setenv("FRP_AUTH_FRPS_SUBDOMAIN_HOST", "home.example.com")
	t.Setenv("FRP_AUTH_FRPS_PUBLIC_ADDR", "frp.example.com")
	t.Setenv("FRP_AUTH_CONFIG", "")
	return dir
}

func runCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	err := run(args, &buf)
	return buf.String(), err
}

func TestCLIFlow(t *testing.T) {
	setEnv(t)
	out, err := runCLI(t, "user", "add", "mom", "--display", "妈妈", "--subdomain", "mom-nas", "--types", "tcp,http", "--expire", "2099-01-01", "--quota-gb", "1.5")
	if err != nil {
		t.Fatal(err, out)
	}
	if !strings.Contains(out, "端口段 10000-10099") {
		t.Fatalf("输出不符: %s", out)
	}
	if _, err := runCLI(t, "user", "add", "dad", "--ports", "10100-10199", "--cidrs", "10.0.0.0/8"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "user", "add", "x", "--ports", "abc"); err == nil {
		t.Fatal("非法端口段应报错")
	}
	if _, err := runCLI(t, "user", "add", "xx", "--expire", "tomorrow"); err == nil {
		t.Fatal("非法日期应报错")
	}
	out, _ = runCLI(t, "user", "list")
	if !strings.Contains(out, "mom") || !strings.Contains(out, "2099-01-01") || !strings.Contains(out, "mom-nas") {
		t.Fatalf("list 输出不符: %s", out)
	}
	for _, args := range [][]string{
		{"user", "disable", "mom"}, {"user", "enable", "mom"},
		{"user", "expire", "mom", "never"}, {"user", "expire", "mom", "2026-01-01T00:00:00Z"},
		{"user", "domain", "add", "mom", "custom", "photos.example.com"},
		{"user", "domain", "rm", "mom", "photos.example.com"},
	} {
		if out, err := runCLI(t, args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
	out, err = runCLI(t, "user", "reset-token", "mom")
	if err != nil || !strings.Contains(out, "新 token") {
		t.Fatalf("reset-token: %v %s", err, out)
	}
	out, err = runCLI(t, "user", "config", "mom", "--example", "ssh,web")
	if err != nil || !strings.Contains(out, `subdomain = "mom-nas"`) || !strings.Contains(out, "remotePort = 10000") {
		t.Fatalf("config: %v %s", err, out)
	}
	if out, err = runCLI(t, "proxy", "list"); err != nil || !strings.Contains(out, "名称") {
		t.Fatalf("proxy list: %v %s", err, out)
	}
	if _, err = runCLI(t, "proxy", "list", "mom"); err != nil {
		t.Fatal(err)
	}

	// 错误用法
	bad := [][]string{
		{}, {"nope"}, {"user"}, {"user", "nope"}, {"user", "disable"}, {"user", "reset-token"},
		{"user", "expire", "mom"}, {"user", "domain", "x"}, {"user", "config"}, {"user", "add"},
		{"proxy"}, {"proxy", "list", "ghost"}, {"user", "disable", "ghost"}, {"-z"},
	}
	for _, args := range bad {
		if _, err := runCLI(t, args...); err == nil {
			t.Errorf("%v 应报错", args)
		}
	}
	for _, args := range [][]string{{"version"}, {"help"}} {
		if _, err := runCLI(t, args...); err != nil {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestResolveConfigPath(t *testing.T) {
	t.Setenv("FRP_AUTH_CONFIG", "/x.toml")
	if resolveConfigPath("a.toml") != "a.toml" || resolveConfigPath("") != "/x.toml" {
		t.Fatal("优先级不符")
	}
	t.Setenv("FRP_AUTH_CONFIG", "")
	wd, _ := os.Getwd()
	dir := t.TempDir()
	os.Chdir(dir)
	defer os.Chdir(wd)
	if resolveConfigPath("") != "" {
		t.Fatal("没有配置文件时应返回空")
	}
	os.WriteFile("frp-auth.toml", []byte(""), 0o600)
	if resolveConfigPath("") != "frp-auth.toml" {
		t.Fatal("应使用当前目录的 frp-auth.toml")
	}
}

func TestServe(t *testing.T) {
	setEnv(t)
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	addr := l.Addr().String()
	l.Close()
	t.Setenv("FRP_AUTH_SERVER_PLUGIN_LISTEN", addr)
	l2, _ := net.Listen("tcp", "127.0.0.1:0")
	adminAddr := l2.Addr().String()
	l2.Close()
	t.Setenv("FRP_AUTH_SERVER_ADMIN_LISTEN", adminAddr)
	t.Setenv("FRP_AUTH_FRPS_DASHBOARD_URL", "http://127.0.0.1:1")
	t.Setenv("FRP_AUTH_CACHE_REFRESH_INTERVAL", "50ms")
	addOut, err := runCLI(t, "user", "add", "mom")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`token（只显示这一次）：\s*\n(\S+)`).FindStringSubmatch(addOut)
	if m == nil {
		t.Fatalf("未解析到 token: %s", addOut)
	}
	momToken := m[1]
	done := make(chan error, 1)
	go func() { done <- run([]string{"serve"}, &bytes.Buffer{}) }()

	var resp *http.Response
	for i := 0; i < 50; i++ {
		resp, err = http.Get("http://" + addr + "/healthz")
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	ping := func(user string) string {
		r, err := http.Post("http://"+addr+"/handler", "application/json",
			strings.NewReader(`{"op":"Ping","content":{"user":{"user":"`+user+`","metas":{"token":"`+momToken+`"}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		var b bytes.Buffer
		b.ReadFrom(r.Body)
		return b.String()
	}
	if strings.Contains(ping("mom"), `"reject":true`) {
		t.Fatal("mom 应放行")
	}
	// 管理面板同时启动，且尚未设置管理员
	ar, err := http.Get("http://" + adminAddr + "/api/setup/status")
	if err != nil {
		t.Fatal(err)
	}
	var ab bytes.Buffer
	ab.ReadFrom(ar.Body)
	ar.Body.Close()
	if !strings.Contains(ab.String(), `"needs_setup":true`) {
		t.Fatalf("管理面板应可访问且需要设置: %s", ab.String())
	}
	// 健康检查：插件接口正常即通过；带 --frps 时 frps 不可达应失败
	if out, err := runCLI(t, "healthcheck"); err != nil || !strings.Contains(out, "ok") {
		t.Fatalf("healthcheck 应通过: %v %s", err, out)
	}
	if _, err := runCLI(t, "healthcheck", "--frps"); err == nil {
		t.Fatal("frps 不可达时 healthcheck --frps 应失败")
	}
	// 运行中备份
	bk := filepath.Join(t.TempDir(), "b.db")
	if out, err := runCLI(t, "backup", "-o", bk); err != nil || !strings.Contains(out, bk) {
		t.Fatalf("运行中备份失败: %v %s", err, out)
	}
	// 命令行禁用后，缓存刷新周期内生效
	if _, err := runCLI(t, "user", "disable", "mom"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if !strings.Contains(ping("mom"), "account disabled") {
		t.Fatal("禁用后应在缓存刷新后被拒绝")
	}

	syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serve 未退出")
	}
}

func TestBackupRestoreCLI(t *testing.T) {
	dir := setEnv(t)
	t.Setenv("FRP_AUTH_DATABASE_BACKUP_DIR", filepath.Join(dir, "backup"))
	if _, err := runCLI(t, "user", "add", "mom"); err != nil {
		t.Fatal(err)
	}
	out, err := runCLI(t, "backup")
	if err != nil || !strings.Contains(out, filepath.Join(dir, "backup", "frp-auth-")) {
		t.Fatalf("默认备份到 backup_dir: %v %s", err, out)
	}
	bk := strings.TrimSpace(out)
	if _, err := runCLI(t, "user", "add", "dad", "--ports", "10100-10199"); err != nil {
		t.Fatal(err)
	}
	if out, err := runCLI(t, "restore", bk); err != nil || !strings.Contains(out, "已恢复") {
		t.Fatalf("恢复失败: %v %s", err, out)
	}
	out, _ = runCLI(t, "user", "list")
	if !strings.Contains(out, "mom") || strings.Contains(out, "dad") {
		t.Fatalf("恢复后应只有 mom: %s", out)
	}
	junk := filepath.Join(dir, "junk")
	os.WriteFile(junk, []byte("x"), 0o600)
	if _, err := runCLI(t, "restore", junk); err == nil {
		t.Fatal("无效备份应报错")
	}
	if _, err := runCLI(t, "restore"); err == nil {
		t.Fatal("缺少参数应报错")
	}
}

func TestAdminResetPassword(t *testing.T) {
	setEnv(t)
	if _, err := runCLI(t, "admin", "reset-password"); err == nil || !strings.Contains(err.Error(), "设置码") {
		t.Fatalf("无管理员时应提示用设置码: %v", err)
	}
	e, err := openEnv("")
	if err != nil {
		t.Fatal(err)
	}
	e.store.CreateFirstAdmin("root", "x")
	e.store.Close()
	out, err := runCLI(t, "admin", "reset-password")
	if err != nil || !strings.Contains(out, "新密码") {
		t.Fatalf("重置失败: %v %s", err, out)
	}
	if _, err := runCLI(t, "admin", "reset-password", "root"); err != nil {
		t.Fatal(err)
	}
	if _, err := runCLI(t, "admin", "reset-password", "ghost"); err == nil {
		t.Fatal("不存在的管理员应报错")
	}
	if _, err := runCLI(t, "admin"); err == nil {
		t.Fatal("缺少子命令应报错")
	}
}

func TestServeBadConfig(t *testing.T) {
	setEnv(t)
	t.Setenv("FRP_AUTH_SERVER_PLUGIN_LISTEN", "0.0.0.0:7200")
	if err := run([]string{"serve"}, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "回环") {
		t.Fatalf("非回环监听应启动失败: %v", err)
	}
}

func TestGencert(t *testing.T) {
	dir := t.TempDir()
	out, err := runCLI(t, "gencert", "--ip", "203.0.113.7", "--dir", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "已生成自签证书") || !strings.Contains(out, "pubkey=sha256//") {
		t.Fatalf("输出不符: %s", out)
	}
	if fi, err := os.Stat(filepath.Join(dir, "panel.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("私钥权限应为 600: %v %v", fi, err)
	}
	// 再次运行不覆盖，指纹不变
	out2, err := runCLI(t, "gencert", "--ip", "203.0.113.7", "--dir", dir)
	if err != nil {
		t.Fatal(err)
	}
	pin := func(s string) string { return s[strings.Index(s, "pubkey="):] }
	if !strings.Contains(out2, "沿用") || pin(out2) != pin(out) {
		t.Fatalf("已有证书时应沿用: %s", out2)
	}
	if _, err := runCLI(t, "gencert", "--ip", "not-an-ip", "--dir", t.TempDir()); err == nil {
		t.Fatal("无效 IP 应报错")
	}
}
