// Package frpsapi 访问 frps Dashboard API（只监听回环，Basic Auth）。
// 字段对照 frp v0.72.0 server/http/model/types.go。
package frpsapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"frp-auth/internal/config"
)

// TestedVersions 是集成测试验证过的 frps 版本；不在列表中时只告警，不阻止运行。
var TestedVersions = []string{"0.72.0", "0.72.1"}

// IsTested 判断版本是否在已测试列表中（忽略前缀 v）。
func IsTested(v string) bool {
	v = strings.TrimPrefix(v, "v")
	for _, t := range TestedVersions {
		if t == v {
			return true
		}
	}
	return false
}

type Client struct {
	cfg  config.DashboardConfig
	http *http.Client
}

func New(cfg config.DashboardConfig) *Client {
	return &Client{cfg: cfg, http: &http.Client{Timeout: 3 * time.Second}}
}

// ServerInfo 对应 /api/serverinfo 的常用字段。
type ServerInfo struct {
	Version          string           `json:"version"`
	BindPort         int              `json:"bindPort"`
	VhostHTTPPort    int              `json:"vhostHTTPPort"`
	SubdomainHost    string           `json:"subdomainHost"`
	HeartBeatTimeout int64            `json:"heartbeatTimeout"`
	AllowPortsStr    string           `json:"allowPortsStr"`
	TLSForce         bool             `json:"tlsForce"`
	TotalTrafficIn   int64            `json:"totalTrafficIn"`
	TotalTrafficOut  int64            `json:"totalTrafficOut"`
	CurConns         int64            `json:"curConns"`
	ClientCounts     int64            `json:"clientCounts"`
	ProxyTypeCounts  map[string]int64 `json:"proxyTypeCount"`
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimSuffix(c.cfg.URL, "/")+path, nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.cfg.User, c.cfg.Password)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("无法连接 frps Dashboard: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return fmt.Errorf("frps Dashboard 认证失败，请检查 frps.dashboard 的用户名和密码")
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("frps Dashboard 返回 HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) ServerInfo(ctx context.Context) (*ServerInfo, error) {
	var info ServerInfo
	if err := c.get(ctx, "/api/serverinfo", &info); err != nil {
		return nil, err
	}
	return &info, nil
}

// ProxyTypes 是 Dashboard 按类型分别列出的全部代理类型。
var ProxyTypes = []string{"tcp", "udp", "http", "https", "tcpmux", "stcp", "sudp", "xtcp"}

// ProxyStats 对应 /api/proxy/{type} 列表中的一项（v0.72.0 model.ProxyStatsInfo）。
type ProxyStats struct {
	Name            string `json:"name"`
	Type            string `json:"-"`
	User            string `json:"user"`
	TodayTrafficIn  int64  `json:"todayTrafficIn"`
	TodayTrafficOut int64  `json:"todayTrafficOut"`
	CurConns        int64  `json:"curConns"`
	Status          string `json:"status"`
	Conf            struct {
		RemotePort int `json:"remotePort"`
	} `json:"conf"`
}

// Proxies 读取全部类型的代理（含 frps 内存中仍保留统计的离线代理）。任一类型失败即返回错误，
// 避免用不完整的结果去校准在线状态。
func (c *Client) Proxies(ctx context.Context) ([]ProxyStats, error) {
	var all []ProxyStats
	for _, t := range ProxyTypes {
		var resp struct {
			Proxies []ProxyStats `json:"proxies"`
		}
		if err := c.get(ctx, "/api/proxy/"+t, &resp); err != nil {
			return nil, fmt.Errorf("读取 %s 代理列表失败: %w", t, err)
		}
		for _, p := range resp.Proxies {
			p.Type = t
			all = append(all, p)
		}
	}
	return all, nil
}
