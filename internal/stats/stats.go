// Package stats 实现 SPEC 第 8 节：从 frps Dashboard 采集流量、校准在线状态、维护月配额，以及定时清理与到期检查。
package stats

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"frp-auth/internal/cache"
	"frp-auth/internal/frpsapi"
	"frp-auth/internal/model"
	"frp-auth/internal/policy"
	"frp-auth/internal/store"
)

// Source 是 frps Dashboard 的代理列表来源（测试中可替换）。
type Source interface {
	Proxies(ctx context.Context) ([]frpsapi.ProxyStats, error)
}

// Collector 负责流量采集与配额维护。
type Collector struct {
	Store *store.Store
	Cache *cache.Cache
	Frps  Source
	Loc   *time.Location
	Now   func() time.Time
	// Grace：插件放行后多久内即使 Dashboard 里还没有也视为在线，默认 30 秒
	Grace time.Duration

	frpsDown bool
}

func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// RunOnce 执行一轮：拉取 frps → 累加流量 → 校准在线状态 → 刷新本月用量与超配额标记。
// frps 不可达时跳过前三步，但仍按数据库刷新用量，保证月初自动恢复不依赖 frps。
func (c *Collector) RunOnce(ctx context.Context) {
	now := c.now()
	if err := c.collect(ctx, now); err != nil {
		if !c.frpsDown {
			slog.Warn("读取 frps 流量失败，跳过本轮采集", "err", err)
		}
		c.frpsDown = true
	} else if c.frpsDown {
		slog.Info("frps Dashboard 已恢复，继续采集流量")
		c.frpsDown = false
	}
	if err := c.UpdateUsage(now); err != nil {
		slog.Error("刷新本月流量用量失败", "err", err)
	}
}

func (c *Collector) collect(ctx context.Context, now time.Time) error {
	list, err := c.Frps.Proxies(ctx)
	if err != nil {
		return err
	}
	date := now.In(c.Loc).Format("2006-01-02")
	samples := make([]store.TrafficSample, 0, len(list))
	actual := map[string]map[string]int{}
	var onlineNames []string
	for _, p := range list {
		owner := policy.ProxyOwner(p.User, p.Name)
		var uid int64
		if u := c.Cache.Get(owner); u != nil {
			uid = u.ID
		}
		samples = append(samples, store.TrafficSample{ProxyName: p.Name, UserID: uid, In: p.TodayTrafficIn, Out: p.TodayTrafficOut})
		if strings.EqualFold(p.Status, "online") && owner != "" {
			port := 0
			if p.Type == "tcp" || p.Type == "udp" {
				port = p.Conf.RemotePort
			}
			if actual[owner] == nil {
				actual[owner] = map[string]int{}
			}
			actual[owner][p.Name] = port
			onlineNames = append(onlineNames, p.Name)
		}
	}
	if _, err := c.Store.ApplyTraffic(date, samples); err != nil {
		return err
	}
	grace := c.Grace
	if grace <= 0 {
		grace = 30 * time.Second
	}
	since := now.Add(-grace)
	c.Cache.SyncOnline(actual, since)
	return c.Store.SyncProxiesOnline(onlineNames, since, now)
}

// UpdateUsage 按 traffic_daily 重新计算每个用户的本月用量（SPEC 8.3 第 2 步），
// 超配额的用户每月写一次 quota_exceeded 审计。月初用量自然归零，超配额随之解除。
func (c *Collector) UpdateUsage(now time.Time) error {
	from, to := policy.MonthRange(now, c.Loc)
	usage, err := c.Store.MonthTrafficByUser(from, to)
	if err != nil {
		return err
	}
	c.Cache.SetUsage(usage)
	t := now.In(c.Loc)
	monthStart := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, c.Loc)
	for _, u := range c.Cache.Users() {
		if !u.OverQuota {
			continue
		}
		done, err := c.Store.HasAuditSince(u.ID, "quota_exceeded", monthStart)
		if err != nil {
			return err
		}
		if done {
			continue
		}
		slog.Warn("用户本月流量已超出配额，新连接与登录将被拒绝", "user", u.Username, "used", usage[u.ID], "quota", u.MonthlyQuota)
		id := u.ID
		if err := c.Store.InsertAudit(model.AuditLog{Time: now, Actor: "system", UserID: &id, Action: "quota_exceeded",
			Detail: detail(map[string]any{"user": u.Username, "used_bytes": usage[u.ID], "quota_bytes": u.MonthlyQuota, "month": from[:7]})}); err != nil {
			return err
		}
	}
	return nil
}

// Run 立即执行一轮，之后每 interval 执行一次，直到 stop 关闭。
func (c *Collector) Run(interval time.Duration, stop <-chan struct{}) {
	tick := func() {
		ctx, cancel := context.WithTimeout(context.Background(), interval)
		defer cancel()
		c.RunOnce(ctx)
	}
	tick()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			tick()
		}
	}
}

func detail(m map[string]any) string {
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}
