// Package auth 负责管理员的首次设置、登录、JWT 会话与密码修改。
package auth

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	"frp-auth/internal/crypto"
	"frp-auth/internal/model"
	"frp-auth/internal/policy"
	"frp-auth/internal/ratelimit"
	"frp-auth/internal/store"
)

const (
	bcryptCost   = 12
	sessionTTL   = 7 * 24 * time.Hour
	setupCodeTTL = 24 * time.Hour
	// 设置码字母表去掉了易混淆的 0/O/1/I/L
	setupAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"
	setupCodeLen  = 8
)

var (
	ErrBadCredentials = errors.New("用户名或密码错误")
	ErrRateLimited    = errors.New("尝试次数过多，请稍后再试")
	ErrBadSetupCode   = errors.New("设置码错误或已过期")
	ErrSetupDone      = errors.New("已完成初始设置")
	ErrUnauthorized   = errors.New("未登录或登录已失效")
	ErrWeakPassword   = errors.New("密码至少 8 位，且不超过 72 字节")
	ErrSamePassword   = errors.New("新密码不能与旧密码相同")
)

// dummyHash 用于用户名不存在时做一次同样耗时的 bcrypt 比较，避免通过耗时探测用户名。
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("frp-auth-dummy-password"), bcryptCost)

type Manager struct {
	store  *store.Store
	jwtKey []byte
	Now    func() time.Time

	mu          sync.Mutex
	setupHash   string
	setupExpire time.Time

	loginLimiter *ratelimit.Limiter // 每 IP 每分钟最多 5 次失败
	setupLimiter *ratelimit.Limiter
}

func NewManager(st *store.Store, jwtKey []byte) *Manager {
	return &Manager{
		store: st, jwtKey: jwtKey, Now: time.Now,
		// Limiter 在失败次数超过 limit 时封禁；“每分钟最多 5 次失败”即第 5 次失败后封禁，limit 取 4
		loginLimiter: ratelimit.New(4, time.Minute, time.Minute),
		setupLimiter: ratelimit.New(4, time.Minute, time.Minute),
	}
}

// ValidatePassword 校验密码强度。bcrypt 只使用前 72 字节，超出部分会被忽略，所以直接拒绝。
func ValidatePassword(p string) error {
	if utf8.RuneCountInString(p) < 8 || len(p) > 72 {
		return ErrWeakPassword
	}
	return nil
}

func HashPassword(p string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(p), bcryptCost)
	return string(b), err
}

// ---- 首次设置 ----

// NeedsSetup 判断是否还没有任何管理员。
func (m *Manager) NeedsSetup() (bool, error) {
	n, err := m.store.CountAdmins()
	return n == 0, err
}

// EnsureSetupCode 在没有管理员时生成一次性设置码并返回，供启动日志打印一次。已有管理员时返回空串。
func (m *Manager) EnsureSetupCode() (string, error) {
	need, err := m.NeedsSetup()
	if err != nil || !need {
		return "", err
	}
	code, err := randomSetupCode()
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	m.setupHash = crypto.HashToken(code)
	m.setupExpire = m.Now().Add(setupCodeTTL)
	m.mu.Unlock()
	return code, nil
}

func randomSetupCode() (string, error) {
	b := make([]byte, setupCodeLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, setupCodeLen)
	for i, v := range b {
		out[i] = setupAlphabet[int(v)%len(setupAlphabet)]
	}
	return string(out), nil
}

// Setup 校验设置码并创建第一个管理员。
func (m *Manager) Setup(code, username, password, ip string) (*model.Admin, error) {
	now := m.Now()
	if m.setupLimiter.Blocked(ip, now) {
		return nil, ErrRateLimited
	}
	need, err := m.NeedsSetup()
	if err != nil {
		return nil, err
	}
	if !need {
		return nil, ErrSetupDone
	}
	m.mu.Lock()
	ok := m.setupHash != "" && now.Before(m.setupExpire) && crypto.VerifyToken(code, m.setupHash)
	m.mu.Unlock()
	if !ok {
		m.setupLimiter.Fail(ip, now)
		return nil, ErrBadSetupCode
	}
	if err := policy.ValidateUsername(username); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := ValidatePassword(password); err != nil {
		return nil, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return nil, err
	}
	a, err := m.store.CreateFirstAdmin(username, hash)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, ErrSetupDone
		}
		return nil, err
	}
	m.mu.Lock()
	m.setupHash = "" // 设置码用过即失效
	m.mu.Unlock()
	return a, nil
}

