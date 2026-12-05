// Package usersvc 是用户管理的业务层：参数校验、端口段分配、token 生成与配置渲染。
// 命令行（M1）与管理后台 API（M2）共用。
package usersvc

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"frp-auth/internal/config"
	"frp-auth/internal/crypto"
	"frp-auth/internal/frpcgen"
	"frp-auth/internal/model"
	"frp-auth/internal/policy"
	"frp-auth/internal/store"
)

// ErrInvalid 表示参数校验失败（对应 HTTP 400）。
var ErrInvalid = errors.New("参数错误")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

type Service struct {
	Cfg   *config.Config
	Store *store.Store
	Keys  *crypto.Keys
	Actor string // 审计中的操作者，如 "cli" 或 "admin:xxx"
	// OnChange 在用户数据变更后调用（服务进程中用于立即刷新缓存）
	OnChange func()
}

// CreateParams 是创建用户的参数。PortMin/PortMax 为 0 表示自动分配。
type CreateParams struct {
	Username            string
	DisplayName         string
	ExpireAt            *time.Time
	PortMin, PortMax    int
	MaxProxies          int
	AllowedTypes        []string
	BandwidthLimit      string
	MonthlyQuotaBytes   int64
	AllowedVisitorCIDRs []string
	Note                string
	Subdomains          []string
	CustomDomains       []string
}

// Create 校验参数并创建用户，返回用户与一次性明文 token。
func (s *Service) Create(p CreateParams) (*model.User, string, error) {
	if err := policy.ValidateUsername(p.Username); err != nil {
		return nil, "", invalid("%v", err)
	}
	if err := policy.ValidateText("显示名", p.DisplayName, 64); err != nil {
		return nil, "", invalid("%v", err)
	}
	if err := policy.ValidateText("备注", p.Note, 500); err != nil {
		return nil, "", invalid("%v", err)
	}
	if len(p.AllowedTypes) == 0 {
		p.AllowedTypes = model.DefaultAllowedTypes
	}
	if err := policy.ValidateTypes(p.AllowedTypes); err != nil {
		return nil, "", invalid("%v", err)
	}
	if err := policy.ValidateBandwidth(p.BandwidthLimit); err != nil {
		return nil, "", invalid("%v", err)
	}
	if _, err := policy.ParseCIDRs(p.AllowedVisitorCIDRs); err != nil {
		return nil, "", invalid("%v", err)
	}
	if p.MaxProxies == 0 {
		p.MaxProxies = 10
	}
	if p.MaxProxies < 0 || p.MonthlyQuotaBytes < 0 {
		return nil, "", invalid("最大代理数与流量配额不能为负数")
	}

	others, err := s.portRanges(0)
	if err != nil {
		return nil, "", err
	}
	if p.PortMin == 0 && p.PortMax == 0 {
		min, max, ok := policy.NextFreeBlock(s.Cfg.AllowPortMin, s.Cfg.AllowPortMax, s.Cfg.Frps.DefaultPortBlock, others)
		if !ok {
			return nil, "", invalid("allow_ports 中已没有可分配的 %d 个连续空闲端口", s.Cfg.Frps.DefaultPortBlock)
		}
		p.PortMin, p.PortMax = min, max
	} else if err := policy.ValidatePortRange(p.PortMin, p.PortMax, s.Cfg.AllowPortMin, s.Cfg.AllowPortMax, others); err != nil {
		if strings.Contains(err.Error(), "重叠") {
			return nil, "", fmt.Errorf("%w: %v", store.ErrConflict, err)
		}
		return nil, "", invalid("%v", err)
	}

	var domains []model.Domain
	for _, d := range p.Subdomains {
		d = policy.NormalizeDomain(d)
		if err := policy.ValidateSubdomain(d); err != nil {
			return nil, "", invalid("%v", err)
		}
		domains = append(domains, model.Domain{Kind: model.DomainSubdomain, Value: d})
	}
	for _, d := range p.CustomDomains {
		d = policy.NormalizeDomain(d)
		if err := policy.ValidateCustomDomain(d, s.Cfg.Frps.SubdomainHost); err != nil {
			return nil, "", invalid("%v", err)
		}
		domains = append(domains, model.Domain{Kind: model.DomainCustom, Value: d})
	}

	token, enc, hash, err := s.newToken()
	if err != nil {
		return nil, "", err
	}
	u := &model.User{
		Username: p.Username, DisplayName: p.DisplayName, TokenEnc: enc, TokenHash: hash,
		Status: model.StatusActive, ExpireAt: p.ExpireAt, PortMin: p.PortMin, PortMax: p.PortMax,
		MaxProxies: p.MaxProxies, AllowedTypes: p.AllowedTypes, BandwidthLimit: p.BandwidthLimit,
		MonthlyQuotaBytes: p.MonthlyQuotaBytes, AllowedVisitorCIDRs: p.AllowedVisitorCIDRs, Note: p.Note,
	}
	id, err := s.Store.CreateUser(u, domains)
	if err != nil {
		return nil, "", err
	}
	u.ID = id
	s.audit(&id, "user_create", map[string]any{"username": u.Username, "ports": fmt.Sprintf("%d-%d", u.PortMin, u.PortMax)})
	s.changed()
	return u, token, nil
}

func (s *Service) newToken() (token string, enc []byte, hash string, err error) {
	token, err = crypto.GenerateToken()
	if err != nil {
		return
	}
	enc, err = crypto.Encrypt(s.Keys.TokenEnc, token)
	hash = crypto.HashToken(token)
	return
}

