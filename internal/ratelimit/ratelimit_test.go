package ratelimit

import (
	"testing"
	"time"
)

func TestLimiter(t *testing.T) {
	l := New(3, time.Minute, 5*time.Minute)
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 3; i++ {
		if l.Fail("k", t0) {
			t.Fatalf("第 %d 次不应封禁", i+1)
		}
	}
	if l.Blocked("k", t0) {
		t.Fatal("恰好 3 次不应封禁")
	}
	if !l.Fail("k", t0) || !l.Blocked("k", t0.Add(4*time.Minute)) {
		t.Fatal("第 4 次应封禁 5 分钟")
	}
	if l.Blocked("k", t0.Add(5*time.Minute)) {
		t.Fatal("5 分钟后应解封")
	}
	if l.Blocked("other", t0) {
		t.Fatal("其他 key 不受影响")
	}
	// 窗口过期后重新计数
	l2 := New(1, time.Minute, time.Minute)
	l2.Fail("a", t0)
	if l2.Fail("a", t0.Add(time.Minute)) {
		t.Fatal("新窗口不应封禁")
	}
	l2.Cleanup(t0.Add(10 * time.Minute))
	l.Cleanup(t0.Add(10 * time.Minute))
	if len(l.entries)+len(l2.entries) != 0 {
		t.Fatal("清理后应为空")
	}
}
