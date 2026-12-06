package stats

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"frp-auth/internal/cache"
	"frp-auth/internal/frpsapi"
	"frp-auth/internal/model"
	"frp-auth/internal/policy"
	"frp-auth/internal/store"
)

type fakeSource struct {
	list []frpsapi.ProxyStats
	err  error
}

func (f *fakeSource) Proxies(context.Context) ([]frpsapi.ProxyStats, error) { return f.list, f.err }

func ps(name, typ, status string, in, out int64, port int) frpsapi.ProxyStats {
	p := frpsapi.ProxyStats{Name: name, Type: typ, Status: status, TodayTrafficIn: in, TodayTrafficOut: out}
	p.Conf.RemotePort = port
	return p
}

type env struct {
	st    *store.Store
	cache *cache.Cache
	src   *fakeSource
	col   *Collector
	now   time.Time
	ids   map[string]int64
}

var sh, _ = time.LoadLocation("Asia/Shanghai")

func setup(t *testing.T) *env {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{st: st, cache: cache.New(), src: &fakeSource{}, ids: map[string]int64{},
		now: time.Date(2026, 12, 6, 10, 0, 0, 0, sh)}
	for i, name := range []string{"mom", "dad"} {
		u := &model.User{Username: name, TokenEnc: []byte{1}, TokenHash: "h", Status: model.StatusActive,
			PortMin: 10000 + i*100, PortMax: 10099 + i*100, MaxProxies: 10, AllowedTypes: []string{"tcp"}}
		if name == "mom" {
			u.MonthlyQuotaBytes = 1000
		}
		id, err := st.CreateUser(u, nil)
		if err != nil {
			t.Fatal(err)
		}
		e.ids[name] = id
	}
	e.reload(t)
	e.col = &Collector{Store: st, Cache: e.cache, Frps: e.src, Loc: sh, Now: func() time.Time { return e.now }}
	return e
}

func (e *env) reload(t *testing.T) {
	users, err := e.st.ListUsers()
	if err != nil {
		t.Fatal(err)
	}
	e.cache.Load(users, nil)
}

func (e *env) total(t *testing.T, user string, from, to string) int64 {
	t.Helper()
	m, err := e.st.MonthTrafficByUser(from, to)
	if err != nil {
		t.Fatal(err)
	}
	return m[e.ids[user]]
}

