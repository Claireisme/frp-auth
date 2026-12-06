package stats

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"frp-auth/internal/cache"
	"frp-auth/internal/model"
	"frp-auth/internal/store"
)

const (
	auditRetention   = 90 * 24 * time.Hour
	trafficRetention = 2 // 年
	purgeHour        = 3 // 每天 03:00 清理
	backupHour       = 4 // 每天 04:00 备份
	backupKeep       = 7 // 保留最近 7 份
)

// Maintenance 执行 SPEC 8.4 中的到期检查（每分钟）与日志清理（每天 03:00）。
// 到期本身由插件按当前时间实时判断，这里只负责写审计。另外每天 04:00 备份数据库。
type Maintenance struct {
	Store     *store.Store
	Cache     *cache.Cache
	Loc       *time.Location
	Now       func() time.Time
	BackupDir string // 为空时不做自动备份

	lastPurge  string // 上次清理的日期（配置时区）
	lastBackup string
}

func (m *Maintenance) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// CheckExpired 给到期的用户写一条 user_expired 审计（每次到期只写一次）。
func (m *Maintenance) CheckExpired() error {
	now := m.now()
	for _, u := range m.Cache.Users() {
		if u.ExpireAt == nil || now.Before(*u.ExpireAt) {
			continue
		}
		done, err := m.Store.HasAuditSince(u.ID, "user_expired", *u.ExpireAt)
		if err != nil {
			return err
		}
		if done {
			continue
		}
		slog.Info("用户已到期", "user", u.Username, "expire_at", u.ExpireAt.Format(time.RFC3339))
		id := u.ID
		if err := m.Store.InsertAudit(model.AuditLog{Time: now, Actor: "system", UserID: &id, Action: "user_expired",
			Detail: detail(map[string]any{"user": u.Username, "expire_at": u.ExpireAt.UTC().Format(time.RFC3339)})}); err != nil {
			return err
		}
	}
	return nil
}

// PurgeIfDue 到了每天 03:00 后执行一次清理；当天已执行过则跳过。返回是否执行了清理。
func (m *Maintenance) PurgeIfDue() (bool, error) {
	now := m.now().In(m.Loc)
	today := now.Format("2006-01-02")
	if now.Hour() < purgeHour || m.lastPurge == today {
		return false, nil
	}
	trafficBefore := now.AddDate(-trafficRetention, 0, 0).Format("2006-01-02")
	audit, traffic, err := m.Store.Purge(now.Add(-auditRetention), trafficBefore, now.Add(-7*24*time.Hour))
	if err != nil {
		return false, err
	}
	m.lastPurge = today
	slog.Info("已清理过期数据", "audit_logs", audit, "traffic_daily", traffic)
	return true, nil
}

// BackupIfDue 到了每天 04:00 后备份一次数据库（VACUUM INTO），只保留最近 7 份。返回备份文件路径。
// 当天已有备份时跳过（例如重启后），以文件是否存在为准。
func (m *Maintenance) BackupIfDue() (string, error) {
	if m.BackupDir == "" {
		return "", nil
	}
	now := m.now().In(m.Loc)
	today := now.Format("2006-01-02")
	if now.Hour() < backupHour || m.lastBackup == today {
		return "", nil
	}
	prefix := store.BackupPrefix + now.Format("20060102") + "-"
	if entries, err := os.ReadDir(m.BackupDir); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), prefix) {
				m.lastBackup = today
				return "", nil
			}
		}
	}
	dest := filepath.Join(m.BackupDir, store.BackupName(now))
	if err := m.Store.Backup(dest); err != nil {
		return "", err
	}
	m.lastBackup = today
	removed, err := store.PruneBackups(m.BackupDir, backupKeep)
	slog.Info("已备份数据库", "file", dest, "pruned", len(removed))
	return dest, err
}

// Run 每分钟执行一次到期检查与清理判断，直到 stop 关闭。
func (m *Maintenance) Run(stop <-chan struct{}) {
	tick := func() {
		if err := m.CheckExpired(); err != nil {
			slog.Error("到期检查失败", "err", err)
		}
		if _, err := m.PurgeIfDue(); err != nil {
			slog.Error("清理过期数据失败", "err", err)
		}
		if _, err := m.BackupIfDue(); err != nil {
			slog.Error("自动备份数据库失败", "err", err)
		}
	}
	tick()
	t := time.NewTicker(time.Minute)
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
