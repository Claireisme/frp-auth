package policy

import (
	"testing"
	"time"
)

func TestTrafficDelta(t *testing.T) {
	cases := []struct {
		name          string
		last          Cursor
		in, out       int64
		wantIn, wantO int64
	}{
		{"没有游标", Cursor{}, 100, 50, 100, 50},
		{"正常增长", Cursor{In: 100, Out: 50, Valid: true}, 150, 80, 50, 30},
		{"没有变化", Cursor{In: 100, Out: 50, Valid: true}, 100, 50, 0, 0},
		{"frps 重启归零", Cursor{In: 1000, Out: 900, Valid: true}, 10, 5, 10, 5},
		{"只有一个方向变小也视为归零", Cursor{In: 1000, Out: 900, Valid: true}, 2000, 5, 2000, 5},
		{"归零后恰好为 0", Cursor{In: 1000, Out: 900, Valid: true}, 0, 0, 0, 0},
		{"负数读数按 0 处理", Cursor{In: 10, Out: 10, Valid: true}, -1, -1, 0, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gi, go_ := TrafficDelta(c.last, c.in, c.out)
			if gi != c.wantIn || go_ != c.wantO {
				t.Fatalf("得到 (%d,%d)，期望 (%d,%d)", gi, go_, c.wantIn, c.wantO)
			}
		})
	}
}

// 模拟 frps 用 UTC、frp-auth 用上海时区：frp-auth 先跨天，frps 8 小时后才归零。
// 整个过程中累计值必须等于 frps 实际产生的流量，不能重复计数。
func TestTrafficDeltaTimezoneMismatch(t *testing.T) {
	type reading struct{ in, out int64 } // frps 的 todayTraffic 读数
	seq := []reading{
		{100, 10}, // 上海 23:59，frps(UTC) 15:59
		{150, 20}, // 上海 00:01（frp-auth 已跨天），frps 仍是同一天，计数未归零
		{300, 40}, // 上海 07:59
		{5, 1},    // 上海 08:00，frps(UTC) 跨天归零
		{25, 3},
	}
	var cur Cursor
	var totalIn, totalOut int64
	for _, r := range seq {
		di, do := TrafficDelta(cur, r.in, r.out)
		totalIn += di
		totalOut += do
		cur = Cursor{In: r.in, Out: r.out, Valid: true}
	}
	// frps 实际产生：归零前 300/40，归零后 25/3
	if totalIn != 325 || totalOut != 43 {
		t.Fatalf("累计 (%d,%d)，期望 (325,43)", totalIn, totalOut)
	}
}

// frps 重启：重启前读数 1000，重启后从 0 开始，当天统计既不丢失也不重复。
func TestTrafficDeltaRestart(t *testing.T) {
	var cur Cursor
	var total int64
	for _, r := range []int64{400, 1000, 1000, 30, 200} {
		d, _ := TrafficDelta(cur, r, 0)
		total += d
		cur = Cursor{In: r, Valid: true}
	}
	if total != 1200 {
		t.Fatalf("累计 %d，期望 1200", total)
	}
}

func TestMonthRange(t *testing.T) {
	sh, _ := time.LoadLocation("Asia/Shanghai")
	cases := []struct {
		now      time.Time
		from, to string
	}{
		{time.Date(2026, 12, 6, 0, 0, 0, 0, sh), "2026-12-01", "2026-12-31"},
		// UTC 11 月 30 日 16:00 = 上海 12 月 1 日 0 点
		{time.Date(2026, 11, 30, 16, 0, 0, 0, time.UTC), "2026-12-01", "2026-12-31"},
		{time.Date(2026, 11, 30, 15, 59, 59, 0, time.UTC), "2026-11-01", "2026-11-30"},
		{time.Date(2028, 2, 10, 0, 0, 0, 0, sh), "2028-02-01", "2028-02-29"},
	}
	for _, c := range cases {
		f, to := MonthRange(c.now, sh)
		if f != c.from || to != c.to {
			t.Fatalf("%v: 得到 %s~%s，期望 %s~%s", c.now, f, to, c.from, c.to)
		}
	}
}

func TestIsOverQuota(t *testing.T) {
	cases := []struct {
		quota, used int64
		want        bool
	}{
		{0, 1 << 40, false},
		{100, 99, false},
		{100, 100, true},
		{100, 101, true},
	}
	for _, c := range cases {
		if got := IsOverQuota(c.quota, c.used); got != c.want {
			t.Fatalf("IsOverQuota(%d,%d)=%v", c.quota, c.used, got)
		}
	}
}

func TestProxyOwner(t *testing.T) {
	cases := []struct{ user, name, want string }{
		{"mom", "mom.ssh", "mom"},
		{"", "dad.web", "dad"},
		{"", "noprefix", ""},
		{"", ".x", ""},
	}
	for _, c := range cases {
		if got := ProxyOwner(c.user, c.name); got != c.want {
			t.Fatalf("ProxyOwner(%q,%q)=%q", c.user, c.name, got)
		}
	}
}

func TestHostOwnerKey(t *testing.T) {
	cases := []struct {
		host  string
		key   string
		isSub bool
	}{
		{"mom-nas.home.example.com", "mom-nas", true},
		{"MOM-NAS.Home.Example.com:443", "mom-nas", true},
		{"mom-nas.home.example.com.", "mom-nas", true},
		{"a.b.home.example.com", "", true},
		{"photos.example.com", "photos.example.com", false},
		{"photos.example.com:8443", "photos.example.com", false},
		{"[::1]:80", "::1", false},
		{"home.example.com", "home.example.com", false},
	}
	for _, c := range cases {
		k, s := HostOwnerKey(c.host, "home.example.com")
		if k != c.key || s != c.isSub {
			t.Fatalf("HostOwnerKey(%q)=(%q,%v)，期望 (%q,%v)", c.host, k, s, c.key, c.isSub)
		}
	}
}
