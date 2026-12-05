package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"frp-auth/internal/model"
)

// ---- admins ----

func scanAdmin(r scanner) (*model.Admin, error) {
	var a model.Admin
	var created, updated string
	if err := r.Scan(&a.ID, &a.Username, &a.PasswordHash, &a.MustChangePassword, &a.PwdVersion, &created, &updated); err != nil {
		return nil, err
	}
	a.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	a.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return &a, nil
}

const adminCols = `id, username, password_hash, must_change_password, pwd_version, created_at, updated_at`

func (s *Store) CountAdmins() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM admins`).Scan(&n)
	return n, err
}

// CreateFirstAdmin 仅在没有任何管理员时创建（事务内检查，防止并发设置）。
func (s *Store) CreateFirstAdmin(username, hash string) (*model.Admin, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM admins`).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		return nil, fmt.Errorf("管理员已存在: %w", ErrConflict)
	}
	now := fmtTime(time.Now())
	res, err := tx.Exec(`INSERT INTO admins (username, password_hash, must_change_password, pwd_version, created_at, updated_at)
		VALUES (?, ?, 0, 1, ?, ?)`, username, hash, now, now)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.GetAdmin(id)
}

func (s *Store) GetAdmin(id int64) (*model.Admin, error) {
	a, err := scanAdmin(s.db.QueryRow(`SELECT `+adminCols+` FROM admins WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

func (s *Store) GetAdminByName(name string) (*model.Admin, error) {
	a, err := scanAdmin(s.db.QueryRow(`SELECT `+adminCols+` FROM admins WHERE username = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// FirstAdmin 返回 id 最小的管理员。
func (s *Store) FirstAdmin() (*model.Admin, error) {
	a, err := scanAdmin(s.db.QueryRow(`SELECT ` + adminCols + ` FROM admins ORDER BY id LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return a, err
}

// SetAdminPassword 更新密码并使 pwd_version 加 1（旧会话全部失效）。
func (s *Store) SetAdminPassword(id int64, hash string, mustChange bool) error {
	return s.execOne(`UPDATE admins SET password_hash = ?, must_change_password = ?, pwd_version = pwd_version + 1, updated_at = ? WHERE id = ?`,
		hash, mustChange, fmtTime(time.Now()), id)
}

// ---- users：更新与删除 ----

// UpdateUser 更新除用户名、token 外的全部可编辑字段。
func (s *Store) UpdateUser(u *model.User) error {
	return s.execOne(`UPDATE users SET display_name = ?, status = ?, expire_at = ?, port_min = ?, port_max = ?,
		max_proxies = ?, allowed_types = ?, bandwidth_limit = ?, monthly_quota_bytes = ?, allowed_visitor_cidrs = ?,
		note = ?, updated_at = ? WHERE id = ?`,
		u.DisplayName, u.Status, fmtTimePtr(u.ExpireAt), u.PortMin, u.PortMax, u.MaxProxies,
		strings.Join(u.AllowedTypes, ","), u.BandwidthLimit, u.MonthlyQuotaBytes,
		strings.Join(u.AllowedVisitorCIDRs, ","), u.Note, fmtTime(time.Now()), u.ID)
}

// DeleteUser 删除用户，域名与安装链接级联删除，流量与审计记录保留。
func (s *Store) DeleteUser(id int64) error {
	return s.execOne(`DELETE FROM users WHERE id = ?`, id)
}

func (s *Store) GetDomain(userID, domainID int64) (*model.Domain, error) {
	var d model.Domain
	err := s.db.QueryRow(`SELECT id, user_id, kind, value FROM user_domains WHERE id = ? AND user_id = ?`, domainID, userID).
		Scan(&d.ID, &d.UserID, &d.Kind, &d.Value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &d, err
}

// DomainOwner 返回占用某域名的用户名（不存在时返回空串）。
func (s *Store) DomainOwner(value string) (string, error) {
	var name string
	err := s.db.QueryRow(`SELECT u.username FROM user_domains d JOIN users u ON u.id = d.user_id WHERE d.value = ?`, value).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// ---- 流量汇总（M3 写入数据，M2 先提供查询） ----

// MonthTrafficByUser 返回 [from, to] 日期范围内每个用户的入+出流量。日期格式 YYYY-MM-DD。
func (s *Store) MonthTrafficByUser(from, to string) (map[int64]int64, error) {
	rows, err := s.db.Query(`SELECT user_id, SUM(bytes_in + bytes_out) FROM traffic_daily WHERE date >= ? AND date <= ? GROUP BY user_id`, from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var id, n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// TrafficByProxyOn 返回某天每个代理的入+出流量。
func (s *Store) TrafficByProxyOn(date string) (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT proxy_name, SUM(bytes_in + bytes_out) FROM traffic_daily WHERE date = ? GROUP BY proxy_name`, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var name string
		var n int64
		if err := rows.Scan(&name, &n); err != nil {
			return nil, err
		}
		out[name] = n
	}
	return out, rows.Err()
}

// ---- 审计查询 ----

type AuditFilter struct {
	UserID   int64
	Action   string
	From, To *time.Time
	Offset   int
	Limit    int
}

// QueryAudit 按条件分页查询审计日志，返回记录与总数。
func (s *Store) QueryAudit(f AuditFilter) ([]model.AuditLog, int, error) {
	var conds []string
	var args []any
	if f.UserID > 0 {
		conds = append(conds, "user_id = ?")
		args = append(args, f.UserID)
	}
	if f.Action != "" {
		conds = append(conds, "action = ?")
		args = append(args, f.Action)
	}
	if f.From != nil {
		conds = append(conds, "time >= ?")
		args = append(args, fmtTime(*f.From))
	}
	if f.To != nil {
		conds = append(conds, "time <= ?")
		args = append(args, fmtTime(*f.To))
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM audit_logs`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := s.db.Query(`SELECT id, time, actor, user_id, action, detail, ip FROM audit_logs`+where+` ORDER BY id DESC LIMIT ? OFFSET ?`,
		append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []model.AuditLog
	for rows.Next() {
		var a model.AuditLog
		var ts string
		var uid sql.NullInt64
		if err := rows.Scan(&a.ID, &ts, &a.Actor, &uid, &a.Action, &a.Detail, &a.IP); err != nil {
			return nil, 0, err
		}
		a.Time, _ = time.Parse(time.RFC3339Nano, ts)
		if uid.Valid {
			v := uid.Int64
			a.UserID = &v
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}
