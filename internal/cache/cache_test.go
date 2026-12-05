package cache

import (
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
	// 超配额标记在重载后保留
	c.SetOverQuota("mom", true)
	load(c)
	if !c.Get("mom").OverQuota {
		t.Fatal("重载后应保留超配额标记")
	}
	c.SetOverQuota("mom", false)
	if c.Get("mom").OverQuota {
		t.Fatal("应清除超配额标记")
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
	c.EvaluateNewProxy(policy.NewProxyInput{User: u, ProxyName: "mom.x", ProxyType: "tcp", RemotePort: 100, Now: time.Now()})
	c.SyncOnline(map[string]map[string]int{})
	if c.OnlineCount("mom") != 0 {
		t.Fatal("校准后应为 0")
	}
	if _, err := c.EvaluateNewProxy(policy.NewProxyInput{User: nil, Now: time.Now()}); err == nil {
		t.Fatal("用户不存在应拒绝")
	}
}

func TestRunRefresher(t *testing.T) {
	stop := make(chan struct{})
	calls := make(chan struct{}, 10)
	go RunRefresher(5*time.Millisecond, stop, func() error { calls <- struct{}{}; return nil })
	<-calls
	<-calls
	close(stop)
}
