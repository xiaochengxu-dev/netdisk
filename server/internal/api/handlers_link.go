package api

import (
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const (
	linkDefaultTTL = 300
	linkMaxTTL     = 3600
)

// handleLink 实现 GET /api/link（v1.2）：给单个文件发短签名下载 URL。
//
// 为什么需要：`<video>` / `<img>` / `<iframe>` 由浏览器自己发请求，带不了 `Authorization`；
// 跨站又拿不到 SameSite Cookie。签名绑定 path + 过期时间，泄露面就是这一个文件、这一段时间。
func (s *Server) handleLink(w http.ResponseWriter, r *http.Request) {
	clean, err := cleanPathParam(r)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := hideInternal(clean); err != nil {
		s.writeErr(w, r, err)
		return
	}
	ttl := linkDefaultTTL
	if v := r.URL.Query().Get("ttl"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > linkMaxTTL {
			writeError(w, codeInvalid, "ttl 需在 1..3600 秒之间", http.StatusBadRequest)
			return
		}
		ttl = n
	}
	exp := s.now().Add(time.Duration(ttl) * time.Second).Unix()
	sig := s.auth.SignResource(clean, exp)
	q := url.Values{}
	q.Set("path", clean)
	q.Set("exp", strconv.FormatInt(exp, 10))
	q.Set("st", sig)
	writeJSON(w, http.StatusOK, map[string]any{
		"url":     "/api/download?" + q.Encode(),
		"expires": exp,
	})
}
