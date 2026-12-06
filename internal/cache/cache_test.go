package cache

import (
	"errors"
	"sync"
	"testing"
	"time"

	"frp-auth/internal/model"
	"frp-auth/internal/policy"
)

func load(c *Cache) {
	c.Load([]*model.User{
		{ID: 1, Username: "mom", Status: "active", PortMin: 100, PortMax: 104, MaxProxies: 10, AllowedTypes: []string{"tcp", "http"}},
		{ID: 2, Username: "bad", Status: "active", AllowedVisitorCIDRs: []string{"nonsense"}},
	}, []model.Domain{
		{UserID: 1, Kind: model.DomainSubdomain, Value: "Mom-NAS"},
		{UserID: 1, Kind: model.DomainCustom, Value: "photos.example.com."},
	})
}

func TestLoadAndGet(t *testing.T) {
	c := New()
	load(c)
	u := c.Get("mom")
	if u == nil || !u.Subdomains["mom-nas"] || !u.CustomDomains["photos.example.com"] || !u.AllowedTypes["http"] {
		t.Fatalf("状态不符: %+v", u)
	}
	if c.Get("ghost") != nil {
		t.Fatal("不存在的用户应返回 nil")
	}
	// 白名单损坏时 fail-closed
	if err := policy.CheckVisitor(c.Get("bad"), "1.2.3.4:5", time.Now()); err == nil {
		t.Fatal("白名单损坏时应拒绝访问")
	}
}

func TestUsageAndQuota(t *testing.T) {
	c := New()
	users := []*model.User{
		{ID: 1, Username: "mom", Status: "active", MonthlyQuotaBytes: 100},
		{ID: 2, Username: "dad", Status: "active"},
	}
	c.Load(users, nil)
	over := c.SetUsage(map[int64]int64{1: 100, 2: 1 << 40})
	if len(over) != 1 || over[0].Username != "mom" || !c.Get("mom").OverQuota || c.Get("dad").OverQuota {
		t.Fatalf("超配额计算错误: %v", over)
	}
	if again := c.SetUsage(map[int64]int64{1: 150}); len(again) != 0 {
		t.Fatal("已超出的用户不应再次报告")
	}
	// 重载后按用量与新配额重新计算：调高配额立即恢复
	users[0].MonthlyQuotaBytes = 1000
	c.Load(users, nil)
	if c.Get("mom").OverQuota {
		t.Fatal("调高配额后应立即恢复")
	}
	// 次月用量归零后恢复
	users[0].MonthlyQuotaBytes = 100
	c.Load(users, nil)
	if !c.Get("mom").OverQuota {
		t.Fatal("调低配额后应立即超出")
	}
	c.SetUsage(map[int64]int64{})
	if c.Get("mom").OverQuota || c.Usage(1) != 0 {
		t.Fatal("次月用量归零后应恢复")
	}
}

func TestDomainOwner(t *testing.T) {
	c := New()
	load(c)
	if u := c.OwnerOfSubdomain("mom-nas"); u == nil || u.Username != "mom" {
		t.Fatal("子域名应属于 mom")
	}
	if u := c.OwnerOfCustomDomain("photos.example.com"); u == nil || u.Username != "mom" {
		t.Fatal("自定义域名应属于 mom")
	}
	if c.OwnerOfSubdomain("nobody") != nil || c.OwnerOfCustomDomain("x.com") != nil {
		t.Fatal("未分配的域名应返回 nil")
	}
}

func TestEvaluateNewProxyConcurrent(t *testing.T) {
	c := New()
	load(c)
	u := c.Get("mom")
	var wg sync.WaitGroup
	ports := make(chan int, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			res, err := c.EvaluateNewProxy(policy.NewProxyInput{
				User: u, ProxyName: "mom.p" + string(rune('a'+i)), ProxyType: "tcp", RemotePort: 0, Now: time.Now(),
			})
			if err == nil {
				ports <- res.RemotePort
			}
		}(i)
	}
	wg.Wait()
	close(ports)
	seen := map[int]bool{}
	for p := range ports {
		if seen[p] {
			t.Fatalf("端口 %d 被重复分配", p)
		}
		seen[p] = true
	}
	if len(seen) != 5 {
		t.Fatalf("端口段 100-104 应恰好分配 5 个，实际 %d", len(seen))
	}
	if c.OnlineCount("mom") != 5 {
		t.Fatalf("在线数应为 5，实际 %d", c.OnlineCount("mom"))
	}
	c.CloseProxy("mom", "mom.not-exist")
	c.CloseProxy("ghost", "x")
	if c.OnlineCount("mom") != 5 {
		t.Fatal("关闭不存在的代理不应影响计数")
	}
	for i := 0; i < 10; i++ {
		c.CloseProxy("mom", "mom.p"+string(rune('a'+i)))
	}
	if c.OnlineCount("mom") != 0 {
		t.Fatal("全部关闭后在线数应为 0")
	}
	added := time.Now()
	c.EvaluateNewProxy(policy.NewProxyInput{User: u, ProxyName: "mom.x", ProxyType: "tcp", RemotePort: 100, Now: added})
	// 刚放行、frps 尚未登记的代理在宽限期内保留
	c.SyncOnline(map[string]map[string]int{}, added.Add(-time.Second))
	if c.OnlineCount("mom") != 1 {
		t.Fatal("宽限期内的代理应保留")
	}
	c.SyncOnline(map[string]map[string]int{"dad": {"dad.a": 200}}, added.Add(time.Second))
	if c.OnlineCount("mom") != 0 || c.OnlineCount("dad") != 1 {
		t.Fatal("校准后应以 Dashboard 为准")
	}
	if u, p := c.OnlineUsers(); u != 1 || p != 1 {
		t.Fatalf("在线用户/代理数 %d/%d", u, p)
	}
	if _, err := c.EvaluateNewProxy(policy.NewProxyInput{User: nil, Now: time.Now()}); err == nil {
		t.Fatal("用户不存在应拒绝")
	}
}

func TestRunRefresher(t *testing.T) {
	stop := make(chan struct{})
	calls := make(chan struct{}, 10)
	// 兜底周期触发
	go RunRefresher(5*time.Millisecond, time.Millisecond, stop, nil, func() error { calls <- struct{}{}; return nil })
	<-calls
	<-calls
	close(stop)

	// 外部修改触发：兜底周期很长，只靠 changed()
	stop2 := make(chan struct{})
	calls2 := make(chan struct{}, 10)
	var mu sync.Mutex
	flag := false
	go RunRefresher(time.Hour, time.Millisecond, stop2, func() bool {
		mu.Lock()
		defer mu.Unlock()
		v := flag
		flag = false
		return v
	}, func() error { calls2 <- struct{}{}; return errors.New("模拟失败") })
	select {
	case <-calls2:
		t.Fatal("没有变化时不应刷新")
	case <-time.After(20 * time.Millisecond):
	}
	mu.Lock()
	flag = true
	mu.Unlock()
	select {
	case <-calls2:
	case <-time.After(time.Second):
		t.Fatal("发现变化后应立即刷新")
	}
	close(stop2)
}
