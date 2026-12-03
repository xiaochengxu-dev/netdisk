// Package auth 实现单用户网盘的鉴权：密码校验、HMAC 会话 Cookie、登录限速。
//
// 会话值格式（契约）：v1.<exp>.<nonce>.<mac>
//   - exp   Unix 秒，会话过期时间；
//   - nonce 32 位 hex，随机数；服务端内存里登记，注销即删（重放被拒）；
//   - mac   hex(HMAC-SHA256(session_secret, "v1.<exp>.<nonce>"))。
//
// 内存登记表意味着重启后所有会话失效——这是有意的：部署/轮换密钥后
// 强制重新登录，比留着旧签名安全。
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// CookieName 是会话 Cookie 名。
	CookieName = "xd_sid"
	// MaxAgeSeconds 是 Cookie Max-Age（30 天），与契约一致。
	MaxAgeSeconds = 2592000

	sessionVersion = "v1"
	nonceBytes     = 16
)

var (
	// ErrInvalid 表示会话串格式/签名不对。
	ErrInvalid = errors.New("会话无效")
	// ErrExpired 表示会话过期。
	ErrExpired = errors.New("会话已过期")
	// ErrRevoked 表示会话已注销或不在登记表中（重放）。
	ErrRevoked = errors.New("会话已失效")
	// ErrRate 表示登录尝试过于频繁。
	ErrRate = errors.New("登录尝试过于频繁，请 5 分钟后再试")
)

// Manager 持有密码哈希与会话密钥。
type Manager struct {
	passHash []byte
	secret   []byte
	ttl      time.Duration
	now      func() time.Time

	mu       sync.Mutex
	sessions map[string]int64 // nonce → exp(unix)
}

// New 创建 Manager。passwordSHA256Hex 是 sha256(密码) 的 hex；
// **允许为空**：首启自举时服务先进入 setup 模式，由 `POST /api/setup` 写入。
func New(passwordSHA256Hex, secret string, ttl time.Duration) (*Manager, error) {
	var passHash []byte
	if s := strings.TrimSpace(passwordSHA256Hex); s != "" {
		b, err := hex.DecodeString(s)
		if err != nil || len(b) != sha256.Size {
			return nil, errors.New("auth: password_sha256 必须是 64 位 hex")
		}
		passHash = b
	}
	if strings.TrimSpace(secret) == "" {
		return nil, errors.New("auth: session_secret 不能为空")
	}
	if ttl <= 0 {
		ttl = 720 * time.Hour
	}
	return &Manager{
		passHash: passHash,
		secret:   []byte(secret),
		ttl:      ttl,
		now:      time.Now,
		sessions: make(map[string]int64),
	}, nil
}

// HasPassword 是否已设置访问密码（false = 处于 setup 模式）。
func (m *Manager) HasPassword() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.passHash) == sha256.Size
}

// SetPasswordHash 设置密码哈希（64 位 hex），用于首启 setup。
func (m *Manager) SetPasswordHash(passwordSHA256Hex string) error {
	b, err := hex.DecodeString(strings.TrimSpace(passwordSHA256Hex))
	if err != nil || len(b) != sha256.Size {
		return errors.New("auth: password_sha256 必须是 64 位 hex")
	}
	m.mu.Lock()
	m.passHash = b
	m.mu.Unlock()
	return nil
}

