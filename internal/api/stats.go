package api

import (
	"net/http"
	"sort"
	"strconv"
	"time"

	"frp-auth/internal/store"
)

const dateFmt = "2006-01-02"

type dailyJSON struct {
	Date     string `json:"date"`
	BytesIn  int64  `json:"bytes_in"`
	BytesOut int64  `json:"bytes_out"`
}

type topUserJSON struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Bytes       int64  `json:"bytes"`
	QuotaBytes  int64  `json:"quota_bytes"`
}

// fillDays 把按日汇总的结果补全为 [from, to] 的每一天（没有流量的日子为 0）。
func fillDays(rows []store.TrafficRow, from, to time.Time) []dailyJSON {
	by := map[string]store.TrafficRow{}
	for _, r := range rows {
		by[r.Period] = r
	}
	out := []dailyJSON{}
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		k := d.Format(dateFmt)
		out = append(out, dailyJSON{Date: k, BytesIn: by[k].BytesIn, BytesOut: by[k].BytesOut})
	}
	return out
}

// handleSummary：GET /api/dashboard/summary，概览页所需的全部数据。
func (s *Server) handleSummary(w http.ResponseWriter, r *http.Request) {
	users, err := s.Store.ListUsers()
	if err != nil {
		s.internalError(w, err)
		return
	}
	month, err := s.monthTraffic()
	if err != nil {
		s.internalError(w, err)
		return
	}
	now := s.Now().In(s.Cfg.Location)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.Cfg.Location)
	weekStart := today.AddDate(0, 0, -6)
	rows, err := s.Store.QueryTraffic(store.TrafficQuery{From: weekStart.Format(dateFmt), To: today.Format(dateFmt)})
	if err != nil {
		s.internalError(w, err)
		return
	}
	daily := fillDays(rows, weekStart, today)
	last := daily[len(daily)-1]

	var monthTotal int64
	active, expired, overQuota := 0, 0, 0
	top := []topUserJSON{}
	for _, u := range users {
		j := s.toUserJSON(u, month)
		monthTotal += month[u.ID]
		switch {
		case u.Status != "active":
		case j.Expired:
			expired++
		default:
			active++
		}
		if j.OverQuota {
			overQuota++
		}
		if month[u.ID] > 0 {
			top = append(top, topUserJSON{ID: u.ID, Username: u.Username, DisplayName: u.DisplayName,
				Bytes: month[u.ID], QuotaBytes: u.MonthlyQuotaBytes})
		}
	}
	sort.Slice(top, func(i, j int) bool { return top[i].Bytes > top[j].Bytes })
	if len(top) > 10 {
		top = top[:10]
	}
	onlineUsers, onlineProxies := 0, 0
	if s.Cache != nil {
		onlineUsers, onlineProxies = s.Cache.OnlineUsers()
	}
	ok(w, map[string]any{
		"users_total":     len(users),
		"users_active":    active,
		"users_expired":   expired,
		"users_disabled":  len(users) - active - expired,
		"users_overquota": overQuota,
		"online_users":    onlineUsers,
		"online_proxies":  onlineProxies,
		"today_bytes":     last.BytesIn + last.BytesOut,
		"month_bytes":     monthTotal,
		"daily":           daily,
		"top_users":       top,
		"timezone":        s.Cfg.Timezone,
	})
}

// handleTraffic：GET /api/traffic?user_id=&proxy_name=&from=&to=&group=day|month&by=proxy
// 日期为配置时区的 YYYY-MM-DD，默认最近 30 天；按日最多查 366 天，按月最多 10 年。
func (s *Server) handleTraffic(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	now := s.Now().In(s.Cfg.Location)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.Cfg.Location)
	month := q.Get("group") == "month"
	if g := q.Get("group"); g != "" && g != "day" && g != "month" {
		fail(w, http.StatusBadRequest, "group 只能是 day 或 month")
		return
	}
	to, from := today, today.AddDate(0, 0, -29)
	if month {
		from = time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, s.Cfg.Location).AddDate(0, -11, 0)
	}
	for name, dst := range map[string]*time.Time{"from": &from, "to": &to} {
		if v := q.Get(name); v != "" {
			t, err := time.ParseInLocation(dateFmt, v, s.Cfg.Location)
			if err != nil {
				fail(w, http.StatusBadRequest, name+" 应为 YYYY-MM-DD 日期")
				return
			}
			*dst = t
		}
	}
	if from.After(to) {
		fail(w, http.StatusBadRequest, "from 不能晚于 to")
		return
	}
	maxSpan := 366 * 24 * time.Hour
	if month {
		maxSpan = 10 * 366 * 24 * time.Hour
	}
	if to.Sub(from) > maxSpan {
		fail(w, http.StatusBadRequest, "查询范围过大")
		return
	}
	tq := store.TrafficQuery{From: from.Format(dateFmt), To: to.Format(dateFmt), Month: month,
		ByProxy: q.Get("by") == "proxy", ProxyName: q.Get("proxy_name")}
	if v := q.Get("user_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			fail(w, http.StatusBadRequest, "user_id 无效")
			return
		}
		tq.UserID = id
	}
	rows, err := s.Store.QueryTraffic(tq)
	if err != nil {
		s.internalError(w, err)
		return
	}
	var items any = rows
	if !month && !tq.ByProxy {
		items = fillDays(rows, from, to)
	}
	ok(w, map[string]any{"from": tq.From, "to": tq.To, "group": map[bool]string{true: "month", false: "day"}[month], "items": items})
}
