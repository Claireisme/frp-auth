package tlspin

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"net"
	"regexp"
	"testing"
	"time"
)

func TestGenerateAndPins(t *testing.T) {
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	certPEM, keyPEM, err := Generate([]net.IP{net.ParseIP("203.0.113.7")}, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("证书与私钥不匹配: %v", err)
	}
	cert, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(cert.IPAddresses) != 1 || !cert.IPAddresses[0].Equal(net.ParseIP("203.0.113.7")) {
		t.Fatalf("SAN 中没有 IP: %v", cert.IPAddresses)
	}
	if cert.NotAfter.Sub(now) < 9*365*24*time.Hour {
		t.Fatalf("有效期太短: %v", cert.NotAfter)
	}
	// 自签证书用它自己做根时，应能通过对该 IP 的校验
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	if _, err := cert.Verify(x509.VerifyOptions{Roots: pool, DNSName: "203.0.113.7", CurrentTime: now.Add(24 * time.Hour)}); err != nil {
		t.Fatalf("证书校验失败: %v", err)
	}

	p, err := Compute(certPEM)
	if err != nil {
		t.Fatal(err)
	}
	spki := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	if p.PubKey != "sha256//"+base64.StdEncoding.EncodeToString(spki[:]) {
		t.Fatalf("公钥固定值不符: %s", p.PubKey)
	}
	if !regexp.MustCompile(`^[0-9A-F]{64}$`).MatchString(p.CertSHA256) {
		t.Fatalf("证书指纹格式不对: %s", p.CertSHA256)
	}
	if !regexp.MustCompile(`^([0-9A-F]{2}:){31}[0-9A-F]{2}$`).MatchString(p.Fingerprint()) {
		t.Fatalf("显示用指纹格式不对: %s", p.Fingerprint())
	}

	// 每次生成的密钥不同
	c2, _, _ := Generate([]net.IP{net.ParseIP("203.0.113.7")}, nil, now)
	p2, _ := Compute(c2)
	if p2.PubKey == p.PubKey {
		t.Fatal("两次生成的公钥相同")
	}
}

func TestComputeRejectsGarbage(t *testing.T) {
	if _, err := Compute([]byte("not a cert")); err == nil {
		t.Fatal("应拒绝非证书内容")
	}
	if _, _, err := Generate(nil, nil, time.Now()); err == nil {
		t.Fatal("没有 IP 和域名时应报错")
	}
}
