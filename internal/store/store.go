// Package store 封装 SQLite 访问。所有 SQL 都使用参数化查询。
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"frp-auth/internal/model"
)

// ErrNotFound 表示记录不存在。
var ErrNotFound = errors.New("记录不存在")

// ErrConflict 表示唯一约束冲突。
var ErrConflict = errors.New("与已有记录冲突")

type Store struct {
	db *sql.DB
}

// Open 打开（必要时创建）数据库，开启 WAL、外键、busy_timeout，并执行迁移。
func Open(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("创建数据目录失败: %w", err)
		}
	}
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite 只允许一个写者，单连接最简单可靠
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("打开数据库失败: %w", err)
	}
	_ = os.Chmod(path, 0o600)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

// DataVersion 返回 SQLite 的 data_version：其他连接（如命令行进程）提交写入后该值会变化，
// 本连接自身的写入不会改变它。用于低成本地发现外部修改。
func (s *Store) DataVersion() (int64, error) {
	var v int64
	err := s.db.QueryRow(`PRAGMA data_version`).Scan(&v)
	return v, err
}

// DB 暴露底层连接，供测试使用。
func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) migrate() error {
	var ver int
	if err := s.db.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil {
		return err
	}
	if ver > len(migrations) {
		// 数据库由更新版本的 frp-auth 迁移过：旧程序不能安全使用，回退时需要同时恢复升级前的备份
		return fmt.Errorf("数据库版本 v%d 比本程序支持的 v%d 新：请使用新版 frp-auth，或恢复升级前的备份", ver, len(migrations))
	}
	for i := ver; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("执行迁移 v%d 失败: %w", i+1, err)
		}
		if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// ---- 时间与列表编码 ----

func fmtTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func fmtTimePtr(t *time.Time) any {
	if t == nil {
		return nil
	}
	return fmtTime(*t)
}

func parseTimePtr(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, ns.String)
	if err != nil {
		return nil
	}
	return &t
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// ---- users ----

const userCols = `id, username, display_name, token_enc, token_hash, status, expire_at, port_min, port_max,
	max_proxies, allowed_types, bandwidth_limit, monthly_quota_bytes, allowed_visitor_cidrs, note,
	last_login_at, last_login_ip, created_at, updated_at`

type scanner interface{ Scan(dest ...any) error }

func scanUser(r scanner) (*model.User, error) {
	var u model.User
	var expire, lastLogin sql.NullString
	var types, cidrs, created, updated string
	err := r.Scan(&u.ID, &u.Username, &u.DisplayName, &u.TokenEnc, &u.TokenHash, &u.Status, &expire,
		&u.PortMin, &u.PortMax, &u.MaxProxies, &types, &u.BandwidthLimit, &u.MonthlyQuotaBytes, &cidrs,
		&u.Note, &lastLogin, &u.LastLoginIP, &created, &updated)
	if err != nil {
		return nil, err
	}
	u.ExpireAt = parseTimePtr(expire)
	u.LastLoginAt = parseTimePtr(lastLogin)
	u.AllowedTypes = splitList(types)
	u.AllowedVisitorCIDRs = splitList(cidrs)
	u.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	u.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return &u, nil
}