// SignResource 生成单文件短签名：绑定 path 与过期时间（`resource.v1.<exp>.<path>`）。
func (m *Manager) SignResource(path string, exp int64) string {
	payload := "resource.v1." + strconv.FormatInt(exp, 10) + "." + path
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// VerifyResource 校验短签名（过期/空/不匹配都是 false）。
func (m *Manager) VerifyResource(path, sig string, exp int64) bool {
	if sig == "" || exp <= 0 || m.now().Unix() >= exp {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(m.SignResource(path, exp)), []byte(sig)) == 1
}

// CheckPassword 做 sha256 后常量时间比对。
func (m *Manager) CheckPassword(password string) bool {
	m.mu.Lock()
	hash := append([]byte(nil), m.passHash...)
	m.mu.Unlock()
	if len(hash) != sha256.Size {
		return false
	}
	sum := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare(sum[:], hash) == 1
}

// NewSession 生成会话串与到期时间。
func (m *Manager) NewSession() (string, int64, error) {
	buf := make([]byte, nonceBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", 0, err
	}
	nonce := hex.EncodeToString(buf)
	exp := m.now().Add(m.ttl).Unix()
	payload := sessionVersion + "." + strconv.FormatInt(exp, 10) + "." + nonce

	m.mu.Lock()
	m.pruneLocked()
	m.sessions[nonce] = exp
	m.mu.Unlock()

	return payload + "." + m.mac(payload), exp, nil
}

func (m *Manager) mac(payload string) string {
	h := hmac.New(sha256.New, m.secret)
	h.Write([]byte(payload))
	return hex.EncodeToString(h.Sum(nil))
}

// Verify 校验会话串；失败返回 ErrInvalid / ErrExpired / ErrRevoked。
func (m *Manager) Verify(token string) (int64, error) {
	token = strings.TrimSpace(token)
	parts := strings.Split(token, ".")
	if len(parts) != 4 || parts[0] != sessionVersion {
		return 0, ErrInvalid
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || exp <= 0 {
		return 0, ErrInvalid
	}
	nonce := parts[2]
	if len(nonce) != nonceBytes*2 {
		return 0, ErrInvalid
	}
	payload := sessionVersion + "." + parts[1] + "." + nonce
	want := m.mac(payload)
	if subtle.ConstantTimeCompare([]byte(want), []byte(parts[3])) != 1 {
		return 0, ErrInvalid
	}
	if m.now().Unix() >= exp {
		return 0, ErrExpired
	}
	m.mu.Lock()
	registered, ok := m.sessions[nonce]
	m.mu.Unlock()
	if !ok || registered != exp {
		// nonce 未登记（伪造）或已注销（重放），一律拒绝。
		return 0, ErrRevoked
	}
	return exp, nil
}

// Revoke 注销会话（logout）。
func (m *Manager) Revoke(token string) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 4 || parts[0] != sessionVersion {
		return
	}
	payload := sessionVersion + "." + parts[1] + "." + parts[2]
	if subtle.ConstantTimeCompare([]byte(m.mac(payload)), []byte(parts[3])) != 1 {
		return
	}
	m.mu.Lock()
	delete(m.sessions, parts[2])
	m.mu.Unlock()
}

func (m *Manager) pruneLocked() {
	now := m.now().Unix()
	for nonce, exp := range m.sessions {
		if exp <= now {
			delete(m.sessions, nonce)
		}
	}
}

// ShareCookieValue 计算分享解锁 Cookie 的 HMAC 值（复用会话密钥）。
// 只绑定 token，不绑定 IP：Cookie 的 Path 已限定在 /s/<token>/ 内，
// 泄露面很小，且同一浏览器解锁后 1 小时内访问子路径都应有效。
func (m *Manager) ShareCookieValue(token string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte("share-unlock:" + token))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyShareCookie 常量时间校验解锁 Cookie。
func (m *Manager) VerifyShareCookie(token, value string) bool {
	if value == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(m.ShareCookieValue(token)), []byte(value)) == 1
}

// Limiter 是「同 IP 5 次/5 分钟」的滑动窗口失败计数。
type Limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	now    func() time.Time
	hits   map[string][]time.Time
}

// NewLimiter 创建限速器；max ≤ 0 时用默认 5 次 / 5 分钟。
func NewLimiter(max int, window time.Duration) *Limiter {
	if max <= 0 {
		max = 5
	}
	if window <= 0 {
		window = 5 * time.Minute
	}
	return &Limiter{max: max, window: window, now: time.Now, hits: make(map[string][]time.Time)}
}

// Allow 判断该 key 是否还能再尝试一次。
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.pruneLocked(key)
	return len(list) < l.max
}

// Fail 记录一次失败尝试。
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.pruneLocked(key)
	l.hits[key] = append(list, l.now())
}

// Reset 在登录成功后清空该 key 的失败记录。
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.hits, key)
}

func (l *Limiter) pruneLocked(key string) []time.Time {
	cut := l.now().Add(-l.window)
	list := l.hits[key]
	kept := list[:0]
	for _, t := range list {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.hits, key)
		return nil
	}
	l.hits[key] = kept
	return kept
}
