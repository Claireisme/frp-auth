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
	usage map[int64]int64              // user_id → 本月用量（入+出），由流量任务维护
	// 域名 → 用户名，供 Caddy /caddy/ask 与 /caddy/auth 按 Host 查找所属用户
	subOwner    map[string]string
	customOwner map[string]string

	// proxyMu 串行化 NewProxy 判断，保证端口分配和代理数统计不会并发冲突
	proxyMu sync.Mutex
	online  map[string]map[string]int // username → 完整代理名 → 远程端口
	addedAt map[string]time.Time      // 完整代理名 → 插件放行时间，校准时给 frps 登记留出时间
}

func New() *Cache {
	return &Cache{
		users:       map[string]*policy.UserState{},
		usage:       map[int64]int64{},
		subOwner:    map[string]string{},
		customOwner: map[string]string{},
		online:      map[string]map[string]int{},
		addedAt:     map[string]time.Time{},
	}
}

// Load 用数据库中的用户与域名全量重建用户状态。超配额标记按最近一次的本月用量与当前配额重新计算，
// 因此调整配额后立即生效。
func (c *Cache) Load(users []*model.User, domains []model.Domain) {
	byUser := map[int64][]model.Domain{}
	for _, d := range domains {
		byUser[d.UserID] = append(byUser[d.UserID], d)
	}
	next := make(map[string]*policy.UserState, len(users))
	sub, custom := map[string]string{}, map[string]string{}
	c.mu.RLock()
	usage := c.usage
	c.mu.RUnlock()
	for _, u := range users {
		st := BuildState(u, byUser[u.ID])
		st.OverQuota = policy.IsOverQuota(st.MonthlyQuota, usage[u.ID])
		next[u.Username] = st
		for d := range st.Subdomains {
			sub[d] = u.Username
		}
		for d := range st.CustomDomains {
			custom[d] = u.Username
		}
	}
	c.mu.Lock()
	c.users, c.subOwner, c.customOwner = next, sub, custom
	c.mu.Unlock()
}

// BuildState 把数据库记录转换为策略使用的状态。
func BuildState(u *model.User, domains []model.Domain) *policy.UserState {
	st := &policy.UserState{
		ID: u.ID, Username: u.Username, TokenHash: u.TokenHash, Status: u.Status, ExpireAt: u.ExpireAt,
		PortMin: u.PortMin, PortMax: u.PortMax, MaxProxies: u.MaxProxies,
		AllowedTypes:   policy.NewSet(u.AllowedTypes),
		BandwidthLimit: u.BandwidthLimit,
		MonthlyQuota:   u.MonthlyQuotaBytes,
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

// SetUsage 由流量任务调用：替换各用户本月用量并重新计算超配额标记，返回由未超出变为超出的用户。
func (c *Cache) SetUsage(usage map[int64]int64) (newlyOver []*policy.UserState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.usage = usage
	next := make(map[string]*policy.UserState, len(c.users))
	for name, old := range c.users {
		over := policy.IsOverQuota(old.MonthlyQuota, usage[old.ID])
		if over == old.OverQuota {
			next[name] = old
			continue
		}
		cp := *old
		cp.OverQuota = over
		next[name] = &cp
		if over {
			newlyOver = append(newlyOver, &cp)
		}
	}
	c.users = next
	return newlyOver
}

// Usage 返回某用户最近一次统计的本月用量。
func (c *Cache) Usage(userID int64) int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.usage[userID]
}

// OwnerOfSubdomain 返回分配了该子域名前缀的用户，没有时返回 nil。
func (c *Cache) OwnerOfSubdomain(prefix string) *policy.UserState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if n, ok := c.subOwner[prefix]; ok {
		return c.users[n]
	}
	return nil
}

// OwnerOfCustomDomain 返回分配了该自定义域名的用户，没有时返回 nil。
func (c *Cache) OwnerOfCustomDomain(domain string) *policy.UserState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if n, ok := c.customOwner[domain]; ok {
		return c.users[n]
	}
	return nil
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
	c.addedAt[res.FullName] = in.Now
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
	delete(c.addedAt, fullName)
}

// SyncOnline 用 frps Dashboard 的实际在线列表整体校准（SPEC 5.8、8.3）。
// since 之后才放行的代理即使不在列表中也保留：插件放行到 frps 登记之间有短暂间隔，
// 若此时移除会让端口被重复分配。
func (c *Cache) SyncOnline(actual map[string]map[string]int, since time.Time) {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()
	for user, set := range c.online {
		for name, port := range set {
			if t, ok := c.addedAt[name]; ok && !t.Before(since) {
				if actual[user] == nil {
					actual[user] = map[string]int{}
				}
				if _, exists := actual[user][name]; !exists {
					actual[user][name] = port
				}
			}
		}
	}
	added := map[string]time.Time{}
	for _, set := range actual {
		for name := range set {
			if t, ok := c.addedAt[name]; ok {
				added[name] = t
			}
		}
	}
	c.online, c.addedAt = actual, added
}

// OnlineUsers 返回当前有在线代理的用户数与在线代理总数。
func (c *Cache) OnlineUsers() (users, proxies int) {
	c.proxyMu.Lock()
	defer c.proxyMu.Unlock()
	for _, set := range c.online {
		if len(set) > 0 {
			users++
			proxies += len(set)
		}
	}
	return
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

// Users 返回全部用户状态的快照。
func (c *Cache) Users() []*policy.UserState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]*policy.UserState, 0, len(c.users))
	for _, u := range c.users {
		out = append(out, u)
	}
	return out
}
