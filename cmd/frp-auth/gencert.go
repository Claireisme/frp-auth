package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"time"

	"frp-auth/internal/tlspin"
)

// cmdGencert：为 IP 模式生成管理面板自签证书（DECISIONS 第 59 条）。
// 证书已存在时不覆盖（指纹已写进发出去的安装命令），只显示它的指纹；--force 才重新生成。
//
//	frp-auth gencert --ip 203.0.113.7 --dir /certs
func cmdGencert(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("gencert", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	ip := fs.String("ip", "", "服务器公网 IP（写入证书）")
	host := fs.String("host", "", "可选：同时写入的域名")
	dir := fs.String("dir", ".", "输出目录（panel.crt / panel.key）")
	force := fs.Bool("force", false, "已有证书时也重新生成（家人端安装命令须重新生成）")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("用法：frp-auth gencert --ip <IP> [--host 域名] [--dir 目录] [--force]: %w", err)
	}
	crt, key := filepath.Join(*dir, "panel.crt"), filepath.Join(*dir, "panel.key")
	if _, err := os.Stat(crt); err == nil && !*force {
		return printPins(crt, "已有证书，沿用", out)
	}
	var ips []net.IP
	if *ip != "" {
		p := net.ParseIP(*ip)
		if p == nil {
			return fmt.Errorf("IP 格式不对: %q", *ip)
		}
		ips = append(ips, p)
	}
	var hosts []string
	if *host != "" {
		hosts = append(hosts, *host)
	}
	if len(ips) == 0 && len(hosts) == 0 {
		return errors.New("请用 --ip 指定服务器公网 IP")
	}
	certPEM, keyPEM, err := tlspin.Generate(ips, hosts, time.Now())
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(key, keyPEM, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(crt, certPEM, 0o644); err != nil {
		return err
	}
	return printPins(crt, "已生成自签证书", out)
}

func printPins(crt, title string, out io.Writer) error {
	b, err := os.ReadFile(crt)
	if err != nil {
		return err
	}
	p, err := tlspin.Compute(b)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s：%s\nsha256=%s\npubkey=%s\n", title, crt, p.Fingerprint(), p.PubKey)
	return nil
}
