package store

import (
	"log/slog"
	"sync"
	"time"

	"frp-auth/internal/model"
)

// Async 把插件路径上的数据库写入放到单个后台协程中执行，保证插件响应不被数据库阻塞。
type Async struct {
	s    *Store
	ch   chan func(*Store) error
	wg   sync.WaitGroup
	once sync.Once
}

// NewAsync 创建异步写入器，buffer 为队列长度。
func NewAsync(s *Store, buffer int) *Async {
	a := &Async{s: s, ch: make(chan func(*Store) error, buffer)}
	a.wg.Add(1)
	go a.run()
	return a
}

func (a *Async) run() {
	defer a.wg.Done()
	for fn := range a.ch {
		if err := fn(a.s); err != nil {
			slog.Error("异步写数据库失败", "err", err)
		}
	}
}

func (a *Async) submit(kind string, fn func(*Store) error) {
	select {
	case a.ch <- fn:
	default:
		slog.Warn("异步写队列已满，丢弃一条记录", "kind", kind)
	}
}

// Close 等待队列写完后退出。
func (a *Async) Close() {
	a.once.Do(func() { close(a.ch) })
	a.wg.Wait()
}

func (a *Async) LoginOK(userID int64, ip string, t time.Time) {
	a.submit("last_login", func(s *Store) error { return s.UpdateLastLogin(userID, ip, t) })
}

func (a *Async) Audit(l model.AuditLog) {
	a.submit("audit", func(s *Store) error { return s.InsertAudit(l) })
}

func (a *Async) ProxyOnline(p model.Proxy, t time.Time) {
	a.submit("proxy_online", func(s *Store) error { return s.UpsertProxyOnline(p, t) })
}

func (a *Async) ProxyOffline(name string, t time.Time) {
	a.submit("proxy_offline", func(s *Store) error { return s.SetProxyOffline(name, t) })
}
