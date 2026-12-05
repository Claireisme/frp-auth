// Package cache 在内存中保存用户状态与在线代理，插件回调只读这里，不查数据库。
package cache

import (
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"time"

	"frp-auth/internal/model"
	"frp-auth/internal/policy"
)

type Cache struct {
	mu    sync.RWMutex
	users map[string]*policy.UserState // username → 状态（整体替换，读者拿到的指针不会被修改）

	// proxyMu 串行化 NewProxy 判断，保证端口分配和代理数统计不会并发冲突
	proxyMu sync.Mutex
	online  map[string]map[string]int // username → 完整代理名 → 远程端口
}

func New() *Cache {
	return &Cache{
		users:  map[string]*policy.UserState{},
		online: map[string]map[string]int{},
	}
}

// Load 用数据库中的用户与域名全量重建用户状态。超配额标记沿用旧值（由流量任务维护）。
func (c *Cache) Load(users []*model.User, domains []model.Domain) {
	byUser := map[int64][]model.Domain{}
	for _, d := range domains {
		byUser[d.UserID] = append(byUser[d.UserID], d)
	}
	next := make(map[string]*policy.UserState, len(users))
	c.mu.RLock()
	prev := c.users
	c.mu.RUnlock()
	for _, u := range users {
		st := BuildState(u, byUser[u.ID])
		if old, ok := prev[u.Username]; ok && old.ID == u.ID {
			st.OverQuota = old.OverQuota
		}
		next[u.Username] = st
	}
	c.mu.Lock()
	c.users = next
	c.mu.Unlock()
}

// BuildState 把数据库记录转换为策略使用的状态。
func BuildState(u *model.User, domains []model.Domain) *policy.UserState {
	st := &policy.UserState{
		ID: u.ID, Username: u.Username, TokenHash: u.TokenHash, Status: u.Status, ExpireAt: u.ExpireAt,
		PortMin: u.PortMin, PortMax: u.PortMax, MaxProxies: u.MaxProxies,
		AllowedTypes:   policy.NewSet(u.AllowedTypes),
		BandwidthLimit: u.BandwidthLimit,
		Subdomains:     map[string]bool{},
		CustomDomains:  map[string]bool{},
	}
	cidrs, err := policy.ParseCIDRs(u.AllowedVisitorCIDRs)
	if err != nil {
		// 白名单数据损坏时 fail-closed：放一个永不匹配的前缀，拒绝所有访问者
		slog.Error("用户访问者白名单解析失败，已拒绝全部访问", "user", u.Username, "err", err)
		cidrs = []netip.Prefix{{}}
	}
	st.VisitorCIDRs = cidrs
	for _, d := range domains {
		v := policy.NormalizeDomain(d.Value)
		if d.Kind == model.DomainSubdomain {
			st.Subdomains[v] = true
		} else {
			st.CustomDomains[v] = true
		}
	}
	return st
}

// Get 返回用户状态，不存在时返回 nil。
func (c *Cache) Get(username string) *policy.UserState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.users[username]
}

// SetOverQuota 由流量任务调用。
func (c *Cache) SetOverQuota(username string, over bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.users[username]; ok && old.OverQuota != over {
		cp := *old
		cp.OverQuota = over
		c.users[username] = &cp
	}
}

// EvaluateNewProxy 在锁内完成 NewProxy 判断；放行时把代理记入在线集合（同时起到端口预占作用）。
func (c *Cache) EvaluateNewProxy(in policy.NewProxyInput) (*policy.NewProxyResult, error) {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()
	if in.User == nil {
		return policy.CheckNewProxy(in) // 由策略返回 account not found
	}
	in.Online = c.online[in.User.Username]
	res, err := policy.CheckNewProxy(in)
	if err != nil {
		return nil, err
	}
	set := c.online[in.User.Username]
	if set == nil {
		set = map[string]int{}
		c.online[in.User.Username] = set
	}
	port := 0
	if t := strings.ToLower(in.ProxyType); t == "tcp" || t == "udp" {
		port = res.RemotePort
	}
	set[res.FullName] = port
	return res, nil
}

// CloseProxy 把代理移出在线集合。
func (c *Cache) CloseProxy(username, fullName string) {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()
	if set := c.online[username]; set != nil {
		delete(set, fullName)
		if len(set) == 0 {
			delete(c.online, username)
		}
	}
}

// SyncOnline 用 frps Dashboard 的实际在线列表整体校准（M3 流量任务调用）。
func (c *Cache) SyncOnline(actual map[string]map[string]int) {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()
	c.online = actual
}

// OnlineCount 返回用户当前在线代理数。
func (c *Cache) OnlineCount(username string) int {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()
	return len(c.online[username])
}

// RunRefresher 每 check 检查一次 changed()，发现外部修改时立即 reload；
// 无论是否有变化，每隔 interval 也全量 reload 一次作为兜底。直到 stop 关闭。
func RunRefresher(interval, check time.Duration, stop <-chan struct{}, changed func() bool, reload func() error) {
	t := time.NewTicker(check)
	defer t.Stop()
	last := time.Now()
	for {
		select {
		case <-stop:
			return
		case now := <-t.C:
			if now.Sub(last) < interval && (changed == nil || !changed()) {
				continue
			}
			last = now
			if err := reload(); err != nil {
				slog.Warn("刷新用户缓存失败，继续使用旧缓存", "err", err)
			}
		}
	}
}
