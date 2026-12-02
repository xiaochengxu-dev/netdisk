package api

import (
	"net/http"
	"strings"
	"time"

	"xdrive/internal/auth"
)

// handleLogin 实现 POST /api/login。
//
// 限速在密码校验之前：同 IP 5 次失败/5 分钟，第 6 次直接 429 ERATE
// （即使这次密码是对的）。成功登录会清空该 IP 的失败计数。
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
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
	})
}

// handleLogout 实现 POST /api/logout：注销 nonce 并清 Cookie。
func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(auth.CookieName); err == nil {
		s.auth.Revoke(cookie.Value)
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
// buildId 由发布流水线 -ldflags 注入，公网自校验据此断言本次构建生效。
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"driver":  s.drv.Name(),
		"version": s.version,
		"buildId": s.buildID,
		"uptimeS": int64(s.now().Sub(s.started).Seconds()),
	})
}
