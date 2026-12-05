package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"frp-auth/internal/cache"
	"frp-auth/internal/config"
	"frp-auth/internal/crypto"
	"frp-auth/internal/plugin"
	"frp-auth/internal/store"
	"frp-auth/internal/usersvc"
)

// env 打开配置、数据库并派生密钥，供各命令复用。
type env struct {
	cfg   *config.Config
	store *store.Store
	keys  *crypto.Keys
}

func openEnv(path string) (*env, error) {
	cfg, err := config.Load(path)
	if err != nil {
		return nil, err
	}
	keys, err := crypto.DeriveKeys(cfg.SecretKey)
	if err != nil {
		return nil, err
	}
	st, err := store.Open(cfg.Database.Path)
	if err != nil {
		return nil, err
	}
	return &env{cfg: cfg, store: st, keys: keys}, nil
}

func (e *env) userService(actor string) *usersvc.Service {
	return &usersvc.Service{Cfg: e.cfg, Store: e.store, Keys: e.keys, Actor: actor}
}

func reloadCache(st *store.Store, c *cache.Cache) error {
	users, err := st.ListUsers()
	if err != nil {
		return err
	}
	domains, err := st.ListAllDomains()
	if err != nil {
		return err
	}
	c.Load(users, domains)
	return nil
}

func cmdServe(path string) error {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	e, err := openEnv(path)
	if err != nil {
		return err
	}
	defer e.store.Close()
	if path != "" {
		if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
			slog.Warn("配置文件含密钥，权限应为 600", "path", path, "mode", st.Mode().Perm().String())
		}
	}
	if os.Geteuid() == 0 {
		slog.Warn("不建议以 root 运行 frp-auth")
	}

	if err := e.store.MarkAllProxiesOffline(); err != nil {
		return fmt.Errorf("重置代理在线状态失败: %w", err)
	}
	c := cache.New()
	if err := reloadCache(e.store, c); err != nil {
		return fmt.Errorf("加载用户失败: %w", err)
	}
	async := store.NewAsync(e.store, 1024)
	defer async.Close()

	h := plugin.NewHandler(c, async)
	stop := make(chan struct{})
	// 每秒检查 data_version，命令行等外部进程修改后 1 秒内生效；另按 refresh_interval 兜底全量刷新
	lastVer, _ := e.store.DataVersion()
	changed := func() bool {
		v, err := e.store.DataVersion()
		if err != nil || v == lastVer {
			return false
		}
		lastVer = v
		return true
	}
	check := min(time.Second, e.cfg.CacheRefresh())
	go cache.RunRefresher(e.cfg.CacheRefresh(), check, stop, changed, func() error { return reloadCache(e.store, c) })
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				h.CleanupLimiters()
			}
		}
	}()

	srv := &http.Server{
		Addr:              e.cfg.Server.PluginListen,
		Handler:           h.Mux(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		slog.Info("插件接口已启动", "listen", srv.Addr, "version", Version)
		errCh <- srv.ListenAndServe()
	}()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	select {
	case s := <-sig:
		slog.Info("收到退出信号", "signal", s.String())
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			close(stop)
			return err
		}
	}
	close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}
