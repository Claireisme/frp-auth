package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBackupAndRestore(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "frp-auth.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(newUser("mom", 10100, 10199), nil); err != nil {
		t.Fatal(err)
	}
	bk := filepath.Join(dir, "backup", BackupName(time.Date(2026, 12, 6, 4, 0, 0, 0, time.UTC)))
	if err := s.Backup(bk); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(bk); st.Mode().Perm() != 0o600 {
		t.Fatalf("备份权限应为 600: %v", st.Mode().Perm())
	}
	if err := s.Backup(bk); err == nil {
		t.Fatal("不应覆盖已有备份")
	}
	if v, err := CheckBackup(bk); err != nil || v != len(migrations) {
		t.Fatalf("备份校验失败: v%d %v", v, err)
	}
	// 备份后的修改在恢复后消失
	if _, err := s.CreateUser(newUser("dad", 10200, 10299), nil); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := Restore(bk, dbPath); err != nil {
		t.Fatal(err)
	}
	s, err = Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	users, _ := s.ListUsers()
	s.Close()
	if len(users) != 1 || users[0].Username != "mom" {
		t.Fatalf("恢复后应只有 mom: %d", len(users))
	}
	// 恢复前的数据库被保留
	if old, err := Open(dbPath + ".before-restore"); err != nil {
		t.Fatal(err)
	} else {
		us, _ := old.ListUsers()
		old.Close()
		if len(us) != 2 {
			t.Fatalf("恢复前的库应有 2 个用户: %d", len(us))
		}
	}
}

func TestCheckBackupRejects(t *testing.T) {
	dir := t.TempDir()
	junk := filepath.Join(dir, "junk.db")
	os.WriteFile(junk, []byte("not a database at all, just text"), 0o600)
	if _, err := CheckBackup(junk); err == nil {
		t.Fatal("非数据库文件应拒绝")
	}
	if err := Restore(junk, filepath.Join(dir, "x.db")); err == nil {
		t.Fatal("无效备份不应恢复")
	}
	if _, err := CheckBackup(filepath.Join(dir, "missing.db")); err == nil {
		t.Fatal("不存在的文件应报错")
	}
	// 来自更新版本的数据库
	p := filepath.Join(dir, "new.db")
	s, _ := Open(p)
	s.DB().Exec(`PRAGMA user_version = 99`)
	s.Close()
	if _, err := CheckBackup(p); err == nil || !strings.Contains(err.Error(), "v99") {
		t.Fatalf("更新版本的库应拒绝: %v", err)
	}
	if _, err := Open(p); err == nil || !strings.Contains(err.Error(), "比本程序支持") {
		t.Fatalf("旧程序打开新库应报错: %v", err)
	}
}

func TestPruneBackups(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	for i := 0; i < 10; i++ {
		os.WriteFile(filepath.Join(dir, BackupName(base.AddDate(0, 0, i))), nil, 0o600)
	}
	os.WriteFile(filepath.Join(dir, "manual-keep.db"), nil, 0o600)
	removed, err := PruneBackups(dir, 7)
	if err != nil || len(removed) != 3 {
		t.Fatalf("应删除 3 份: %v %v", removed, err)
	}
	if !strings.Contains(removed[0], "20261201") {
		t.Fatalf("应先删最旧的: %v", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "manual-keep.db")); err != nil {
		t.Fatal("不应删除非自动备份文件")
	}
}
