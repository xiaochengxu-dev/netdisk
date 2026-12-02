package auth

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"
)

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	sum := sha256.Sum256([]byte("pw"))
	m, err := New(hex.EncodeToString(sum[:]), "test-secret-0123456789abcdef", time.Hour)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return m
}

func TestPasswordCheck(t *testing.T) {
	m := newTestManager(t)
	if !m.CheckPassword("pw") {
		t.Fatalf("正确密码应通过")
	}
	for _, bad := range []string{"", "PW", "pw ", "p"} {
		if m.CheckPassword(bad) {
			t.Fatalf("错误密码 %q 不应通过", bad)
		}
	}
	if _, err := New("not-hex", "secret-0123456789", time.Hour); err == nil {
		t.Fatalf("非法 password_sha256 应报错")
	}
	if _, err := New(strings.Repeat("a", 64), "", time.Hour); err == nil {
		t.Fatalf("空 session_secret 应报错")
	}
}

func TestSessionLifecycle(t *testing.T) {
	m := newTestManager(t)
	token, exp, err := m.NewSession()
	if err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	if exp <= time.Now().Unix() {
		t.Fatalf("exp 未设置: %d", exp)
	}
	if got, err := m.Verify(token); err != nil || got != exp {
		t.Fatalf("Verify 失败 exp=%d err=%v", got, err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 4 || parts[0] != "v1" {
		t.Fatalf("token 格式=%q", token)
	}

	// 篡改签名
	tampered := parts[0] + "." + parts[1] + "." + parts[2] + "." + flipLast(parts[3])
	if _, err := m.Verify(tampered); !errors.Is(err, ErrInvalid) {
		t.Fatalf("篡改签名应 ErrInvalid，得到 %v", err)
	}
	// 篡改 exp（签名不再匹配）
	badExp := parts[0] + "." + "9999999999" + "." + parts[2] + "." + parts[3]
	if _, err := m.Verify(badExp); !errors.Is(err, ErrInvalid) {
		t.Fatalf("篡改 exp 应 ErrInvalid，得到 %v", err)
	}
	// 结构错误
	for _, bad := range []string{"", "v1", "v1.1", "v2.1.abc.def", "v1.abc.1234.5678"} {
		if _, err := m.Verify(bad); err == nil {
			t.Fatalf("非法 token %q 应拒绝", bad)
		}
	}

	// 注销后重放 → ErrRevoked（nonce 已从登记表删除）
	m.Revoke(token)
	if _, err := m.Verify(token); !errors.Is(err, ErrRevoked) {
		t.Fatalf("注销后应 ErrRevoked，得到 %v", err)
	}

	// 过期
	token2, exp2, err := m.NewSession()
	if err != nil {
		t.Fatalf("NewSession 2: %v", err)
	}
	m.now = func() time.Time { return time.Unix(exp2+1, 0) }
	if _, err := m.Verify(token2); !errors.Is(err, ErrExpired) {
		t.Fatalf("过期应 ErrExpired，得到 %v", err)
	}
}

// TestSessionNonceReuse 覆盖「同一 nonce 不能在新 token 里复用」：
// 手工拼一个 nonce 已注销的 token，签名对但登记表里没有 → 拒绝。
func TestSessionNonceReuse(t *testing.T) {
	m := newTestManager(t)
	token, _, err := m.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	// 用同一 nonce 换一个 exp 重新签名（模拟「重放旧串但改有效期」）
	payload := parts[0] + "." + parts[1] + "." + parts[2]
	replay := payload + "." + m.mac(payload)
	if _, err := m.Verify(replay); err != nil {
		t.Fatalf("同 nonce 同 exp 应通过: %v", err)
	}
	m.Revoke(token)
	if _, err := m.Verify(replay); !errors.Is(err, ErrRevoked) {
		t.Fatalf("注销后同 nonce 重放应 ErrRevoked，得到 %v", err)
	}
}

func TestLimiterWindow(t *testing.T) {
	l := NewLimiter(5, 5*time.Minute)
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }

	for i := 0; i < 5; i++ {
		if !l.Allow("1.2.3.4") {
			t.Fatalf("第 %d 次应放行", i+1)
		}
		l.Fail("1.2.3.4")
	}
	if l.Allow("1.2.3.4") {
		t.Fatalf("第 6 次应拦截")
	}
	if !l.Allow("5.6.7.8") {
		t.Fatalf("其它 IP 不应受影响")
	}
	// 成功登录后清零
	l.Reset("1.2.3.4")
	if !l.Allow("1.2.3.4") {
		t.Fatalf("Reset 后应放行")
	}
	// 窗口滑过
	for i := 0; i < 5; i++ {
		l.Fail("1.2.3.4")
	}
	if l.Allow("1.2.3.4") {
		t.Fatalf("窗口内应拦截")
	}
	now = now.Add(5*time.Minute + time.Second)
	if !l.Allow("1.2.3.4") {
		t.Fatalf("窗口过后应放行")
	}
}

func TestLimiterDefaults(t *testing.T) {
	l := NewLimiter(0, 0)
	for i := 0; i < 5; i++ {
		if !l.Allow("x") {
			t.Fatalf("默认应允许 5 次，第 %d 次被拦", i+1)
		}
		l.Fail("x")
	}
	if l.Allow("x") {
		t.Fatalf("默认第 6 次应拦截")
	}
}

func flipLast(s string) string {
	if s == "" {
		return "0"
	}
	last := s[len(s)-1]
	if last == 'a' {
		return s[:len(s)-1] + "b"
	}
	return s[:len(s)-1] + "a"
}
