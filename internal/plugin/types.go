// Package plugin 实现 frps HTTP 插件接口 /handler。
// 字段名对照 frp v0.72.0 的 pkg/plugin/server/types.go 与 pkg/msg/msg.go。
package plugin

import "encoding/json"

// 插件操作名
const (
	OpLogin       = "Login"
	OpNewProxy    = "NewProxy"
	OpCloseProxy  = "CloseProxy"
	OpPing        = "Ping"
	OpNewWorkConn = "NewWorkConn"
	OpNewUserConn = "NewUserConn"
)

// Request 是 frps 发来的请求体。content 保留原始 JSON，改写时在其上打补丁。
type Request struct {
	Version string          `json:"version"`
	Op      string          `json:"op"`
	Content json.RawMessage `json:"content"`
}

// Response 是返回给 frps 的响应体。
type Response struct {
	Reject       bool            `json:"reject"`
	RejectReason string          `json:"reject_reason,omitempty"`
	Unchange     bool            `json:"unchange"`
	Content      json.RawMessage `json:"content,omitempty"`
}

// 以下结构体只用于读取需要的字段，绝不用于序列化回 frps。

// UserInfo 对应 frp 的 plugin.UserInfo。
type UserInfo struct {
	User  string            `json:"user"`
	Metas map[string]string `json:"metas"`
	RunID string            `json:"run_id"`
}

// LoginView：LoginContent 内嵌 msg.Login，字段平铺在 content 顶层。
type LoginView struct {
	Version       string            `json:"version"`
	Hostname      string            `json:"hostname"`
	User          string            `json:"user"`
	RunID         string            `json:"run_id"`
	Metas         map[string]string `json:"metas"`
	ClientAddress string            `json:"client_address"`
}

// NewProxyView：NewProxyContent = user + 平铺的 msg.NewProxy。
type NewProxyView struct {
	User          UserInfo `json:"user"`
	ProxyName     string   `json:"proxy_name"`
	ProxyType     string   `json:"proxy_type"`
	RemotePort    int      `json:"remote_port"`
	SubDomain     string   `json:"subdomain"`
	CustomDomains []string `json:"custom_domains"`
	AllowUsers    []string `json:"allow_users"`
	Group         string   `json:"group"`
}

// CloseProxyView：CloseProxyContent = user + 平铺的 msg.CloseProxy。
type CloseProxyView struct {
	User      UserInfo `json:"user"`
	ProxyName string   `json:"proxy_name"`
}

// UserOnlyView 用于 Ping 与 NewWorkConn。
type UserOnlyView struct {
	User UserInfo `json:"user"`
}

// NewUserConnView 对应 NewUserConnContent。
type NewUserConnView struct {
	User       UserInfo `json:"user"`
	ProxyName  string   `json:"proxy_name"`
	ProxyType  string   `json:"proxy_type"`
	RemoteAddr string   `json:"remote_addr"`
}

// patchContent 只覆盖 patch 中的键，其余键（包括本程序不认识的新字段）原样保留。
func patchContent(raw json.RawMessage, patch map[string]any) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	for k, v := range patch {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		m[k] = b
	}
	return json.Marshal(m)
}