func (e *env) auditCount(t *testing.T, action string) int {
	_, n, err := e.st.QueryAudit(store.AuditFilter{Action: action, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestCollectIncrementAndRestart(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.src.list = []frpsapi.ProxyStats{ps("dad.ssh", "tcp", "online", 100, 200, 10150)}
	e.col.RunOnce(ctx)
	e.src.list = []frpsapi.ProxyStats{ps("dad.ssh", "tcp", "online", 150, 260, 10150)}
	e.col.RunOnce(ctx)
	if got := e.total(t, "dad", "2026-12-06", "2026-12-06"); got != 410 {
		t.Fatalf("累计 %d，期望 410", got)
	}
	// frps 重启：计数归零后从 20 开始，不丢失、不重复
	e.src.list = []frpsapi.ProxyStats{ps("dad.ssh", "tcp", "online", 10, 10, 10150)}
	e.col.RunOnce(ctx)
	if got := e.total(t, "dad", "2026-12-06", "2026-12-06"); got != 430 {
		t.Fatalf("重启后累计 %d，期望 430", got)
	}
	// frps 不可达：跳过本轮，不影响已有数据
	e.src.err = errors.New("down")
	e.col.RunOnce(ctx)
	e.src.err = nil
	if got := e.total(t, "dad", "2026-12-06", "2026-12-06"); got != 430 {
		t.Fatalf("frps 不可达后累计 %d", got)
	}
	// 跨天（frp-auth 先跨天，frps 计数未归零）：增量记到新的一天，总量不重复
	e.now = time.Date(2026, 12, 7, 0, 0, 30, 0, sh)
	e.src.list = []frpsapi.ProxyStats{ps("dad.ssh", "tcp", "online", 15, 15, 10150)}
	e.col.RunOnce(ctx)
	if d6, d7 := e.total(t, "dad", "2026-12-06", "2026-12-06"), e.total(t, "dad", "2026-12-07", "2026-12-07"); d6 != 430 || d7 != 10 {
		t.Fatalf("跨天后 6 日 %d、7 日 %d，期望 430、10", d6, d7)
	}
}

func TestCollectUnknownOwner(t *testing.T) {
	e := setup(t)
	e.src.list = []frpsapi.ProxyStats{ps("ghost.ssh", "tcp", "online", 100, 100, 0)}
	e.col.RunOnce(context.Background())
	m, _ := e.st.MonthTrafficByUser("2026-12-01", "2026-12-31")
	if len(m) != 0 {
		t.Fatalf("不存在的用户不应记流量: %v", m)
	}
	// 游标已推进：之后同名用户出现时不会把历史读数算进去
	e.src.list = []frpsapi.ProxyStats{ps("ghost.ssh", "tcp", "online", 110, 100, 0)}
	if _, err := e.st.CreateUser(&model.User{Username: "ghost", TokenEnc: []byte{1}, TokenHash: "h", Status: "active",
		PortMin: 12000, PortMax: 12099, MaxProxies: 1, AllowedTypes: []string{"tcp"}}, nil); err != nil {
		t.Fatal(err)
	}
	e.reload(t)
	e.col.RunOnce(context.Background())
	m, _ = e.st.MonthTrafficByUser("2026-12-01", "2026-12-31")
	for _, v := range m {
		if v != 10 {
			t.Fatalf("只应记新增的 10 字节: %v", m)
		}
	}
}

func TestQuotaExceededAndNextMonth(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	e.src.list = []frpsapi.ProxyStats{ps("mom.ssh", "tcp", "online", 600, 500, 10050)}
	e.col.RunOnce(ctx)
	mom := e.cache.Get("mom")
	if !mom.OverQuota {
		t.Fatal("用量 1100 ≥ 配额 1000，应超出")
	}
	if err := policy.CheckLogin("mom", mom, true, e.now); err == nil || err.Error() != policy.ReasonOverQuota {
		t.Fatalf("超配额后登录应被拒: %v", err)
	}
	if err := policy.CheckVisitor(mom, "1.2.3.4:5", e.now); err == nil {
		t.Fatal("超配额后新访问连接应被拒")
	}
	e.col.RunOnce(ctx)
	if n := e.auditCount(t, "quota_exceeded"); n != 1 {
		t.Fatalf("quota_exceeded 每月只写一次，实际 %d", n)
	}
	// 次月 1 日 0 点后：本月用量归零，自动恢复（frps 不可达也能恢复）
	e.now = time.Date(2027, 1, 1, 0, 0, 30, 0, sh)
	e.src.err = errors.New("down")
	e.col.RunOnce(ctx)
	if e.cache.Get("mom").OverQuota {
		t.Fatal("次月应自动恢复")
	}
	// 次月再次超出时重新写审计
	e.src.err = nil
	e.src.list = []frpsapi.ProxyStats{ps("mom.ssh", "tcp", "online", 2000, 0, 10050)}
	e.col.RunOnce(ctx)
	if !e.cache.Get("mom").OverQuota || e.auditCount(t, "quota_exceeded") != 2 {
		t.Fatal("次月再次超出应重新记录")
	}
}

func TestSyncOnline(t *testing.T) {
	e := setup(t)
	e.st.UpsertProxyOnline(model.Proxy{UserID: e.ids["dad"], Name: "dad.gone", Type: "tcp"}, e.now.Add(-time.Hour))
	e.st.UpsertProxyOnline(model.Proxy{UserID: e.ids["dad"], Name: "dad.new", Type: "tcp"}, e.now.Add(-time.Second))
	e.st.UpsertProxyOnline(model.Proxy{UserID: e.ids["dad"], Name: "dad.ssh", Type: "tcp"}, e.now.Add(-time.Hour))
	e.st.SetProxyOffline("dad.ssh", e.now.Add(-time.Hour)) // 例如 frp-auth 重启后被置为离线
	e.src.list = []frpsapi.ProxyStats{
		ps("dad.ssh", "tcp", "online", 0, 0, 10150),
		ps("dad.old", "tcp", "offline", 0, 0, 10151),
		ps("dad.web", "http", "online", 0, 0, 0),
	}
	e.col.RunOnce(context.Background())
	list, _ := e.st.ListProxies(0)
	got := map[string]bool{}
	for _, p := range list {
		got[p.Name] = p.Online
	}
	if !got["dad.ssh"] || got["dad.gone"] || !got["dad.new"] {
		t.Fatalf("在线状态校准错误: %v", got)
	}
	if e.cache.OnlineCount("dad") != 2 {
		t.Fatalf("缓存在线数应为 2（ssh、web），实际 %d", e.cache.OnlineCount("dad"))
	}
}

func TestMaintenance(t *testing.T) {
	e := setup(t)
	exp := e.now.Add(-time.Minute)
	u, _ := e.st.GetUser(e.ids["dad"])
	u.ExpireAt = &exp
	if err := e.st.UpdateUser(u); err != nil {
		t.Fatal(err)
	}
	e.reload(t)
	m := &Maintenance{Store: e.st, Cache: e.cache, Loc: sh, Now: func() time.Time { return e.now }}
	m.CheckExpired()
	m.CheckExpired()
	if n := e.auditCount(t, "user_expired"); n != 1 {
		t.Fatalf("到期审计应只写一次，实际 %d", n)
	}

	old := e.now.Add(-100 * 24 * time.Hour)
	e.st.InsertAudit(model.AuditLog{Time: old, Actor: "x", Action: "old"})
	e.st.ApplyTraffic("2024-01-01", []store.TrafficSample{{ProxyName: "dad.a", UserID: e.ids["dad"], In: 5}})
	e.st.ApplyTraffic("2026-12-01", []store.TrafficSample{{ProxyName: "dad.b", UserID: e.ids["dad"], In: 7}})

	e.now = time.Date(2026, 12, 6, 2, 59, 0, 0, sh)
	if ran, _ := m.PurgeIfDue(); ran {
		t.Fatal("03:00 前不应清理")
	}
	e.now = time.Date(2026, 12, 6, 3, 0, 0, 0, sh)
	if ran, err := m.PurgeIfDue(); !ran || err != nil {
		t.Fatalf("03:00 应清理: %v", err)
	}
	if ran, _ := m.PurgeIfDue(); ran {
		t.Fatal("同一天只清理一次")
	}
	if e.auditCount(t, "old") != 0 || e.auditCount(t, "user_expired") != 1 {
		t.Fatal("应只删除 90 天前的审计")
	}
	if got := e.total(t, "dad", "2000-01-01", "2099-01-01"); got != 7 {
		t.Fatalf("应只删除 2 年前的流量，剩余 %d", got)
	}
}

func TestQueryTraffic(t *testing.T) {
	e := setup(t)
	id := e.ids["dad"]
	e.st.ApplyTraffic("2026-11-30", []store.TrafficSample{{ProxyName: "dad.a", UserID: id, In: 1, Out: 2}})
	e.st.ApplyTraffic("2026-12-01", []store.TrafficSample{{ProxyName: "dad.a", UserID: id, In: 11, Out: 12}, {ProxyName: "dad.b", UserID: id, In: 5}})
	rows, _ := e.st.QueryTraffic(store.TrafficQuery{UserID: id, From: "2026-11-01", To: "2026-12-31"})
	if len(rows) != 2 || rows[1].Period != "2026-12-01" || rows[1].BytesIn != 15 || rows[1].BytesOut != 10 {
		t.Fatalf("按日汇总错误: %+v", rows)
	}
	rows, _ = e.st.QueryTraffic(store.TrafficQuery{UserID: id, From: "2026-11-01", To: "2026-12-31", Month: true, ByProxy: true})
	if len(rows) != 3 || rows[0].Period != "2026-11" || rows[1].ProxyName != "dad.a" || rows[1].BytesIn != 10 {
		t.Fatalf("按月按代理汇总错误: %+v", rows)
	}
	rows, _ = e.st.QueryTraffic(store.TrafficQuery{ProxyName: "dad.b", From: "2026-12-01", To: "2026-12-01"})
	if len(rows) != 1 || rows[0].BytesIn != 5 {
		t.Fatalf("按代理筛选错误: %+v", rows)
	}
}

func TestBackupIfDue(t *testing.T) {
	e := setup(t)
	dir := filepath.Join(t.TempDir(), "backup")
	m := &Maintenance{Store: e.st, Cache: e.cache, Loc: sh, BackupDir: dir, Now: func() time.Time { return e.now }}
	e.now = time.Date(2026, 12, 6, 3, 59, 0, 0, sh)
	if p, _ := m.BackupIfDue(); p != "" {
		t.Fatal("04:00 前不应备份")
	}
	for d := 0; d < 9; d++ {
		e.now = time.Date(2026, 12, 6+d, 4, 0, 30, 0, sh)
		p, err := m.BackupIfDue()
		if err != nil || p == "" {
			t.Fatalf("第 %d 天应备份: %v", d, err)
		}
		if again, _ := m.BackupIfDue(); again != "" {
			t.Fatal("同一天只备份一次")
		}
	}
	// 重启（新的 Maintenance）后当天已有备份，不重复
	m2 := &Maintenance{Store: e.st, Cache: e.cache, Loc: sh, BackupDir: dir, Now: func() time.Time { return e.now }}
	if p, _ := m2.BackupIfDue(); p != "" {
		t.Fatal("重启后当天已有备份，不应重复")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 7 {
		t.Fatalf("应只保留 7 份，实际 %d", len(entries))
	}
}
