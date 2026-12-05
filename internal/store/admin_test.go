package store

import (
	"errors"
	"testing"
	"time"

	"frp-auth/internal/model"
)

func TestAdmins(t *testing.T) {
	s := openTest(t)
	if n, _ := s.CountAdmins(); n != 0 {
		t.Fatal("初始应无管理员")
	}
	if _, err := s.FirstAdmin(); !errors.Is(err, ErrNotFound) {
		t.Fatal("无管理员时应 ErrNotFound")
	}
	a, err := s.CreateFirstAdmin("root", "h1")
	if err != nil || a.PwdVersion != 1 || a.MustChangePassword {
		t.Fatalf("创建结果不符: %+v %v", a, err)
	}
	if _, err := s.CreateFirstAdmin("other", "h"); !errors.Is(err, ErrConflict) {
		t.Fatal("已有管理员时不能再次创建")
	}
	if err := s.SetAdminPassword(a.ID, "h2", true); err != nil {
		t.Fatal(err)
	}
	b, _ := s.GetAdminByName("root")
	if b.PasswordHash != "h2" || b.PwdVersion != 2 || !b.MustChangePassword {
		t.Fatalf("改密结果不符: %+v", b)
	}
	if f, _ := s.FirstAdmin(); f.ID != a.ID {
		t.Fatal("FirstAdmin 不符")
	}
	if _, err := s.GetAdmin(99); !errors.Is(err, ErrNotFound) {
		t.Fatal("应 ErrNotFound")
	}
	if _, err := s.GetAdminByName("x"); !errors.Is(err, ErrNotFound) {
		t.Fatal("应 ErrNotFound")
	}
	if err := s.SetAdminPassword(99, "x", false); !errors.Is(err, ErrNotFound) {
		t.Fatal("应 ErrNotFound")
	}
}

func TestUpdateDeleteAndQueries(t *testing.T) {
	s := openTest(t)
	id, _ := s.CreateUser(newUser("mom", 100, 199), []model.Domain{{Kind: model.DomainSubdomain, Value: "mom"}})
	u, _ := s.GetUser(id)
	u.DisplayName, u.PortMax, u.AllowedTypes = "妈妈", 150, []string{"tcp"}
	if err := s.UpdateUser(u); err != nil {
		t.Fatal(err)
	}
	u2, _ := s.GetUser(id)
	if u2.DisplayName != "妈妈" || u2.PortMax != 150 || len(u2.AllowedTypes) != 1 {
		t.Fatalf("更新不符: %+v", u2)
	}
	ds, _ := s.ListDomains(id)
	if d, err := s.GetDomain(id, ds[0].ID); err != nil || d.Value != "mom" {
		t.Fatal("GetDomain 不符")
	}
	if _, err := s.GetDomain(id+1, ds[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("其他用户的域名应 ErrNotFound")
	}
	if owner, _ := s.DomainOwner("mom"); owner != "mom" {
		t.Fatal("DomainOwner 不符")
	}
	if owner, _ := s.DomainOwner("none"); owner != "" {
		t.Fatal("不存在的域名应返回空")
	}

	s.DB().Exec(`INSERT INTO traffic_daily (proxy_name, date, user_id, bytes_in, bytes_out) VALUES
		('mom.a','2026-12-01',?,10,5), ('mom.b','2026-12-05',?,1,1), ('mom.a','2026-11-30',?,100,100)`, id, id, id)
	m, _ := s.MonthTrafficByUser("2026-12-01", "2026-12-31")
	if m[id] != 17 {
		t.Fatalf("月流量应为 17，实际 %d", m[id])
	}
	p, _ := s.TrafficByProxyOn("2026-12-05")
	if p["mom.b"] != 2 {
		t.Fatal("按代理流量不符")
	}

	t0 := time.Now().Add(-time.Hour)
	for i, act := range []string{"login_ok", "login_reject", "login_reject"} {
		s.InsertAudit(model.AuditLog{Time: t0.Add(time.Duration(i) * time.Minute), Actor: "plugin", UserID: &id, Action: act})
	}
	s.InsertAudit(model.AuditLog{Time: t0, Actor: "plugin", Action: "login_reject"})
	items, total, err := s.QueryAudit(AuditFilter{UserID: id, Action: "login_reject", Limit: 1})
	if err != nil || total != 2 || len(items) != 1 {
		t.Fatalf("筛选结果不符: %d %d %v", total, len(items), err)
	}
	from := t0.Add(90 * time.Second)
	to := time.Now()
	if _, total, _ = s.QueryAudit(AuditFilter{From: &from, To: &to, Limit: 10}); total != 1 {
		t.Fatalf("时间筛选应得 1 条，实际 %d", total)
	}

	if err := s.DeleteUser(id); err != nil {
		t.Fatal(err)
	}
	if ds, _ := s.ListDomains(id); len(ds) != 0 {
		t.Fatal("删除用户应级联删除域名")
	}
	if _, total, _ := s.QueryAudit(AuditFilter{Limit: 10}); total != 4 {
		t.Fatal("删除用户不应删除审计记录")
	}
	if err := s.DeleteUser(id); !errors.Is(err, ErrNotFound) {
		t.Fatal("重复删除应 ErrNotFound")
	}
}