// CreateUser 在一个事务中创建用户及其域名，返回新用户 ID。
func (s *Store) CreateUser(u *model.User, domains []model.Domain) (int64, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := fmtTime(time.Now())
	res, err := tx.Exec(`INSERT INTO users (username, display_name, token_enc, token_hash, status, expire_at,
		port_min, port_max, max_proxies, allowed_types, bandwidth_limit, monthly_quota_bytes,
		allowed_visitor_cidrs, note, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		u.Username, u.DisplayName, u.TokenEnc, u.TokenHash, u.Status, fmtTimePtr(u.ExpireAt),
		u.PortMin, u.PortMax, u.MaxProxies, strings.Join(u.AllowedTypes, ","), u.BandwidthLimit,
		u.MonthlyQuotaBytes, strings.Join(u.AllowedVisitorCIDRs, ","), u.Note, now, now)
	if isUniqueErr(err) {
		return 0, fmt.Errorf("用户名 %s 已存在: %w", u.Username, ErrConflict)
	}
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	for _, d := range domains {
		if _, err := tx.Exec(`INSERT INTO user_domains (user_id, kind, value) VALUES (?, ?, ?)`, id, d.Kind, d.Value); err != nil {
			if isUniqueErr(err) {
				return 0, fmt.Errorf("域名 %s 已被占用: %w", d.Value, ErrConflict)
			}
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (s *Store) GetUser(id int64) (*model.User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) GetUserByName(name string) (*model.User, error) {
	u, err := scanUser(s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE username = ?`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return u, err
}

func (s *Store) ListUsers() ([]*model.User, error) {
	rows, err := s.db.Query(`SELECT ` + userCols + ` FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*model.User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (s *Store) SetUserStatus(id int64, status string) error {
	return s.execOne(`UPDATE users SET status = ?, updated_at = ? WHERE id = ?`, status, fmtTime(time.Now()), id)
}

func (s *Store) SetUserToken(id int64, enc []byte, hash string) error {
	return s.execOne(`UPDATE users SET token_enc = ?, token_hash = ?, updated_at = ? WHERE id = ?`, enc, hash, fmtTime(time.Now()), id)
}

func (s *Store) SetUserExpire(id int64, t *time.Time) error {
	return s.execOne(`UPDATE users SET expire_at = ?, updated_at = ? WHERE id = ?`, fmtTimePtr(t), fmtTime(time.Now()), id)
}

func (s *Store) UpdateLastLogin(id int64, ip string, t time.Time) error {
	_, err := s.db.Exec(`UPDATE users SET last_login_at = ?, last_login_ip = ? WHERE id = ?`, fmtTime(t), ip, id)
	return err
}

func (s *Store) execOne(q string, args ...any) error {
	res, err := s.db.Exec(q, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ---- domains ----

func (s *Store) ListDomains(userID int64) ([]model.Domain, error) {
	return s.queryDomains(`SELECT id, user_id, kind, value FROM user_domains WHERE user_id = ? ORDER BY id`, userID)
}

func (s *Store) ListAllDomains() ([]model.Domain, error) {
	return s.queryDomains(`SELECT id, user_id, kind, value FROM user_domains ORDER BY id`)
}

func (s *Store) queryDomains(q string, args ...any) ([]model.Domain, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Domain
	for rows.Next() {
		var d model.Domain
		if err := rows.Scan(&d.ID, &d.UserID, &d.Kind, &d.Value); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) AddDomain(d model.Domain) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO user_domains (user_id, kind, value) VALUES (?, ?, ?)`, d.UserID, d.Kind, d.Value)
	if isUniqueErr(err) {
		return 0, fmt.Errorf("域名 %s 已被占用: %w", d.Value, ErrConflict)
	}
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) DeleteDomain(userID int64, value string) error {
	return s.execOne(`DELETE FROM user_domains WHERE user_id = ? AND value = ?`, userID, value)
}

// ---- proxies ----

// UpsertProxyOnline 记录代理上线。
func (s *Store) UpsertProxyOnline(p model.Proxy, t time.Time) error {
	var port any
	if p.RemotePort > 0 {
		port = p.RemotePort
	}
	_, err := s.db.Exec(`INSERT INTO proxies (user_id, name, type, remote_port, subdomain, custom_domains, online, last_start_at)
		VALUES (?, ?, ?, ?, ?, ?, 1, ?)
		ON CONFLICT(name) DO UPDATE SET user_id = excluded.user_id, type = excluded.type,
			remote_port = excluded.remote_port, subdomain = excluded.subdomain,
			custom_domains = excluded.custom_domains, online = 1, last_start_at = excluded.last_start_at`,
		p.UserID, p.Name, p.Type, port, p.Subdomain, p.CustomDomains, fmtTime(t))
	return err
}

func (s *Store) SetProxyOffline(name string, t time.Time) error {
	_, err := s.db.Exec(`UPDATE proxies SET online = 0, last_close_at = ? WHERE name = ?`, fmtTime(t), name)
	return err
}

// MarkAllProxiesOffline 在启动时调用，之后由 NewProxy 与流量任务重新校准。
func (s *Store) MarkAllProxiesOffline() error {
	_, err := s.db.Exec(`UPDATE proxies SET online = 0 WHERE online = 1`)
	return err
}

func (s *Store) ListProxies(userID int64) ([]model.Proxy, error) {
	q := `SELECT id, user_id, name, type, COALESCE(remote_port, 0), subdomain, custom_domains, online, last_start_at, last_close_at FROM proxies`
	var args []any
	if userID > 0 {
		q += ` WHERE user_id = ?`
		args = append(args, userID)
	}
	rows, err := s.db.Query(q+` ORDER BY name`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Proxy
	for rows.Next() {
		var p model.Proxy
		var start, closeT sql.NullString
		if err := rows.Scan(&p.ID, &p.UserID, &p.Name, &p.Type, &p.RemotePort, &p.Subdomain, &p.CustomDomains, &p.Online, &start, &closeT); err != nil {
			return nil, err
		}
		p.LastStartAt, p.LastCloseAt = parseTimePtr(start), parseTimePtr(closeT)
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---- audit ----

func (s *Store) InsertAudit(a model.AuditLog) error {
	if a.Detail == "" {
		a.Detail = "{}"
	}
	_, err := s.db.Exec(`INSERT INTO audit_logs (time, actor, user_id, action, detail, ip) VALUES (?, ?, ?, ?, ?, ?)`,
		fmtTime(a.Time), a.Actor, a.UserID, a.Action, a.Detail, a.IP)
	return err
}

func (s *Store) ListAudit(limit int) ([]model.AuditLog, error) {
	rows, err := s.db.Query(`SELECT id, time, actor, user_id, action, detail, ip FROM audit_logs ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AuditLog
	for rows.Next() {
		var a model.AuditLog
		var ts string
		var uid sql.NullInt64
		if err := rows.Scan(&a.ID, &ts, &a.Actor, &uid, &a.Action, &a.Detail, &a.IP); err != nil {
			return nil, err
		}
		a.Time, _ = time.Parse(time.RFC3339Nano, ts)
		if uid.Valid {
			v := uid.Int64
			a.UserID = &v
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
