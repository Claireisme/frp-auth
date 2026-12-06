package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"frp-auth/internal/policy"
)

// TrafficSample 是一次从 frps 读到的某个代理的当日原始计数。UserID 为 0 表示找不到所属用户。
type TrafficSample struct {
	ProxyName string
	UserID    int64
	In, Out   int64
}

// ApplyTraffic 在一个事务中按增量算法（SPEC 8.2）累加 traffic_daily 并更新游标。
// date 是按配置时区确定的“今天”，只决定增量记到哪一天。返回本轮写入的总增量。
func (s *Store) ApplyTraffic(date string, samples []TrafficSample) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var total int64
	for _, sm := range samples {
		var last policy.Cursor
		err := tx.QueryRow(`SELECT last_in, last_out FROM traffic_cursor WHERE proxy_name = ?`, sm.ProxyName).Scan(&last.In, &last.Out)
		switch {
		case err == nil:
			last.Valid = true
		case errors.Is(err, sql.ErrNoRows):
		default:
			return 0, err
		}
		dIn, dOut := policy.TrafficDelta(last, sm.In, sm.Out)
		// 找不到所属用户（例如用户已删除）时只推进游标，不记流量，避免之后归属到复用同名的新用户
		if (dIn > 0 || dOut > 0) && sm.UserID > 0 {
			if _, err := tx.Exec(`INSERT INTO traffic_daily (proxy_name, date, user_id, bytes_in, bytes_out) VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(proxy_name, date, user_id) DO UPDATE SET bytes_in = bytes_in + excluded.bytes_in, bytes_out = bytes_out + excluded.bytes_out`,
				sm.ProxyName, date, sm.UserID, dIn, dOut); err != nil {
				return 0, err
			}
			total += dIn + dOut
		}
		if _, err := tx.Exec(`INSERT INTO traffic_cursor (proxy_name, last_in, last_out, last_date) VALUES (?, ?, ?, ?)
			ON CONFLICT(proxy_name) DO UPDATE SET last_in = excluded.last_in, last_out = excluded.last_out, last_date = excluded.last_date`,
			sm.ProxyName, max(sm.In, 0), max(sm.Out, 0), date); err != nil {
			return 0, err
		}
	}
	return total, tx.Commit()
}

// SyncProxiesOnline 用 Dashboard 的在线列表校准 proxies.online（SPEC 8.3）。
// 在 since 之后才上线的代理不会被置为离线：插件放行后 frps 可能还没把它登记到 Dashboard。
func (s *Store) SyncProxiesOnline(online []string, since, now time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	set := make(map[string]bool, len(online))
	for _, n := range online {
		set[n] = true
	}
	rows, err := tx.Query(`SELECT name, online, COALESCE(last_start_at, '') FROM proxies`)
	if err != nil {
		return err
	}
	type row struct {
		name   string
		online bool
		start  string
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.name, &r.online, &r.start); err != nil {
			rows.Close()
			return err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	cut := fmtTime(since)
	for _, r := range all {
		switch {
		case set[r.name] && !r.online:
			_, err = tx.Exec(`UPDATE proxies SET online = 1 WHERE name = ?`, r.name)
		case !set[r.name] && r.online && r.start < cut:
			_, err = tx.Exec(`UPDATE proxies SET online = 0, last_close_at = ? WHERE name = ?`, fmtTime(now), r.name)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// HasAuditSince 判断某用户在 since 之后是否已有某类审计记录（用于“每月只写一次”）。
func (s *Store) HasAuditSince(userID int64, action string, since time.Time) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE user_id = ? AND action = ? AND time >= ?`,
		userID, action, fmtTime(since)).Scan(&n)
	return n > 0, err
}

// Purge 删除过期数据：auditBefore 之前的审计日志、trafficBefore（YYYY-MM-DD）之前的每日流量、
// linksBefore 之前过期的安装链接，以及不再出现在 traffic_daily 且长期未更新的游标。
func (s *Store) Purge(auditBefore time.Time, trafficBefore string, linksBefore time.Time) (audit, traffic int64, err error) {
	r, err := s.db.Exec(`DELETE FROM audit_logs WHERE time < ?`, fmtTime(auditBefore))
	if err != nil {
		return
	}
	audit, _ = r.RowsAffected()
	r, err = s.db.Exec(`DELETE FROM traffic_daily WHERE date < ?`, trafficBefore)
	if err != nil {
		return
	}
	traffic, _ = r.RowsAffected()
	if _, err = s.db.Exec(`DELETE FROM traffic_cursor WHERE last_date < ?`, trafficBefore); err != nil {
		return
	}
	_, err = s.db.Exec(`DELETE FROM install_links WHERE expire_at < ?`, fmtTime(linksBefore))
	return
}

// TrafficQuery 是 /api/traffic 的查询条件。日期均为 YYYY-MM-DD，闭区间。
type TrafficQuery struct {
	UserID    int64
	ProxyName string
	From, To  string
	Month     bool // 按月汇总，否则按日
	ByProxy   bool // 结果按代理拆分
}

type TrafficRow struct {
	Period    string `json:"period"`
	ProxyName string `json:"proxy_name,omitempty"`
	BytesIn   int64  `json:"bytes_in"`
	BytesOut  int64  `json:"bytes_out"`
}

// QueryTraffic 按条件汇总流量，按时间升序。
func (s *Store) QueryTraffic(q TrafficQuery) ([]TrafficRow, error) {
	period := "date"
	if q.Month {
		period = "substr(date, 1, 7)"
	}
	conds := []string{"date >= ?", "date <= ?"}
	args := []any{q.From, q.To}
	if q.UserID > 0 {
		conds = append(conds, "user_id = ?")
		args = append(args, q.UserID)
	}
	if q.ProxyName != "" {
		conds = append(conds, "proxy_name = ?")
		args = append(args, q.ProxyName)
	}
	sel, group := period+", ''", period
	if q.ByProxy {
		sel, group = period+", proxy_name", period+", proxy_name"
	}
	rows, err := s.db.Query(`SELECT `+sel+`, SUM(bytes_in), SUM(bytes_out) FROM traffic_daily WHERE `+
		strings.Join(conds, " AND ")+` GROUP BY `+group+` ORDER BY 1, 2`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrafficRow{}
	for rows.Next() {
		var r TrafficRow
		if err := rows.Scan(&r.Period, &r.ProxyName, &r.BytesIn, &r.BytesOut); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
