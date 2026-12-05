// Package ratelimit 实现简单的失败次数限流：窗口内失败超过上限后封禁一段时间。仅内存，重启清零。
package ratelimit

import (
	"sync"
	"time"
)

type entry struct {
	windowStart  time.Time
	count        int
	blockedUntil time.Time
}

type Limiter struct {
	mu      sync.Mutex
	limit   int
	window  time.Duration
	block   time.Duration
	entries map[string]*entry
}

// New 创建限流器：window 内失败超过 limit 次，封禁 block。
func New(limit int, window, block time.Duration) *Limiter {
	return &Limiter{limit: limit, window: window, block: block, entries: map[string]*entry{}}
}

// Blocked 判断 key 当前是否处于封禁期。
func (l *Limiter) Blocked(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	return e != nil && now.Before(e.blockedUntil)
}

// Fail 记录一次失败，返回记录后是否进入封禁。
func (l *Limiter) Fail(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[key]
	if e == nil || now.Sub(e.windowStart) >= l.window {
		e = &entry{windowStart: now}
		l.entries[key] = e
	}
	e.count++
	if e.count > l.limit {
		e.blockedUntil = now.Add(l.block)
		return true
	}
	return false
}

// Cleanup 删除已过期的记录，防止内存增长。
func (l *Limiter) Cleanup(now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, e := range l.entries {
		if now.Sub(e.windowStart) >= l.window && !now.Before(e.blockedUntil) {
			delete(l.entries, k)
		}
	}
}
