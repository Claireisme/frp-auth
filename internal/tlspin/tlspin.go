// Package tlspin 为 IP 模式（没有域名、无法申请公网证书）生成管理面板用的自签证书，
// 并计算两种“指纹”供家人端安装时校验服务器身份（DECISIONS 第 59 条）：
//   - 公钥固定值 sha256//<base64>：curl --pinnedpubkey 使用（Linux / macOS / NAS）
//   - 证书 SHA-256：PowerShell 校验证书使用（Windows），也是浏览器证书详情里显示的“SHA-256 指纹”
package tlspin

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strings"
	"time"
)

// Validity 是自签证书的有效期。证书指纹写进了家人端的安装命令，所以用长有效期，避免到期后全部重发。
const Validity = 10 * 365 * 24 * time.Hour

// Generate 生成一张 ECDSA P-256 自签证书，SAN 包含给定的 IP 与域名。返回 PEM 格式的证书与私钥。
func Generate(ips []net.IP, hosts []string, now time.Time) (certPEM, keyPEM []byte, err error) {
	if len(ips) == 0 && len(hosts) == 0 {
		return nil, nil, errors.New("至少需要一个 IP 或域名")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, nil, err
	}
	cn := "frp-auth"
	if len(ips) > 0 {
		cn = ips[0].String()
	} else {
		cn = hosts[0]
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn, Organization: []string{"frp-auth self-signed"}},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(Validity),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           ips,
		DNSNames:              hosts,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), nil
}

// Pins 是一张证书的两种指纹。
type Pins struct {
	PubKey     string // sha256//<base64(SHA-256(SubjectPublicKeyInfo))>，curl --pinnedpubkey 的格式
	CertSHA256 string // 证书 DER 的 SHA-256，64 位大写十六进制
}

// Fingerprint 返回 AB:CD:... 形式的证书 SHA-256，与浏览器证书详情中的显示一致。
func (p Pins) Fingerprint() string {
	var b strings.Builder
	for i := 0; i < len(p.CertSHA256); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(p.CertSHA256[i : i+2])
	}
	return b.String()
}

// Compute 从 PEM 证书计算指纹（取第一张证书）。
func Compute(certPEM []byte) (Pins, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return Pins{}, errors.New("不是 PEM 格式的证书")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return Pins{}, fmt.Errorf("解析证书失败: %w", err)
	}
	spki := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	sum := sha256.Sum256(cert.Raw)
	return Pins{
		PubKey:     "sha256//" + base64.StdEncoding.EncodeToString(spki[:]),
		CertSHA256: strings.ToUpper(hex.EncodeToString(sum[:])),
	}, nil
}
