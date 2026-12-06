package policy

import (
	"strings"
	"time"
)

// Cursor 是某个代理上次从 frps 读到的当日原始计数（SPEC 4.6）。
type Cursor struct {
	In, Out int64
	Valid   bool // false 表示还没有游标
}

// TrafficDelta 实现 SPEC 8.2 修正后的增量算法：
// 没有游标或任一方向读数变小（frps 跨天归零或重启归零）时，本次增量等于当前读数；否则为两次读数之差。
// 是否归零只看读数是否变小，日期不参与判断，因此 frps 与 frp-auth 时区不同时跨天不会重复计数。
func TrafficDelta(last Cursor, curIn, curOut int64) (dIn, dOut int64) {
	if curIn < 0 {
		curIn = 0
	}
	if curOut < 0 {
		curOut = 0
	}
	if !last.Valid || curIn < last.In || curOut < last.Out {
		return curIn, curOut
	}
	return curIn - last.In, curOut - last.Out
}

// MonthRange 返回 now 在 loc 时区所属月份的第一天与最后一天（YYYY-MM-DD）。
func MonthRange(now time.Time, loc *time.Location) (from, to string) {
	t := now.In(loc)
	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, loc)
	last := first.AddDate(0, 1, -1)
	return first.Format("2006-01-02"), last.Format("2006-01-02")
}

// IsOverQuota：配额为 0 表示不限；用量达到配额即视为超出。
func IsOverQuota(quota, used int64) bool {
	return quota > 0 && used >= quota
}

// ProxyOwner 按 SPEC 8.1 确定代理归属：优先用 Dashboard 的 user 字段，否则取代理名第一个 “.” 之前的部分。
func ProxyOwner(user, proxyName string) string {
	if user != "" {
		return user
	}
	if i := strings.IndexByte(proxyName, '.'); i > 0 {
		return proxyName[:i]
	}
	return ""
}

// HostOwnerKey 把访问的 Host 归类：落在 subdomainHost 之下返回 (前缀, true)，否则返回 (完整域名, false)。
// 端口和末尾的点会被去掉，大小写不敏感。前缀里还有点（多级子域名）时不属于任何用户，返回空前缀。
func HostOwnerKey(host, subdomainHost string) (key string, isSub bool) {
	h := NormalizeDomain(stripPort(host))
	sh := NormalizeDomain(subdomainHost)
	if sh != "" && strings.HasSuffix(h, "."+sh) {
		p := strings.TrimSuffix(h, "."+sh)
		if strings.Contains(p, ".") {
			return "", true
		}
		return p, true
	}
	return h, false
}

func stripPort(host string) string {
	if strings.HasPrefix(host, "[") {
		if i := strings.Index(host, "]"); i > 0 {
			return host[1:i]
		}
		return host
	}
	if i := strings.LastIndexByte(host, ':'); i >= 0 && strings.Count(host, ":") == 1 {
		return host[:i]
	}
	return host
}
