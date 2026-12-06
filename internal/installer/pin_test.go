package installer

import (
	"archive/zip"
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"frp-auth/internal/tlspin"
)

// IP 模式：脚本与 Windows 安装包都带上证书指纹
func TestPinnedInstallers(t *testing.T) {
	p := params
	p.DownloadBase = "https://203.0.113.7:8443/dl/frpc"
	p.PinPubKey = "sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
	p.PinCertSHA256 = strings.Repeat("AB", 32)

	out, err := Build(Linux, p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out.Body)
	if !strings.Contains(s, `PIN="`+p.PinPubKey+`"`) || !strings.Contains(s, `--pinnedpubkey "$PIN"`) {
		t.Fatal("脚本没有按公钥指纹下载")
	}

	out, err = Build(Windows, p)
	if err != nil {
		t.Fatal(err)
	}
	zr, _ := zip.NewReader(bytes.NewReader(out.Body), int64(len(out.Body)))
	for _, f := range zr.File {
		if strings.HasSuffix(f.Name, "install.ps1") {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			if !strings.Contains(string(b), "$Pin = '"+p.PinCertSHA256+"'") || !strings.Contains(string(b), "[FrpAuthPin]::Enable($Pin)") {
				t.Fatal("install.ps1 没有校验证书指纹")
			}
		}
	}

	// 域名模式：指纹为空，脚本走普通下载
	out, _ = Build(Linux, params)
	if !strings.Contains(string(out.Body), `PIN=""`) {
		t.Fatal("域名模式不应带指纹")
	}
}

// 用真实的 curl 验证指纹格式：对的指纹能下载，错的指纹被拒绝
func TestCurlPinnedPubKey(t *testing.T) {
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("没有 curl")
	}
	certPEM, keyPEM, err := tlspin.Generate([]net.IP{net.ParseIP("127.0.0.1")}, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pair, _ := tls.X509KeyPair(certPEM, keyPEM)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "frpc") }))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{pair}}
	srv.StartTLS()
	defer srv.Close()
	pins, _ := tlspin.Compute(certPEM)

	b, err := exec.Command(curl, "-fsS", "-k", "--pinnedpubkey", pins.PubKey, srv.URL).CombinedOutput()
	if err != nil || string(b) != "frpc" {
		t.Fatalf("正确的指纹应能下载: %v %s", err, b)
	}
	other, _, _ := tlspin.Generate([]net.IP{net.ParseIP("127.0.0.1")}, nil, time.Now())
	wrong, _ := tlspin.Compute(other)
	if b, err := exec.Command(curl, "-fsS", "-k", "--pinnedpubkey", wrong.PubKey, srv.URL).CombinedOutput(); err == nil {
		t.Fatalf("错误的指纹应被拒绝: %s", b)
	}
}
