package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"time"

	"frp-auth/internal/config"
	"frp-auth/internal/frpsapi"
	"frp-auth/internal/store"
)

// cmdBackup：frp-auth backup [-o 文件]，服务运行中也可执行（VACUUM INTO 生成一致快照）。
func cmdBackup(path string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	dest := fs.String("o", "", "备份文件路径（默认 backup_dir 下按时间命名）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	e, err := openEnv(path)
	if err != nil {
		return err
	}
	defer e.store.Close()
	if *dest == "" {
		*dest = filepath.Join(e.cfg.Database.BackupDir, store.BackupName(time.Now().In(e.cfg.Location)))
	}
	if err := e.store.Backup(*dest); err != nil {
		return err
	}
	fmt.Fprintln(out, *dest)
	return nil
}

// cmdRestore：frp-auth restore <备份文件>。必须先停止服务；只需要数据库路径，不打开当前数据库做迁移。
func cmdRestore(path string, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("用法：frp-auth restore <备份文件>（执行前请先停止 frp-auth 服务）")
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	v, err := store.CheckBackup(args[0])
	if err != nil {
		return fmt.Errorf("备份文件无效: %w", err)
	}
	if err := store.Restore(args[0], cfg.Database.Path); err != nil {
		return err
	}
	fmt.Fprintf(out, "已恢复（数据库版本 v%d）：%s\n原数据库已保存为 %s.before-restore\n", v, cfg.Database.Path, cfg.Database.Path)
	return nil
}

// cmdHealthcheck：frp-auth healthcheck [--frps]，供 Docker 健康检查与 frpauth 升级使用。
// 检查插件接口 /healthz；带 --frps 时另外确认能读取 frps Dashboard。正常时退出码为 0。
func cmdHealthcheck(path string, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	withFrps := fs.Bool("frps", false, "同时检查 frps Dashboard")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + cfg.Server.PluginListen + "/healthz")
	if err != nil {
		return fmt.Errorf("插件接口不可用: %w", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("插件接口返回 HTTP %d", resp.StatusCode)
	}
	if *withFrps {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		info, err := frpsapi.New(cfg.Frps.Dashboard).ServerInfo(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "ok frps %s\n", info.Version)
		return nil
	}
	fmt.Fprintln(out, "ok")
	return nil
}