func (s *Service) portRanges(exceptID int64) ([]policy.PortRange, error) {
	users, err := s.Store.ListUsers()
	if err != nil {
		return nil, err
	}
	var out []policy.PortRange
	for _, u := range users {
		if u.ID != exceptID {
			out = append(out, policy.PortRange{Owner: u.Username, Min: u.PortMin, Max: u.PortMax})
		}
	}
	return out, nil
}

// SetStatus 启用或禁用用户。
func (s *Service) SetStatus(username, status string) error {
	u, err := s.Store.GetUserByName(username)
	if err != nil {
		return err
	}
	if err := s.Store.SetUserStatus(u.ID, status); err != nil {
		return err
	}
	action := "user_enable"
	if status == model.StatusDisabled {
		action = "user_disable"
	}
	s.audit(&u.ID, action, map[string]any{"username": username})
	s.changed()
	return nil
}

// SetExpire 设置到期时间，nil 表示永不过期。
func (s *Service) SetExpire(username string, t *time.Time) error {
	u, err := s.Store.GetUserByName(username)
	if err != nil {
		return err
	}
	if err := s.Store.SetUserExpire(u.ID, t); err != nil {
		return err
	}
	d := map[string]any{"username": username, "expire_at": nil}
	if t != nil {
		d["expire_at"] = t.UTC().Format(time.RFC3339)
	}
	s.audit(&u.ID, "user_update", d)
	s.changed()
	return nil
}

// ResetToken 生成新 token，旧配置立即失效（缓存刷新后）。
func (s *Service) ResetToken(username string) (string, error) {
	u, err := s.Store.GetUserByName(username)
	if err != nil {
		return "", err
	}
	token, enc, hash, err := s.newToken()
	if err != nil {
		return "", err
	}
	if err := s.Store.SetUserToken(u.ID, enc, hash); err != nil {
		return "", err
	}
	s.audit(&u.ID, "token_reset", map[string]any{"username": username})
	s.changed()
	return token, nil
}

// AddDomain 为用户添加子域名或自定义域名。
func (s *Service) AddDomain(username, kind, value string) error {
	u, err := s.Store.GetUserByName(username)
	if err != nil {
		return err
	}
	value = policy.NormalizeDomain(value)
	switch kind {
	case model.DomainSubdomain:
		err = policy.ValidateSubdomain(value)
	case model.DomainCustom:
		err = policy.ValidateCustomDomain(value, s.Cfg.Frps.SubdomainHost)
	default:
		err = errors.New("kind 只能是 subdomain 或 custom")
	}
	if err != nil {
		return invalid("%v", err)
	}
	if _, err := s.Store.AddDomain(model.Domain{UserID: u.ID, Kind: kind, Value: value}); err != nil {
		return err
	}
	s.audit(&u.ID, "domain_add", map[string]any{"username": username, "kind": kind, "value": value})
	s.changed()
	return nil
}

// RemoveDomain 删除用户的域名。
func (s *Service) RemoveDomain(username, value string) error {
	u, err := s.Store.GetUserByName(username)
	if err != nil {
		return err
	}
	value = policy.NormalizeDomain(value)
	if err := s.Store.DeleteDomain(u.ID, value); err != nil {
		return err
	}
	s.audit(&u.ID, "domain_remove", map[string]any{"username": username, "value": value})
	s.changed()
	return nil
}

// RenderConfig 生成用户的 frpc.toml，examples 为示例代理名列表。
func (s *Service) RenderConfig(username string, examples []string, now time.Time) ([]byte, error) {
	u, err := s.Store.GetUserByName(username)
	if err != nil {
		return nil, err
	}
	token, err := crypto.Decrypt(s.Keys.TokenEnc, u.TokenEnc)
	if err != nil {
		return nil, err
	}
	domains, err := s.Store.ListDomains(u.ID)
	if err != nil {
		return nil, err
	}
	var subs []string
	for _, d := range domains {
		if d.Kind == model.DomainSubdomain {
			subs = append(subs, d.Value)
		}
	}
	ex, err := frpcgen.BuildExamples(examples, u.PortMin, u.PortMax, subs)
	if err != nil {
		return nil, invalid("%v", err)
	}
	display := u.DisplayName
	if display == "" {
		display = u.Username
	}
	return frpcgen.Render(frpcgen.Data{
		DisplayName: display, GeneratedAt: now.In(s.Cfg.Location).Format("2006-01-02 15:04"),
		PortMin: u.PortMin, PortMax: u.PortMax, Subdomains: subs, SubdomainHost: s.Cfg.Frps.SubdomainHost,
		ServerAddr: s.Cfg.Frps.PublicAddr, ServerPort: s.Cfg.Frps.BindPort, Username: u.Username,
		GlobalToken: s.Cfg.Frps.GlobalToken, UserToken: token, TLS: s.Cfg.Frps.TLS, Examples: ex,
	})
}

func (s *Service) audit(userID *int64, action string, detail map[string]any) {
	b, _ := json.Marshal(detail)
	_ = s.Store.InsertAudit(model.AuditLog{Time: time.Now(), Actor: s.Actor, UserID: userID, Action: action, Detail: string(b)})
}

func (s *Service) changed() {
	if s.OnChange != nil {
		s.OnChange()
	}
}
