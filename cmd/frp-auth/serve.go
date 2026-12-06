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

	"frp-auth/internal/api"
	"frp-auth/internal/auth"
	"frp-auth/internal/cache"
	"frp-auth/internal/config"
	"frp-auth/internal/crypto"
	"frp-auth/internal/frpsapi"
	"frp-auth/internal/plugin"
	"frp-auth/internal/stats"
	"frp-auth/internal/store"
	"frp-auth/internal/usersvc"
	"frp-auth/web"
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
	frps := frpsapi.New(e.cfg.Frps.Dashboard)
	collector := &stats.Collector{Store: e.store, Cache: c, Frps: frps, Loc: e.cfg.Location}
	// 开始服务前先按数据库算出本月用量，避免重启后超配额用户在第一轮采集前能登录
	if err := collector.UpdateUsage(time.Now()); err != nil {
		return fmt.Errorf("计算本月流量失败: %w", err)
	}
	async := store.NewAsync(e.store, 1024)
	defer async.Close()

	h := plugin.NewHandler(c, async)
	h.NoHTTP = !e.cfg.Frps.HTTPProxies
	am := auth.NewManager(e.store, e.keys.JWT)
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
	go collector.Run(e.cfg.StatsPoll(), stop)
	go (&stats.Maintenance{Store: e.store, Cache: c, Loc: e.cfg.Location, BackupDir: e.cfg.Database.BackupDir}).Run(stop)
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				h.CleanupLimiters()
				am.CleanupLimiters()
			}
		}
	}()

	// 首次启动：生成一次性设置码，只打印这一次
	code, err := am.EnsureSetupCode()
	if err != nil {
		return fmt.Errorf("检查管理员失败: %w", err)
	}
	if code != "" {
		slog.Warn("尚未设置管理员。请打开管理面板，输入以下一次性设置码完成初始设置（24 小时内有效，重启后会重新生成）", "setup_code", code)
	}

	// 管理后台修改用户后立即刷新缓存（同一连接的写入不会改变 data_version，必须主动刷新）
	svc := e.userService("admin")
	svc.OnChange = func() {
		if err := reloadCache(e.store, c); err != nil {
			slog.Error("刷新用户缓存失败", "err", err)
		}
	}
	adminSrv := &api.Server{
		Cfg: e.cfg, Store: e.store, Auth: am, Users: svc, Cache: c,
		Frps: frps, Static: web.Dist(), Version: Version,
	}
	if adminSrv.Static == nil {
		slog.Warn("二进制中没有内嵌前端，管理面板不可用：请先 make web 再编译")
	}
	if err := config.RequireLoopback(e.cfg.Server.AdminListen); err != nil {
		slog.Warn("管理面板未监听回环地址，请确认只通过 HTTPS 反向代理对外提供", "listen", e.cfg.Server.AdminListen)
	}
	go checkFrpsVersion(adminSrv.Frps)

	servers := []*http.Server{
		newHTTPServer(e.cfg.Server.PluginListen, h.Mux()),
		newHTTPServer(e.cfg.Server.AdminListen, adminSrv.Handler()),
	}
	errCh := make(chan error, len(servers))
	for i, srv := range servers {
		name := []string{"插件接口", "管理面板"}[i]
		go func(srv *http.Server) {
			slog.Info(name+"已启动", "listen", srv.Addr, "version", Version)
			errCh <- srv.ListenAndServe()
		}(srv)
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	var runErr error
	select {
	case s := <-sig:
		slog.Info("收到退出信号", "signal", s.String())
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			runErr = err
		}
	}
	close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range servers {
		_ = srv.Shutdown(ctx)
	}
	return runErr
}

func newHTTPServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

// checkFrpsVersion 启动后检查 frps 版本是否在已测试列表中，不在时告警（不阻止运行）。
func checkFrpsVersion(c *frpsapi.Client) {
	for i := 0; i < 10; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		info, err := c.ServerInfo(ctx)
		cancel()
		if err == nil {
			if frpsapi.IsTested(info.Version) {
				slog.Info("frps 版本已验证", "version", info.Version)
			} else {
				slog.Warn("frps 版本不在已测试列表中，插件字段可能不兼容，请运行集成测试确认", "version", info.Version, "tested", frpsapi.TestedVersions)
			}
			return
		}
		if i == 0 {
			slog.Warn("暂时无法读取 frps 版本，稍后重试", "err", err)
		}
		time.Sleep(6 * time.Second)
	}
}