// ErrInvalid 表示参数错误。
var ErrInvalid = errors.New("参数错误")

// ---- 登录与会话 ----

// Login 校验用户名密码。失败计入该 IP 的限流。
func (m *Manager) Login(username, password, ip string) (*model.Admin, error) {
	now := m.Now()
	if m.loginLimiter.Blocked(ip, now) {
		return nil, ErrRateLimited
	}
	a, err := m.store.GetAdminByName(username)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	hash := dummyHash
	if a != nil {
		hash = []byte(a.PasswordHash)
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(password)) != nil || a == nil {
		m.loginLimiter.Fail(ip, now)
		return nil, ErrBadCredentials
	}
	return a, nil
}

type claims struct {
	PwdVersion int64 `json:"pv"`
	jwt.RegisteredClaims
}

// IssueToken 签发会话 JWT，内含 pwd_version。
func (m *Manager) IssueToken(a *model.Admin) (string, time.Time, error) {
	now := m.Now()
	exp := now.Add(sessionTTL)
	c := claims{
		PwdVersion: a.PwdVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   strconv.FormatInt(a.ID, 10),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(exp),
			Issuer:    "frp-auth",
		},
	}
	s, err := jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(m.jwtKey)
	return s, exp, err
}

// Verify 校验 JWT 并加载管理员；pwd_version 不一致（改过密码）时视为失效。
func (m *Manager) Verify(token string) (*model.Admin, error) {
	var c claims
	_, err := jwt.ParseWithClaims(token, &c, func(t *jwt.Token) (any, error) { return m.jwtKey, nil },
		jwt.WithValidMethods([]string{"HS256"}), jwt.WithIssuer("frp-auth"), jwt.WithTimeFunc(m.Now), jwt.WithExpirationRequired())
	if err != nil {
		return nil, ErrUnauthorized
	}
	id, err := strconv.ParseInt(c.Subject, 10, 64)
	if err != nil {
		return nil, ErrUnauthorized
	}
	a, err := m.store.GetAdmin(id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrUnauthorized
	}
	if err != nil {
		return nil, err
	}
	if a.PwdVersion != c.PwdVersion {
		return nil, ErrUnauthorized
	}
	return a, nil
}

// ChangePassword 校验旧密码后修改，返回更新后的管理员（pwd_version 已加 1）。
func (m *Manager) ChangePassword(a *model.Admin, oldPw, newPw, ip string) (*model.Admin, error) {
	now := m.Now()
	if m.loginLimiter.Blocked(ip, now) {
		return nil, ErrRateLimited
	}
	if bcrypt.CompareHashAndPassword([]byte(a.PasswordHash), []byte(oldPw)) != nil {
		m.loginLimiter.Fail(ip, now)
		return nil, ErrBadCredentials
	}
	if err := ValidatePassword(newPw); err != nil {
		return nil, err
	}
	if oldPw == newPw {
		return nil, ErrSamePassword
	}
	hash, err := HashPassword(newPw)
	if err != nil {
		return nil, err
	}
	if err := m.store.SetAdminPassword(a.ID, hash, false); err != nil {
		return nil, err
	}
	return m.store.GetAdmin(a.ID)
}

// ResetPassword 供命令行使用：生成随机密码，并要求下次登录后修改。
func ResetPassword(st *store.Store, username string) (string, error) {
	var a *model.Admin
	var err error
	if username == "" {
		a, err = st.FirstAdmin()
	} else {
		a, err = st.GetAdminByName(username)
	}
	if err != nil {
		return "", err
	}
	pw, err := crypto.RandomCode(12)
	if err != nil {
		return "", err
	}
	hash, err := HashPassword(pw)
	if err != nil {
		return "", err
	}
	if err := st.SetAdminPassword(a.ID, hash, true); err != nil {
		return "", err
	}
	return pw, nil
}

// CleanupLimiters 定期清理限流记录。
func (m *Manager) CleanupLimiters() {
	now := m.Now()
	m.loginLimiter.Cleanup(now)
	m.setupLimiter.Cleanup(now)
}
