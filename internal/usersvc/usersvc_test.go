package usersvc

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"

	"frp-auth/internal/config"
	"frp-auth/internal/crypto"
	"frp-auth/internal/model"
	"frp-auth/internal/store"
)

func newSvc(t *testing.T) *Service {
	t.Helper()
	t.Setenv("FRP_AUTH_SECURITY_SECRET_KEY", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=")
	t.Setenv("FRP_AUTH_FRPS_ALLOW_PORTS", "10000-10299")
	t.Setenv("FRP_AUTH_FRPS_SUBDOMAIN_HOST", "home.example.com")
	t.Setenv("FRP_AUTH_FRPS_PUBLIC_ADDR", "frp.example.com")
	t.Setenv("FRP_AUTH_FRPS_GLOBAL_TOKEN", "global")
	cfg, err := config.Load("")
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	keys, _ := crypto.DeriveKeys(cfg.SecretKey)
	return &Service{Cfg: cfg, Store: st, Keys: keys, Actor: "cli"}
}

func cp(name string, f func(*CreateParams)) CreateParams {
	p := CreateParams{Username: name}
	if f != nil {
		f(&p)
	}
	return p
}

func TestCreateAndManage(t *testing.T) {
	s := newSvc(t)
	changes := 0
	s.OnChange = func() { changes++ }

	u, token, err := s.Create(cp("mom", func(p *CreateParams) { p.DisplayName = "妈妈"; p.Subdomains = []string{"Mom-NAS"} }))
	if err != nil {
		t.Fatal(err)
	}
	if u.PortMin != 10000 || u.PortMax != 10099 || u.MaxProxies != 10 || strings.Join(u.AllowedTypes, ",") != "tcp,udp,http" || u.Status != "active" {
		t.Fatalf("默认值不符: %+v", u)
	}
	if !crypto.VerifyToken(token, u.TokenHash) {
		t.Fatal("返回的 token 与哈希不符")
	}
	u2, _, err := s.Create(cp("dad", nil))
	if err != nil || u2.PortMin != 10100 {
		t.Fatalf("应分配 10100 起: %+v %v", u2, err)
	}
	_, _, err = s.Create(cp("kid", func(p *CreateParams) { p.PortMin, p.PortMax = 10050, 10060 }))
	if !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), "mom") {
		t.Fatalf("端口重叠应冲突并指出用户: %v", err)
	}
	if _, _, err := s.Create(cp("kid", func(p *CreateParams) { p.PortMin, p.PortMax = 20000, 20010 })); !errors.Is(err, ErrInvalid) {
		t.Fatalf("超范围应为参数错误: %v", err)
	}
	if _, _, err := s.Create(cp("kid", func(p *CreateParams) { p.Subdomains = []string{"mom-nas"} })); !errors.Is(err, store.ErrConflict) || !strings.Contains(err.Error(), "已被用户 mom 使用") {
		t.Fatalf("域名冲突应指出用户: %v", err)
	}
	if _, _, err := s.Create(cp("kid", nil)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Create(cp("kid2", nil)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("端口段耗尽应报错: %v", err)
	}
	bad := []CreateParams{
		cp("Bad Name", nil),
		cp("aa", func(p *CreateParams) { p.DisplayName = "x\ny" }),
		cp("aa", func(p *CreateParams) { p.Note = "a\x00" }),
		cp("aa", func(p *CreateParams) { p.AllowedTypes = []string{"ftp"} }),
		cp("aa", func(p *CreateParams) { p.BandwidthLimit = "2GB" }),
		cp("aa", func(p *CreateParams) { p.AllowedVisitorCIDRs = []string{"bad"} }),
		cp("aa", func(p *CreateParams) { p.MaxProxies = -1 }),
		cp("aa", func(p *CreateParams) { p.MonthlyQuotaBytes = -1 }),
		cp("aa", func(p *CreateParams) { p.Status = "weird" }),
		cp("aa", func(p *CreateParams) { p.Subdomains = []string{"-x"} }),
		cp("aa", func(p *CreateParams) { p.CustomDomains = []string{"x.home.example.com"} }),
	}
	for _, p := range bad {
		if _, _, err := s.Create(p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v 应为参数错误，实际 %v", p, err)
		}
	}
	if _, _, err := s.Create(cp("mom", func(p *CreateParams) { p.PortMin, p.PortMax = 10290, 10299 })); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("重复用户名应冲突: %v", err)
	}

	// Update：端口段保持不变、修改字段、与他人重叠
	up, err := s.Update(u.ID, Params{DisplayName: "妈", MaxProxies: 3, AllowedTypes: []string{"tcp"}, Status: "disabled"})
	if err != nil || up.DisplayName != "妈" || up.PortMin != 10000 || up.Status != "disabled" || up.MaxProxies != 3 {
		t.Fatalf("更新不符: %+v %v", up, err)
	}
	if _, err := s.Update(u.ID, Params{PortMin: 10000, PortMax: 10050}); err != nil {
		t.Fatalf("缩小自己的端口段应成功: %v", err)
	}
	if _, err := s.Update(u.ID, Params{PortMin: 10000, PortMax: 10150}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("与 dad 重叠应冲突: %v", err)
	}
	if _, err := s.Update(u.ID, Params{BandwidthLimit: "x"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("非法参数应报错")
	}
	if _, err := s.Update(999, Params{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("不存在的用户应 ErrNotFound")
	}

	if err := s.SetStatus(u.ID, model.StatusDisabled); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(u.ID, model.StatusActive); err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour)
	if err := s.SetExpire(u.ID, &exp); err != nil {
		t.Fatal(err)
	}
	if err := s.SetExpire(u.ID, nil); err != nil {
		t.Fatal(err)
	}
	newTok, err := s.ResetToken(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Store.GetUser(u.ID)
	if crypto.VerifyToken(token, got.TokenHash) || !crypto.VerifyToken(newTok, got.TokenHash) {
		t.Fatal("重置后旧 token 应失效、新 token 生效")
	}
	d, err := s.AddDomain(u.ID, model.DomainCustom, "Photos.Example.com")
	if err != nil || d.Value != "photos.example.com" || d.ID == 0 {
		t.Fatalf("添加域名不符: %+v %v", d, err)
	}
	if _, err := s.AddDomain(u2.ID, model.DomainCustom, "photos.example.com"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("域名冲突应返回 ErrConflict: %v", err)
	}
	if _, err := s.AddDomain(u.ID, "other", "x"); !errors.Is(err, ErrInvalid) {
		t.Fatal("非法 kind 应报错")
	}
	if did, err := s.DomainIDByValue(u.ID, "PHOTOS.example.com"); err != nil || did != d.ID {
		t.Fatal("DomainIDByValue 不符")
	}
	if _, err := s.DomainIDByValue(u.ID, "none"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("不存在的域名应 ErrNotFound")
	}
	if err := s.RemoveDomain(u2.ID, d.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("不能删除其他用户的域名")
	}
	if err := s.RemoveDomain(u.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if id, err := s.IDByName("mom"); err != nil || id != u.ID {
		t.Fatal("IDByName 不符")
	}
	for _, f := range []error{s.SetStatus(999, "active"), s.RemoveDomain(999, 1), s.SetExpire(999, nil), s.Delete(999)} {
		if !errors.Is(f, store.ErrNotFound) {
			t.Fatalf("不存在的用户应返回 ErrNotFound: %v", f)
		}
	}
	if _, err := s.AddDomain(999, "subdomain", "x"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("应 ErrNotFound")
	}
	if _, err := s.ResetToken(999); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("应 ErrNotFound")
	}
	if _, err := s.IDByName("ghost"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("应 ErrNotFound")
	}

	// 审计带 actor 与 IP，且不含 token
	as := s.WithActor("admin:root", "1.2.3.4")
	as.SetStatus(u.ID, model.StatusActive)
	logs, _ := s.Store.ListAudit(100)
	if logs[0].Actor != "admin:root" || logs[0].IP != "1.2.3.4" {
		t.Fatalf("审计 actor/IP 不符: %+v", logs[0])
	}
	for _, l := range logs {
		if strings.Contains(l.Detail, newTok) || strings.Contains(l.Detail, token) {
			t.Fatal("审计日志中不得出现 token")
		}
	}

	cfgText, err := s.RenderConfig(u.ID, []string{"ssh", "web"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if _, err := toml.Decode(string(cfgText), &parsed); err != nil {
		t.Fatalf("配置不是合法 TOML: %v", err)
	}
	if parsed["user"] != "mom" || parsed["metadatas"].(map[string]any)["token"] != newTok || parsed["serverAddr"] != "frp.example.com" {
		t.Fatalf("配置内容不符: %v", parsed)
	}
	if _, err := s.RenderConfig(u2.ID, []string{"web"}, time.Now()); !errors.Is(err, ErrInvalid) {
		t.Fatal("没有子域名时 web 示例应报错")
	}
	if _, err := s.RenderConfig(999, nil, time.Now()); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("不存在的用户应报错")
	}

	if err := s.Delete(u2.ID); err != nil {
		t.Fatal(err)
	}
	if changes < 10 {
		t.Fatalf("变更回调次数不足: %d", changes)
	}
}
