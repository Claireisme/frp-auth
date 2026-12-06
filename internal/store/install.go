package store

import (
	"database/sql"
	"errors"
	"time"
)

// InstallLink 是一次性安装链接（SPEC 4.8）。数据库只存下载码的 SHA-256。
type InstallLink struct {
	ID       int64
	UserID   int64
	Platform string
	Examples string // 逗号分隔
	ExpireAt time.Time
	UsedAt   *time.Time
}

func (s *Store) CreateInstallLink(l InstallLink, codeHash string, now time.Time) (int64, error) {
	r, err := s.db.Exec(`INSERT INTO install_links (user_id, code_hash, platform, examples, expire_at, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		l.UserID, codeHash, l.Platform, l.Examples, fmtTime(l.ExpireAt), fmtTime(now))
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

// ConsumeInstallLink 原子地把未使用且未过期的链接标记为已使用并返回；已使用、已过期或不存在时返回 ErrNotFound。
func (s *Store) ConsumeInstallLink(codeHash string, now time.Time) (*InstallLink, error) {
	var l InstallLink
	var exp string
	err := s.db.QueryRow(`UPDATE install_links SET used_at = ? WHERE code_hash = ? AND used_at IS NULL AND expire_at > ?
		RETURNING id, user_id, platform, examples, expire_at`, fmtTime(now), codeHash, fmtTime(now)).
		Scan(&l.ID, &l.UserID, &l.Platform, &l.Examples, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	l.ExpireAt, _ = time.Parse(time.RFC3339Nano, exp)
	t := now
	l.UsedAt = &t
	return &l, nil
}

// PeekInstallLink 返回链接是否仍可用（不消耗），供浏览器打开时显示提示页。
func (s *Store) PeekInstallLink(codeHash string, now time.Time) (*InstallLink, error) {
	var l InstallLink
	var exp string
	err := s.db.QueryRow(`SELECT id, user_id, platform, examples, expire_at FROM install_links
		WHERE code_hash = ? AND used_at IS NULL AND expire_at > ?`, codeHash, fmtTime(now)).
		Scan(&l.ID, &l.UserID, &l.Platform, &l.Examples, &exp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	l.ExpireAt, _ = time.Parse(time.RFC3339Nano, exp)
	return &l, nil
}

// RevokeInstallLinks 让某用户所有未使用的链接失效（重置 token 时调用：旧链接里的配置已无用）。
func (s *Store) RevokeInstallLinks(userID int64, now time.Time) error {
	_, err := s.db.Exec(`UPDATE install_links SET expire_at = ? WHERE user_id = ? AND used_at IS NULL AND expire_at > ?`,
		fmtTime(now), userID, fmtTime(now))
	return err
}
