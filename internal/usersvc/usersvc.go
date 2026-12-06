// Package usersvc 是用户管理的业务层：参数校验、端口段分配、token 生成与配置渲染。
// 命令行（M1）与管理后台 API（M2）共用。
package usersvc

import (
	"encoding/json"
	"errors"
	"fmt"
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

func conflict(format string, args ...any) error {
	return fmt.Errorf("%w: %s", store.ErrConflict, fmt.Sprintf(format, args...))
}

type Service struct {
	Cfg   *config.Config
	Store *store.Store
	Keys  *crypto.Keys
	Actor string // 审计中的操作者，如 "cli" 或 "admin:xxx"
	IP    string // 审计中的来源 IP（后台操作时填写）
	// OnChange 在用户数据变更后调用（服务进程中用于立即刷新缓存）
	OnChange func()
}

// WithActor 返回一个使用指定操作者与 IP 的副本，用于按请求写审计。
func (s *Service) WithActor(actor, ip string) *Service {
	cp := *s
	cp.Actor, cp.IP = actor, ip
	return &cp
}

// Params 是创建 / 修改用户共用的参数。PortMin/PortMax 都为 0 表示自动分配（创建）或保持不变（修改）。
type Params struct {
	DisplayName         string
	Status              string // 修改时使用；创建时为空表示 active
	ExpireAt            *time.Time
	PortMin, PortMax    int
	MaxProxies          int
	AllowedTypes        []string
	BandwidthLimit      string
	MonthlyQuotaBytes   int64
	AllowedVisitorCIDRs []string
	Note                string
}

// CreateParams 是创建用户的参数。
type CreateParams struct {
	Params
	Username      string
	Subdomains    []string
	CustomDomains []string
}

func (s *Service) validate(p *Params) error {
	if err := policy.ValidateText("显示名", p.DisplayName, 64); err != nil {
		return invalid("%v", err)
	}
	if err := policy.ValidateText("备注", p.Note, 500); err != nil {
		return invalid("%v", err)
	}
	if p.Status == "" {
		p.Status = model.StatusActive
	}
	if p.Status != model.StatusActive && p.Status != model.StatusDisabled {
		return invalid("状态只能是 active 或 disabled")
	}
	if len(p.AllowedTypes) == 0 {
		p.AllowedTypes = model.DefaultTypes(s.Cfg.Frps.HTTPProxies)
	}
	if err := policy.ValidateTypes(p.AllowedTypes); err != nil {
		return invalid("%v", err)
	}
	if err := policy.ValidateBandwidth(p.BandwidthLimit); err != nil {
		return invalid("%v", err)
	}
	if _, err := policy.ParseCIDRs(p.AllowedVisitorCIDRs); err != nil {
		return invalid("%v", err)
	}
	if p.MaxProxies == 0 {
		p.MaxProxies = 10
	}
	if p.MaxProxies < 0 || p.MaxProxies > 1000 {
		return invalid("最大代理数应在 1-1000 之间")
	}
	if p.MonthlyQuotaBytes < 0 {
		return invalid("流量配额不能为负数")
	}
	return nil
}

// checkPorts 校验端口段；与他人重叠时返回 ErrConflict（并指出冲突用户），其余为 ErrInvalid。
func (s *Service) checkPorts(min, max int, selfID int64) error {
	others, err := s.portRanges(selfID)
	if err != nil {
		return err
	}
	if err := policy.ValidatePortRange(min, max, s.Cfg.AllowPortMin, s.Cfg.AllowPortMax, others); err != nil {
		for _, o := range others {
			if min <= o.Max && o.Min <= max && min <= max {
				return conflict("%v", err)
			}
		}
		return invalid("%v", err)
	}
	return nil
}

// Create 校验参数并创建用户，返回用户与一次性明文 token。
func (s *Service) Create(p CreateParams) (*model.User, string, error) {
	if err := policy.ValidateUsername(p.Username); err != nil {
		return nil, "", invalid("%v", err)
	}
	if err := s.validate(&p.Params); err != nil {
		return nil, "", err
	}
	if p.PortMin == 0 && p.PortMax == 0 {
		others, err := s.portRanges(0)
		if err != nil {
			return nil, "", err
		}
		min, max, ok := policy.NextFreeBlock(s.Cfg.AllowPortMin, s.Cfg.AllowPortMax, s.Cfg.Frps.DefaultPortBlock, others)
		if !ok {
			return nil, "", invalid("allow_ports 中已没有可分配的 %d 个连续空闲端口", s.Cfg.Frps.DefaultPortBlock)
		}
		p.PortMin, p.PortMax = min, max
	} else if err := s.checkPorts(p.PortMin, p.PortMax, 0); err != nil {
		return nil, "", err
	}

	var domains []model.Domain
	for _, d := range p.Subdomains {
		dom, err := s.prepareDomain(model.DomainSubdomain, d)
		if err != nil {
			return nil, "", err
		}
		domains = append(domains, dom)
	}
	for _, d := range p.CustomDomains {
		dom, err := s.prepareDomain(model.DomainCustom, d)
		if err != nil {
			return nil, "", err
		}
		domains = append(domains, dom)
	}

	token, enc, hash, err := s.newToken()
	if err != nil {
		return nil, "", err
	}
	u := &model.User{
		Username: p.Username, DisplayName: p.DisplayName, TokenEnc: enc, TokenHash: hash,
		Status: p.Status, ExpireAt: p.ExpireAt, PortMin: p.PortMin, PortMax: p.PortMax,
		MaxProxies: p.MaxProxies, AllowedTypes: p.AllowedTypes, BandwidthLimit: p.BandwidthLimit,
		MonthlyQuotaBytes: p.MonthlyQuotaBytes, AllowedVisitorCIDRs: p.AllowedVisitorCIDRs, Note: p.Note,
	}
	id, err := s.Store.CreateUser(u, domains)
	if err != nil {
		return nil, "", err
	}
	created, err := s.Store.GetUser(id)
	if err != nil {
		return nil, "", err
	}
	s.audit(&id, "user_create", map[string]any{"username": u.Username, "ports": fmt.Sprintf("%d-%d", u.PortMin, u.PortMax)})
	s.changed()
	return created, token, nil
}

// Update 修改用户（不含用户名与 token）。
func (s *Service) Update(id int64, p Params) (*model.User, error) {
	u, err := s.Store.GetUser(id)
	if err != nil {
		return nil, err
	}
	if err := s.validate(&p); err != nil {
		return nil, err
	}
	if p.PortMin == 0 && p.PortMax == 0 {
		p.PortMin, p.PortMax = u.PortMin, u.PortMax
	} else if err := s.checkPorts(p.PortMin, p.PortMax, id); err != nil {
		return nil, err
	}
	u.DisplayName, u.Status, u.ExpireAt = p.DisplayName, p.Status, p.ExpireAt
	u.PortMin, u.PortMax, u.MaxProxies = p.PortMin, p.PortMax, p.MaxProxies
	u.AllowedTypes, u.BandwidthLimit, u.MonthlyQuotaBytes = p.AllowedTypes, p.BandwidthLimit, p.MonthlyQuotaBytes
	u.AllowedVisitorCIDRs, u.Note = p.AllowedVisitorCIDRs, p.Note
	if err := s.Store.UpdateUser(u); err != nil {
		return nil, err
	}
	s.audit(&id, "user_update", map[string]any{"username": u.Username})
	s.changed()
	return s.Store.GetUser(id)
}

// Delete 删除用户，域名级联删除，流量与审计记录保留。
func (s *Service) Delete(id int64) error {
	u, err := s.Store.GetUser(id)
	if err != nil {
		return err
	}
	if err := s.Store.DeleteUser(id); err != nil {
		return err
	}
	s.audit(&id, "user_delete", map[string]any{"username": u.Username})
	s.changed()
	return nil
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
func (s *Service) SetStatus(id int64, status string) error {
	u, err := s.Store.GetUser(id)
	if err != nil {
		return err
	}
	if err := s.Store.SetUserStatus(id, status); err != nil {
		return err
	}
	action := "user_enable"
	if status == model.StatusDisabled {
		action = "user_disable"
	}
	s.audit(&id, action, map[string]any{"username": u.Username})
	s.changed()
	return nil
}

// SetExpire 设置到期时间，nil 表示永不过期。
func (s *Service) SetExpire(id int64, t *time.Time) error {
	u, err := s.Store.GetUser(id)
	if err != nil {
		return err
	}
	if err := s.Store.SetUserExpire(id, t); err != nil {
		return err
	}
	d := map[string]any{"username": u.Username, "expire_at": nil}
	if t != nil {
		d["expire_at"] = t.UTC().Format(time.RFC3339)
	}
	s.audit(&id, "user_update", d)
	s.changed()
	return nil
}

// ResetToken 生成新 token，旧配置立即失效。
func (s *Service) ResetToken(id int64) (string, error) {
	u, err := s.Store.GetUser(id)
	if err != nil {
		return "", err
	}
	token, enc, hash, err := s.newToken()
	if err != nil {
		return "", err
	}
	if err := s.Store.SetUserToken(id, enc, hash); err != nil {
		return "", err
	}
	// 未使用的一次性安装链接一并作废：重置 token 往往意味着旧配置泄露，链接可能也已外传
	if err := s.Store.RevokeInstallLinks(id, time.Now()); err != nil {
		return "", err
	}
	s.audit(&id, "token_reset", map[string]any{"username": u.Username})
	s.changed()
	return token, nil
}

// prepareDomain 校验域名格式并检查是否已被占用（占用时指出用户）。
func (s *Service) prepareDomain(kind, value string) (model.Domain, error) {
	value = policy.NormalizeDomain(value)
	var err error
	switch kind {
	case model.DomainSubdomain:
		err = policy.ValidateSubdomain(value)
	case model.DomainCustom:
		err = policy.ValidateCustomDomain(value, s.Cfg.Frps.SubdomainHost)
	default:
		err = errors.New("kind 只能是 subdomain 或 custom")
	}
	if err != nil {
		return model.Domain{}, invalid("%v", err)
	}
	owner, err := s.Store.DomainOwner(value)
	if err != nil {
		return model.Domain{}, err
	}
	if owner != "" {
		return model.Domain{}, conflict("域名 %s 已被用户 %s 使用", value, owner)
	}
	return model.Domain{Kind: kind, Value: value}, nil
}

// AddDomain 为用户添加子域名或自定义域名。
func (s *Service) AddDomain(id int64, kind, value string) (*model.Domain, error) {
	u, err := s.Store.GetUser(id)
	if err != nil {
		return nil, err
	}
	d, err := s.prepareDomain(kind, value)
	if err != nil {
		return nil, err
	}
	d.UserID = id
	if d.ID, err = s.Store.AddDomain(d); err != nil {
		return nil, err
	}
	s.audit(&id, "domain_add", map[string]any{"username": u.Username, "kind": d.Kind, "value": d.Value})
	s.changed()
	return &d, nil
}

// RemoveDomain 删除用户的某个域名（按域名 ID）。
func (s *Service) RemoveDomain(id, domainID int64) error {
	d, err := s.Store.GetDomain(id, domainID)
	if err != nil {
		return err
	}
	if err := s.Store.DeleteDomain(id, d.Value); err != nil {
		return err
	}
	s.audit(&id, "domain_remove", map[string]any{"value": d.Value})
	s.changed()
	return nil
}

// RenderConfig 生成用户的 frpc.toml，examples 为示例代理名列表。
func (s *Service) RenderConfig(id int64, examples []string, now time.Time) ([]byte, error) {
	u, err := s.Store.GetUser(id)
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

// IDByName 把用户名解析为 ID（命令行使用）。
func (s *Service) IDByName(name string) (int64, error) {
	u, err := s.Store.GetUserByName(name)
	if err != nil {
		return 0, err
	}
	return u.ID, nil
}

// DomainIDByValue 把域名解析为该用户的域名 ID（命令行使用）。
func (s *Service) DomainIDByValue(userID int64, value string) (int64, error) {
	ds, err := s.Store.ListDomains(userID)
	if err != nil {
		return 0, err
	}
	value = policy.NormalizeDomain(value)
	for _, d := range ds {
		if d.Value == value {
			return d.ID, nil
		}
	}
	return 0, store.ErrNotFound
}

func (s *Service) audit(userID *int64, action string, detail map[string]any) {
	b, _ := json.Marshal(detail)
	_ = s.Store.InsertAudit(model.AuditLog{Time: time.Now(), Actor: s.Actor, UserID: userID, Action: action, Detail: string(b), IP: s.IP})
}

func (s *Service) changed() {
	if s.OnChange != nil {
		s.OnChange()
	}
}
