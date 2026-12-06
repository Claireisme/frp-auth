// Package model 定义数据表对应的结构体。
package model

import "time"

const (
	StatusActive   = "active"
	StatusDisabled = "disabled"

	DomainSubdomain = "subdomain"
	DomainCustom    = "custom"
)

// DefaultAllowedTypes 是新用户默认可用的代理类型（xtcp、https 默认不开放，见 SPEC 1.1.1）。
var DefaultAllowedTypes = []string{"tcp", "udp", "http"}

// DefaultTypes 是新用户默认可用的代理类型；服务器不提供 http 代理（IP 模式）时去掉 http。
func DefaultTypes(httpProxies bool) []string {
	if httpProxies {
		return DefaultAllowedTypes
	}
	return []string{"tcp", "udp"}
}

// AllProxyTypes 是 frp v0.72.0 支持的全部代理类型。
var AllProxyTypes = []string{"tcp", "udp", "http", "https", "tcpmux", "stcp", "sudp", "xtcp"}

type Admin struct {
	ID                 int64
	Username           string
	PasswordHash       string
	MustChangePassword bool
	PwdVersion         int64
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

type User struct {
	ID                  int64
	Username            string
	DisplayName         string
	TokenEnc            []byte
	TokenHash           string
	Status              string
	ExpireAt            *time.Time
	PortMin             int
	PortMax             int
	MaxProxies          int
	AllowedTypes        []string
	BandwidthLimit      string
	MonthlyQuotaBytes   int64
	AllowedVisitorCIDRs []string
	Note                string
	LastLoginAt         *time.Time
	LastLoginIP         string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

type Domain struct {
	ID     int64
	UserID int64
	Kind   string
	Value  string
}

type Proxy struct {
	ID            int64
	UserID        int64
	Name          string
	Type          string
	RemotePort    int
	Subdomain     string
	CustomDomains string
	Online        bool
	LastStartAt   *time.Time
	LastCloseAt   *time.Time
}

type AuditLog struct {
	ID     int64
	Time   time.Time
	Actor  string
	UserID *int64
	Action string
	Detail string // JSON
	IP     string
}
