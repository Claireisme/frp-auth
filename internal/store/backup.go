package store

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// BackupPrefix 是自动 / 手动备份文件名的前缀，清理旧备份时只处理这类文件。
const BackupPrefix = "frp-auth-"

// Backup 用 VACUUM INTO 生成一致的数据库快照（服务运行中也可执行），文件权限 600。
func (s *Store) Backup(dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("备份文件已存在: %s", dest)
	}
	if _, err := s.db.Exec(`VACUUM INTO ?`, dest); err != nil {
		return fmt.Errorf("备份失败: %w", err)
	}
	return os.Chmod(dest, 0o600)
}

// BackupName 返回按时间命名的备份文件名。
func BackupName(t time.Time) string {
	return BackupPrefix + t.Format("20060102-150405") + ".db"
}

// PruneBackups 只保留 dir 中最新的 keep 份备份（按文件名排序，文件名含时间）。
func PruneBackups(dir string, keep int) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasPrefix(e.Name(), BackupPrefix) && strings.HasSuffix(e.Name(), ".db") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var removed []string
	for len(names) > keep {
		p := filepath.Join(dir, names[0])
		if err := os.Remove(p); err != nil {
			return removed, err
		}
		removed = append(removed, p)
		names = names[1:]
	}
	return removed, nil
}

// CheckBackup 只读打开备份文件，确认它是完整的 frp-auth 数据库：完整性检查通过、表结构版本受支持、含 users 表。
func CheckBackup(path string) (version int, err error) {
	if _, err := os.Stat(path); err != nil {
		return 0, err
	}
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var res string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&res); err != nil {
		return 0, fmt.Errorf("不是有效的 SQLite 数据库: %w", err)
	}
	if res != "ok" {
		return 0, fmt.Errorf("数据库完整性检查失败: %s", res)
	}
	if err := db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return 0, err
	}
	if version < 1 || version > len(migrations) {
		return version, fmt.Errorf("数据库版本 v%d 不受支持（本程序支持 v1–v%d）", version, len(migrations))
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('users', 'admins', 'traffic_daily')`).Scan(&n); err != nil || n != 3 {
		return version, errors.New("不是 frp-auth 的数据库")
	}
	return version, nil
}

// Restore 校验备份后替换 dbPath（先写临时文件再原子改名），并删除旧的 -wal / -shm。
// 调用前必须停止 frp-auth 服务。原数据库保留为 dbPath + ".before-restore"。
func Restore(src, dbPath string) error {
	if _, err := CheckBackup(src); err != nil {
		return err
	}
	tmp := dbPath + ".restore-tmp"
	if err := copyFile(src, tmp); err != nil {
		return err
	}
	if _, err := os.Stat(dbPath); err == nil {
		// 先把当前库（含未合并的 WAL）做成一个完整快照，作为反悔余地
		if cur, err := Open(dbPath); err == nil {
			old := dbPath + ".before-restore"
			os.Remove(old)
			err = cur.Backup(old)
			cur.Close()
			if err != nil {
				os.Remove(tmp)
				return fmt.Errorf("保存当前数据库失败: %w", err)
			}
		}
	}
	for _, suf := range []string{"-wal", "-shm"} {
		if err := os.Remove(dbPath + suf); err != nil && !os.IsNotExist(err) {
			os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Chmod(dbPath, 0o600)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
