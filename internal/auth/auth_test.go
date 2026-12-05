package auth

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"frp-auth/internal/store"
)

func newMgr(t *testing.T) (*Manager, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return NewManager(st, []byte("0123456789abcdef0123456789abcdef")), st
}

func TestSetupFlow(t *testing.T) {
	m, _ := newMgr(t)
	code, err := m.EnsureSetupCode()
	if err != nil || len(code) != 8 || strings.ContainsAny(code, "0O1IL") {
		t.Fatalf("设置码不符: %q %v", code, err)
	}
	if _, err := m.Setup("WRONGCOD", "admin", "password123", "1.1.1.1"); !errors.Is(err, ErrBadSetupCode) {
		t.Fatalf("错误设置码应失败: %v", err)
	}
	if _, err := m.Setup(code, "Bad Name", "password123", "1.1.1.1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("非法用户名应失败: %v", err)
	}
	if _, err := m.Setup(code, "admin", "short", "1.1.1.1"); !errors.Is(err, ErrWeakPassword) {
		t.Fatalf("弱密码应失败: %v", err)
	}
	a, err := m.Setup(code, "admin", "password123", "1.1.1.1")
	if err != nil || a.Username != "admin" || a.MustChangePassword {
		t.Fatalf("设置失败: %+v %v", a, err)
	}
	if _, err := m.Setup(code, "admin2", "password123", "1.1.1.1"); !errors.Is(err, ErrSetupDone) {
		t.Fatalf("已设置后应拒绝: %v", err)
	}
	if c, _ := m.EnsureSetupCode(); c != "" {
		t.Fatal("已有管理员时不应生成设置码")
	}
}

func TestSetupCodeExpiryAndRateLimit(t *testing.T) {
	m, _ := newMgr(t)
	code, _ := m.EnsureSetupCode()
	base := time.Now()
	m.Now = func() time.Time { return base.Add(25 * time.Hour) }
	if _, err := m.Setup(code, "admin", "password123", "2.2.2.2"); !errors.Is(err, ErrBadSetupCode) {
		t.Fatalf("过期设置码应失败: %v", err)
	}
	m.Now = func() time.Time { return base }
	for i := 0; i < 5; i++ {
		m.Setup("XXXXXXXX", "admin", "password123", "3.3.3.3")
	}
	if _, err := m.Setup(code, "admin", "password123", "3.3.3.3"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("超过 5 次后应限流: %v", err)
	}
}

func TestLoginTokenAndPassword(t *testing.T) {
	m, st := newMgr(t)
	code, _ := m.EnsureSetupCode()
	m.Setup(code, "admin", "password123", "ip")

	if _, err := m.Login("admin", "wrong-pass", "ip"); !errors.Is(err, ErrBadCredentials) {
		t.Fatal("错误密码应失败")
	}
	if _, err := m.Login("ghost", "password123", "ip"); !errors.Is(err, ErrBadCredentials) {
		t.Fatal("不存在的用户应返回同样的错误")
	}
	a, err := m.Login("admin", "password123", "ip")
	if err != nil {
		t.Fatal(err)
	}
	tok, exp, err := m.IssueToken(a)
	if err != nil || exp.Sub(time.Now()) < 6*24*time.Hour {
		t.Fatal("签发失败或有效期不足 7 天")
	}
	if v, err := m.Verify(tok); err != nil || v.ID != a.ID {
		t.Fatalf("校验失败: %v", err)
	}
	for _, bad := range []string{"", "abc.def.ghi", tok + "x"} {
		if _, err := m.Verify(bad); !errors.Is(err, ErrUnauthorized) {
			t.Errorf("%q 应无效", bad)
		}
	}
	// 其他密钥签发的 token 无效
	other := NewManager(st, []byte("another-key-another-key-another-k"))
	tok2, _, _ := other.IssueToken(a)
	if _, err := m.Verify(tok2); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("其他密钥签发的 token 应无效")
	}
	// 过期
	m.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	if _, err := m.Verify(tok); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("过期 token 应无效")
	}
	m.Now = time.Now

	// 改密码：旧密码错误、新密码太弱、与旧相同
	if _, err := m.ChangePassword(a, "nope-nope", "newpassword1", "ip2"); !errors.Is(err, ErrBadCredentials) {
		t.Fatal("旧密码错误应失败")
	}
	if _, err := m.ChangePassword(a, "password123", "short", "ip2"); !errors.Is(err, ErrWeakPassword) {
		t.Fatal("弱密码应失败")
	}
	if _, err := m.ChangePassword(a, "password123", "password123", "ip2"); !errors.Is(err, ErrSamePassword) {
		t.Fatal("相同密码应失败")
	}
	a2, err := m.ChangePassword(a, "password123", "newpassword1", "ip2")
	if err != nil || a2.PwdVersion != a.PwdVersion+1 {
		t.Fatalf("改密失败: %v", err)
	}
	if _, err := m.Verify(tok); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("改密码后旧会话应失效")
	}

	// 删除管理员后 token 失效
	tok3, _, _ := m.IssueToken(a2)
	st.DB().Exec(`DELETE FROM admins`)
	if _, err := m.Verify(tok3); !errors.Is(err, ErrUnauthorized) {
		t.Fatal("管理员不存在时应无效")
	}
}

func TestLoginRateLimit(t *testing.T) {
	m, _ := newMgr(t)
	code, _ := m.EnsureSetupCode()
	m.Setup(code, "admin", "password123", "ip")
	for i := 0; i < 5; i++ {
		m.Login("admin", "wrong-pass", "9.9.9.9")
	}
	if _, err := m.Login("admin", "password123", "9.9.9.9"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("同一 IP 第 6 次应限流: %v", err)
	}
	if _, err := m.Login("admin", "password123", "8.8.8.8"); err != nil {
		t.Fatal("其他 IP 不受影响")
	}
	m.CleanupLimiters()
}

func TestResetPassword(t *testing.T) {
	m, st := newMgr(t)
	if _, err := ResetPassword(st, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("无管理员时应 ErrNotFound")
	}
	code, _ := m.EnsureSetupCode()
	m.Setup(code, "admin", "password123", "ip")
	pw, err := ResetPassword(st, "")
	if err != nil {
		t.Fatal(err)
	}
	a, err := m.Login("admin", pw, "ip")
	if err != nil || !a.MustChangePassword {
		t.Fatalf("重置后应能登录并要求改密: %+v %v", a, err)
	}
	if _, err := ResetPassword(st, "ghost"); !errors.Is(err, store.ErrNotFound) {
		t.Fatal("不存在的用户应 ErrNotFound")
	}
	if _, err := ResetPassword(st, "admin"); err != nil {
		t.Fatal(err)
	}
	if ValidatePassword(strings.Repeat("a", 73)) == nil {
		t.Fatal("超过 72 字节应拒绝")
	}
}
