// Package config 读取 frp-auth.toml，并支持用环境变量 FRP_AUTH_<大写路径> 覆盖。
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"frp-auth/internal/tlspin"
)

type Config struct {
	Timezone string         `toml:"timezone"`
	Server   ServerConfig   `toml:"server"`
	Database DatabaseConfig `toml:"database"`
	Security SecurityConfig `toml:"security"`
	Frps     FrpsConfig     `toml:"frps"`
	Stats    StatsConfig    `toml:"stats"`
	Cache    CacheConfig    `toml:"cache"`
	Install  InstallConfig  `toml:"install"`

	// 以下为解析后的派生值
	Location     *time.Location `toml:"-"`
	SecretKey    []byte         `toml:"-"`
	AllowPortMin int            `toml:"-"`
	AllowPortMax int            `toml:"-"`
	// IP 模式：管理面板自签证书的指纹（install.pin_cert 非空时），写进家人端安装命令用于校验服务器
	Pins *tlspin.Pins `toml:"-"`
}

type ServerConfig struct {
	PluginListen string `toml:"plugin_listen"`
	AdminListen  string `toml:"admin_listen"`
}

type DatabaseConfig struct {
	Path      string `toml:"path"`
	BackupDir string `toml:"backup_dir"`
}

type SecurityConfig struct {
	SecretKey string `toml:"secret_key"`
}

type FrpsConfig struct {
	PublicAddr       string `toml:"public_addr"`
	BindPort         int    `toml:"bind_port"`
	GlobalToken      string `toml:"global_token"`
	SubdomainHost    string `toml:"subdomain_host"`
	AllowPorts       string `toml:"allow_ports"`
	DefaultPortBlock int    `toml:"default_port_block"`
	TLS              bool   `toml:"tls"`
	// 是否提供 http / https 代理（需要域名）。IP 模式没有域名，设为 false：只允许 tcp / udp 等端口类代理
	HTTPProxies bool            `toml:"http_proxies"`
	Dashboard   DashboardConfig `toml:"dashboard"`
}

type DashboardConfig struct {
	URL      string `toml:"url"`
	User     string `toml:"user"`
	Password string `toml:"password"`
}

type StatsConfig struct {
	PollInterval string `toml:"poll_interval"`
}

// InstallConfig 是家人端一键安装用到的 frpc 下载设置（M3）。这些值会写进安装脚本，启动时严格校验。
type InstallConfig struct {
	FrpcVersion  string `toml:"frpc_version"`  // 安装的 frpc 版本，如 0.72.0
	DownloadBase string `toml:"download_base"` // frp 发布包下载地址前缀，国内可换成镜像
	DockerImage  string `toml:"docker_image"`  // NAS 用的 frpc 镜像（不含标签）
	// 管理面板自签证书（PEM）的路径，IP 模式使用。设置后家人端安装命令会固定该证书的公钥
	PinCert string `toml:"pin_cert"`
}

type CacheConfig struct {
	RefreshInterval string `toml:"refresh_interval"`
}

// Default 返回带默认值的配置。
func Default() *Config {
	return &Config{
		Timezone: "Asia/Shanghai",
		Server:   ServerConfig{PluginListen: "127.0.0.1:7200", AdminListen: "127.0.0.1:7300"},
		Database: DatabaseConfig{Path: "./data/frp-auth.db", BackupDir: "./data/backup"},
		Frps: FrpsConfig{
			BindPort: 7000, AllowPorts: "10000-19999", DefaultPortBlock: 100, TLS: true, HTTPProxies: true,
			Dashboard: DashboardConfig{URL: "http://127.0.0.1:7500", User: "admin"},
		},
		Stats: StatsConfig{PollInterval: "60s"},
		Cache: CacheConfig{RefreshInterval: "10s"},
		Install: InstallConfig{
			FrpcVersion:  "0.72.0",
			DownloadBase: "https://github.com/fatedier/frp/releases/download",
			DockerImage:  "fatedier/frpc",
		},
	}
}

// Load 读取配置文件（path 为空时只用默认值 + 环境变量），应用环境变量覆盖并校验。
func Load(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		if _, err := toml.DecodeFile(path, cfg); err != nil {
			return nil, fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
		}
	}
	if err := applyEnv(reflect.ValueOf(cfg).Elem(), "FRP_AUTH", os.LookupEnv); err != nil {
		return nil, err
	}
	if err := cfg.finish(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// applyEnv 按 toml 标签递归查找 FRP_AUTH_<SECTION>_<KEY> 环境变量并覆盖。
func applyEnv(v reflect.Value, prefix string, lookup func(string) (string, bool)) error {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		tag := f.Tag.Get("toml")
		if tag == "" || tag == "-" {
			continue
		}
		name := prefix + "_" + strings.ToUpper(tag)
		fv := v.Field(i)
		if fv.Kind() == reflect.Struct {
			if err := applyEnv(fv, name, lookup); err != nil {
				return err
			}
			continue
		}
		val, ok := lookup(name)
		if !ok {
			continue
		}
		switch fv.Kind() {
		case reflect.String:
			fv.SetString(val)
		case reflect.Int:
			n, err := strconv.Atoi(val)
			if err != nil {
				return fmt.Errorf("环境变量 %s 不是整数", name)
			}
			fv.SetInt(int64(n))
		case reflect.Bool:
			b, err := strconv.ParseBool(val)
			if err != nil {
				return fmt.Errorf("环境变量 %s 不是布尔值", name)
			}
			fv.SetBool(b)
		}
	}
	return nil
}

