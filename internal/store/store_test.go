package store

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"frp-auth/internal/model"
)

func openTest(t *testing.T) *Store {
	t.Helper()
	p := filepath.Join(t.TempDir(), "sub", "t.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("数据库文件权限应为 600，实际 %v", st.Mode().Perm())
	}
	return s
}

func newUser(name string, min, max int) *model.User {
	return &model.User{Username: name, TokenEnc: []byte{1}, TokenHash: "h-" + name, Status: model.StatusActive,
		PortMin: min, PortMax: max, MaxProxies: 10, AllowedTypes: []string{"tcp", "http"}}
}

func TestUserLifecycle(t *testing.T) {
	s := openTest(t)
	exp := time.Now().Add(time.Hour).Truncate(time.Second)
	u := newUser("mom", 10100, 10199)
	u.ExpireAt = &exp
	u.AllowedVisitorCIDRs = []string{"10.0.0.0/8"}
	id, err := s.CreateUser(u, []model.Domain{{Kind: model.DomainSubdomain, Value: "mom-nas"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(newUser("mom", 1, 2), nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("重复用户名应冲突: %v", err)
	}
	if _, err := s.CreateUser(newUser("dad", 1, 2), []model.Domain{{Kind: model.DomainSubdomain, Value: "mom-nas"}}); !errors.Is(err, ErrConflict) {
		t.Fatalf("重复域名应冲突: %v", err)
	}
	if _, err := s.GetUserByName("dad"); !errors.Is(err, ErrNotFound) {
		t.Fatal("冲突时事务应回滚")
	}

	got, err := s.GetUser(id)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "mom" || got.ExpireAt == nil || !got.ExpireAt.Equal(exp) || len(got.AllowedTypes) != 2 || got.AllowedVisitorCIDRs[0] != "10.0.0.0/8" {
		t.Fatalf("读取结果不符: %+v", got)
	}
	if err := s.SetUserStatus(id, model.StatusDisabled); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserToken(id, []byte{2}, "h2"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserExpire(id, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.UpdateLastLogin(id, "1.2.3.4", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetUserByName("mom")
	if got.Status != model.StatusDisabled || got.TokenHash != "h2" || got.ExpireAt != nil || got.LastLoginIP != "1.2.3.4" {
		t.Fatalf("更新未生效: %+v", got)
	}
	if err := s.SetUserStatus(999, model.StatusActive); !errors.Is(err, ErrNotFound) {
		t.Fatal("不存在的用户应返回 ErrNotFound")
	}
	all, _ := s.ListUsers()
	if len(all) != 1 {
		t.Fatalf("用户数应为 1，实际 %d", len(all))
	}

	if _, err := s.AddDomain(model.Domain{UserID: id, Kind: model.DomainCustom, Value: "photos.example.com"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDomain(model.Domain{UserID: id, Kind: model.DomainCustom, Value: "photos.example.com"}); !errors.Is(err, ErrConflict) {
		t.Fatal("重复域名应冲突")
	}
	ds, _ := s.ListDomains(id)
	if len(ds) != 2 {
		t.Fatalf("域名数应为 2，实际 %d", len(ds))
	}
	if err := s.DeleteDomain(id, "photos.example.com"); err != nil {
		t.Fatal(err)
	}
	all2, _ := s.ListAllDomains()
	if len(all2) != 1 {
		t.Fatal("删除域名未生效")
	}
}

func TestProxiesAndAudit(t *testing.T) {
	s := openTest(t)
	id, _ := s.CreateUser(newUser("mom", 10100, 10199), nil)
	now := time.Now()
	if err := s.UpsertProxyOnline(model.Proxy{UserID: id, Name: "mom.ssh", Type: "tcp", RemotePort: 10100}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertProxyOnline(model.Proxy{UserID: id, Name: "mom.web", Type: "http", Subdomain: "mom"}, now); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertProxyOnline(model.Proxy{UserID: id, Name: "mom.ssh", Type: "tcp", RemotePort: 10101}, now); err != nil {
		t.Fatal(err)
	}
	ps, _ := s.ListProxies(id)
	if len(ps) != 2 || ps[0].RemotePort != 10101 || !ps[0].Online {
		t.Fatalf("upsert 结果不符: %+v", ps)
	}
	if err := s.SetProxyOffline("mom.ssh", now); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkAllProxiesOffline(); err != nil {
		t.Fatal(err)
	}
	ps, _ = s.ListProxies(0)
	for _, p := range ps {
		if p.Online {
			t.Fatal("应全部离线")
		}
	}
	if ps[0].LastCloseAt == nil {
		t.Fatal("应记录关闭时间")
	}

	if err := s.InsertAudit(model.AuditLog{Time: now, Actor: "plugin", UserID: &id, Action: "login_ok", IP: "1.1.1.1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertAudit(model.AuditLog{Time: now, Actor: "plugin", Action: "login_reject", Detail: `{"reason":"x"}`}); err != nil {
		t.Fatal(err)
	}
	logs, _ := s.ListAudit(10)
	if len(logs) != 2 || logs[0].Action != "login_reject" || logs[0].UserID != nil || *logs[1].UserID != id || logs[1].Detail != "{}" {
		t.Fatalf("审计日志不符: %+v", logs)
	}
}

func TestDataVersionDetectsOtherProcess(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	a, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	v1, _ := a.DataVersion()
	// 自己写入不改变
	a.CreateUser(newUser("self", 1, 2), nil)
	if v, _ := a.DataVersion(); v != v1 {
		t.Fatal("本连接写入不应改变 data_version")
	}
	// 另一个连接（模拟命令行进程）写入后改变
	b.CreateUser(newUser("other", 3, 4), nil)
	if v, _ := a.DataVersion(); v == v1 {
		t.Fatal("其他连接写入后 data_version 应变化")
	}
}

func TestReopenKeepsVersion(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(p)
	if err != nil {
		t.Fatalf("重复打开不应重新执行迁移: %v", err)
	}
	var v int
	s.DB().QueryRow(`PRAGMA user_version`).Scan(&v)
	if v != len(migrations) {
		t.Fatalf("user_version = %d", v)
	}
	s.Close()
}

func TestInstallLinks(t *testing.T) {
	s := openTest(t)
	id, err := s.CreateUser(newUser("mom", 10100, 10199), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, err := s.CreateInstallLink(InstallLink{UserID: id, Platform: "linux", Examples: "ssh", ExpireAt: now.Add(time.Hour)}, "h1", now); err != nil {
		t.Fatal(err)
	}
	s.CreateInstallLink(InstallLink{UserID: id, Platform: "linux", ExpireAt: now.Add(-time.Second)}, "h2", now)
	s.CreateInstallLink(InstallLink{UserID: id, Platform: "windows", ExpireAt: now.Add(time.Hour)}, "h3", now)

	if _, err := s.PeekInstallLink("h1", now); err != nil {
		t.Fatal("未使用的链接应可查看")
	}
	l, err := s.ConsumeInstallLink("h1", now)
	if err != nil || l.UserID != id || l.Platform != "linux" || l.Examples != "ssh" {
		t.Fatalf("首次使用应成功: %+v %v", l, err)
	}
	if _, err := s.ConsumeInstallLink("h1", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("用过一次后应失效")
	}
	if _, err := s.ConsumeInstallLink("h2", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("过期后应失效")
	}
	if _, err := s.ConsumeInstallLink("nope", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("不存在应失效")
	}
	if err := s.RevokeInstallLinks(id, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PeekInstallLink("h3", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("撤销后应失效")
	}
	// 删除用户级联删除链接
	s.CreateInstallLink(InstallLink{UserID: id, Platform: "linux", ExpireAt: now.Add(time.Hour)}, "h4", now)
	if err := s.DeleteUser(id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PeekInstallLink("h4", now); !errors.Is(err, ErrNotFound) {
		t.Fatal("删除用户后链接应消失")
	}
}
