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

func TestCreateAndManage(t *testing.T) {
	s := newSvc(t)
	changes := 0
	s.OnChange = func() { changes++ }

	u, token, err := s.Create(CreateParams{Username: "mom", DisplayName: "妈妈", Subdomains: []string{"Mom-NAS"}})
	if err != nil {
		t.Fatal(err)
	}
	if u.PortMin != 10000 || u.PortMax != 10099 || u.MaxProxies != 10 || strings.Join(u.AllowedTypes, ",") != "tcp,udp,http" {
		t.Fatalf("默认值不符: %+v", u)
	}
	if !crypto.VerifyToken(token, u.TokenHash) {
		t.Fatal("返回的 token 与哈希不符")
	}
	// 第二个用户自动分配下一个端口段
	u2, _, err := s.Create(CreateParams{Username: "dad"})
	if err != nil || u2.PortMin != 10100 {
		t.Fatalf("应分配 10100 起: %+v %v", u2, err)
	}
	// 端口段重叠 → 冲突
	if _, _, err := s.Create(CreateParams{Username: "kid", PortMin: 10050, PortMax: 10060}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("端口重叠应冲突: %v", err)
	}
	// 超出 allow_ports → 参数错误
	if _, _, err := s.Create(CreateParams{Username: "kid", PortMin: 20000, PortMax: 20010}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("超范围应为参数错误: %v", err)
	}
	// 端口段耗尽
	if _, _, err := s.Create(CreateParams{Username: "kid"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Create(CreateParams{Username: "kid2"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("端口段耗尽应报错: %v", err)
	}
	// 各类参数错误
	bad := []CreateParams{
		{Username: "Bad Name"},
		{Username: "aa", DisplayName: "x\ny"},
		{Username: "aa", Note: "a\x00"},
		{Username: "aa", AllowedTypes: []string{"ftp"}},
		{Username: "aa", BandwidthLimit: "2GB"},
		{Username: "aa", AllowedVisitorCIDRs: []string{"bad"}},
		{Username: "aa", MaxProxies: -1},
		{Username: "aa", Subdomains: []string{"-x"}},
		{Username: "aa", CustomDomains: []string{"x.home.example.com"}},
	}
	for _, p := range bad {
		if _, _, err := s.Create(p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v 应为参数错误，实际 %v", p, err)
		}
	}
	// 重复用户名
	if _, _, err := s.Create(CreateParams{Username: "mom", PortMin: 10290, PortMax: 10299}); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("重复用户名应冲突: %v", err)
	}

	if err := s.SetStatus("mom", model.StatusDisabled); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus("mom", model.StatusActive); err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour)
	if err := s.SetExpire("mom", &exp); err != nil {
		t.Fatal(err)
	}
	if err := s.SetExpire("mom", nil); err != nil {
		t.Fatal(err)
	}
	newTok, err := s.ResetToken("mom")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.Store.GetUserByName("mom")
	if crypto.VerifyToken(token, got.TokenHash) || !crypto.VerifyToken(newTok, got.TokenHash) {
		t.Fatal("重置后旧 token 应失效、新 token 生效")
	}
	if err := s.AddDomain("mom", model.DomainCustom, "Photos.Example.com"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddDomain("dad", model.DomainCustom, "photos.example.com"); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("域名冲突应返回 ErrConflict: %v", err)
	}
	if err := s.AddDomain("mom", "other", "x"); !errors.Is(err, ErrInvalid) {
		t.Fatal("非法 kind 应报错")
	}
	if err := s.RemoveDomain("mom", "photos.example.com"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []error{s.SetStatus("ghost", "active"), s.AddDomain("ghost", "subdomain", "x"), s.RemoveDomain("ghost", "x"), s.SetExpire("ghost", nil)} {
		if !errors.Is(f, store.ErrNotFound) {
			t.Fatalf("不存在的用户应返回 ErrNotFound: %v", f)
		}
	}
	if _, err := s.ResetToken("ghost"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("不存在的用户应返回 ErrNotFound")
	}
	if changes < 8 {
		t.Fatalf("变更回调次数不足: %d", changes)
	}
	logs, _ := s.Store.ListAudit(100)
	for _, l := range logs {
		if strings.Contains(l.Detail, newTok) || strings.Contains(l.Detail, token) {
			t.Fatal("审计日志中不得出现 token")
		}
	}

	cfgText, err := s.RenderConfig("mom", []string{"ssh", "web"}, time.Now())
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
	if _, err := s.RenderConfig("dad", []string{"web"}, time.Now()); !errors.Is(err, ErrInvalid) {
		t.Fatal("没有子域名时 web 示例应报错")
	}
	if _, err := s.RenderConfig("ghost", nil, time.Now()); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("不存在的用户应报错")
	}
}