func (c *Config) finish() error {
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return fmt.Errorf("timezone 无效: %w", err)
	}
	c.Location = loc

	if err := RequireLoopback(c.Server.PluginListen); err != nil {
		return fmt.Errorf("server.plugin_listen: %w", err)
	}

	if c.Security.SecretKey == "" {
		return errors.New("security.secret_key 为空：请用 `openssl rand -base64 32` 生成并填写")
	}
	key, err := base64.StdEncoding.DecodeString(c.Security.SecretKey)
	if err != nil {
		return errors.New("security.secret_key 不是合法的 base64")
	}
	if len(key) < 32 {
		return errors.New("security.secret_key 解码后至少需要 32 字节")
	}
	c.SecretKey = key

	min, max, err := ParsePortRange(c.Frps.AllowPorts)
	if err != nil {
		return fmt.Errorf("frps.allow_ports: %w", err)
	}
	c.AllowPortMin, c.AllowPortMax = min, max
	if c.Frps.DefaultPortBlock <= 0 {
		return errors.New("frps.default_port_block 必须大于 0")
	}
	c.Frps.SubdomainHost = strings.TrimSuffix(strings.ToLower(c.Frps.SubdomainHost), ".")

	for name, s := range map[string]string{"stats.poll_interval": c.Stats.PollInterval, "cache.refresh_interval": c.Cache.RefreshInterval} {
		if d, err := time.ParseDuration(s); err != nil || d <= 0 {
			return fmt.Errorf("%s 无效: %q", name, s)
		}
	}
	c.Install.FrpcVersion = strings.TrimPrefix(c.Install.FrpcVersion, "v")
	if !versionRe.MatchString(c.Install.FrpcVersion) {
		return fmt.Errorf("install.frpc_version 无效: %q", c.Install.FrpcVersion)
	}
	c.Install.DownloadBase = strings.TrimSuffix(c.Install.DownloadBase, "/")
	if !urlRe.MatchString(c.Install.DownloadBase) {
		return fmt.Errorf("install.download_base 必须是 http(s) 地址且不含空格、引号等字符: %q", c.Install.DownloadBase)
	}
	if !imageRe.MatchString(c.Install.DockerImage) {
		return fmt.Errorf("install.docker_image 无效: %q", c.Install.DockerImage)
	}
	c.Pins = nil
	if c.Install.PinCert != "" {
		b, err := os.ReadFile(c.Install.PinCert)
		if err != nil {
			return fmt.Errorf("install.pin_cert: %w", err)
		}
		p, err := tlspin.Compute(b)
		if err != nil {
			return fmt.Errorf("install.pin_cert: %w", err)
		}
		c.Pins = &p
	}
	return nil
}

var (
	versionRe = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	urlRe     = regexp.MustCompile(`^https?://[A-Za-z0-9._~:/%-]+$`)
	imageRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._/:-]*$`)
)

// StatsPoll 返回流量采集间隔。
func (c *Config) StatsPoll() time.Duration {
	d, _ := time.ParseDuration(c.Stats.PollInterval)
	return d
}

// CacheRefresh 返回缓存刷新间隔。
func (c *Config) CacheRefresh() time.Duration {
	d, _ := time.ParseDuration(c.Cache.RefreshInterval)
	return d
}

// RequireLoopback 要求监听地址的主机部分是回环 IP。
func RequireLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("地址格式错误 %q", addr)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.IsLoopback() {
		return fmt.Errorf("必须监听回环地址（如 127.0.0.1），当前为 %q", addr)
	}
	return nil
}

// ParsePortRange 解析 "10000-19999" 形式的端口段。
func ParsePortRange(s string) (int, int, error) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), "-")
	if !ok {
		return 0, 0, fmt.Errorf("端口段格式应为 起-止，当前为 %q", s)
	}
	min, err1 := strconv.Atoi(strings.TrimSpace(a))
	max, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || min < 1 || max > 65535 || min > max {
		return 0, 0, fmt.Errorf("端口段无效 %q", s)
	}
	return min, max, nil
}
