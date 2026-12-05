package api

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"

	"xdrive/internal/auth"
)

// handleSetup 实现 POST /api/setup：首次设置访问密码，只能成功一次。
//
// 为什么需要：插件形态没有 config.json，密码不能写进启动参数（会在壳的确认框和审计里露出来），
// 所以由页面在首启时设一次；哈希落 `<state>/auth.json`（0600）。
func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if s.auth.HasPassword() {
		writeError(w, codeForbidden, "已经设置过访问密码", http.StatusForbidden)
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if n := len(body.Password); n < 8 || n > 128 {
		writeError(w, codeInvalid, "密码长度需在 8–128 字符之间", http.StatusBadRequest)
		return
	}
	ip := clientIP(r)
	if !s.setupLimiter.Allow(ip) {
		writeError(w, codeRate, auth.ErrRate.Error(), http.StatusTooManyRequests)
		return
	}
	sum := sha256.Sum256([]byte(body.Password))
	hash := hex.EncodeToString(sum[:])
	if s.persistPassword != nil {
		if err := s.persistPassword(hash); err != nil {
			s.log.Printf("setup-persist error=%v", err)
			writeError(w, codeIO, "保存密码失败，请检查数据目录是否可写", http.StatusInternalServerError)
			return
		}
	}
	if err := s.auth.SetPasswordHash(hash); err != nil {
		s.writeErr(w, r, err)
		return
	}
	s.setupLimiter.Reset(ip)
	token, exp, err := s.auth.NewSession()
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"token":   token,
		"expires": exp,
	})
}

// handleLogin 实现 POST /api/login。
//
// 限速在密码校验之前：同 IP 5 次失败/5 分钟，第 6 次直接 429 ERATE
// （即使这次密码是对的）。成功登录会清空该 IP 的失败计数。
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.auth.HasPassword() {
		writeError(w, codeForbidden, "还没有设置访问密码，请先完成初始化", http.StatusForbidden)
		return
	}
	var body struct {
		Password string `json:"password"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if strings.TrimSpace(body.Password) == "" {
		writeError(w, codeInvalid, "密码不能为空", http.StatusBadRequest)
		return
	}
	ip := clientIP(r)
	if !s.limiter.Allow(ip) {
		writeError(w, codeRate, auth.ErrRate.Error(), http.StatusTooManyRequests)
		return
	}
	if !s.auth.CheckPassword(body.Password) {
		s.limiter.Fail(ip)
		writeError(w, codeAuth, "密码错误", http.StatusUnauthorized)
		return
	}
	s.limiter.Reset(ip)
	token, exp, err := s.auth.NewSession()
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cookieSecure(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   auth.MaxAgeSeconds,
		Expires:  s.now().Add(s.cfg.SessionTTL()),
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"user":    "owner",
		"expires": exp,
		"token":   token,
	})
}

// handleLogout 实现 POST /api/logout：注销 nonce 并清 Cookie。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if token := s.sessionToken(r); token != "" {
		s.auth.Revoke(token)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     auth.CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   s.cookieSecure(r),
		SameSite: http.SameSiteStrictMode,
		MaxAge:   -1,
		Expires:  s.now().Add(-time.Hour),
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleMe 实现 GET /api/me。
func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"user":   "owner",
		"driver": s.drv.Name(),
		"root":   "/",
		"shell":  false,
	})
}

// handleHealthz 实现 GET /api/healthz（无需会话）。
// buildId 由发布流水线 -ldflags 注入；`setupRequired` 告诉壳/前端是否先走 setup。
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	// 壳会话（XShell v0.7）：本请求经壳认证时，页面不该再被要求设密码/登录。
	trusted := s.shellSessionTrusted(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"driver":        s.drv.Name(),
		"version":       s.version,
		"buildId":       s.buildID,
		"uptimeS":       int64(s.now().Sub(s.started).Seconds()),
		"setupRequired": !s.auth.HasPassword() && !trusted,
		"trusted":       trusted,
	})
}
