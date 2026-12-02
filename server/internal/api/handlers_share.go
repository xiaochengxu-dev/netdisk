package api

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"xdrive/internal/model"
	"xdrive/internal/pathutil"
	"xdrive/internal/share"
)

const (
	// shareDefaultTTLHours 是 expiresInHours 缺省值（7 天）。
	shareDefaultTTLHours = 168
	// shareMaxTTLHours 是有效期上限（365 天）。
	shareMaxTTLHours = 8760
	// shareMinPasswordLen / shareMaxPasswordLen 是可选密码长度（字符数）。
	shareMinPasswordLen = 4
	shareMaxPasswordLen = 64
)

// shareJSON 是 owner 侧返回结构（契约 6.1）；列表里同样不含敏感字段。
type shareJSON struct {
	Token       string `json:"token"`
	URL         string `json:"url"`
	Path        string `json:"path"`
	Name        string `json:"name"`
	IsDir       bool   `json:"isDir"`
	Size        int64  `json:"size"`
	HasPassword bool   `json:"hasPassword"`
	ExpiresAt   any    `json:"expiresAt"` // string 或 null
	CreatedAt   string `json:"createdAt"`
	Revoked     bool   `json:"revoked"`
}

// handleShareCreate 实现 POST /api/share。
func (s *Server) handleShareCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path           string `json:"path"`
		ExpiresInHours *int   `json:"expiresInHours"`
		Password       string `json:"password"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if strings.TrimSpace(body.Path) == "" {
		writeError(w, codeInvalid, "path 不能为空", http.StatusBadRequest)
		return
	}
	clean, err := pathutil.Clean(body.Path)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	ctx := r.Context()
	entry, err := s.drv.Stat(ctx, clean)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}

	ttl := shareDefaultTTLHours
	if body.ExpiresInHours != nil {
		ttl = *body.ExpiresInHours
	}
	if ttl < 0 || ttl > shareMaxTTLHours {
		writeError(w, codeInvalid, "expiresInHours 需在 0..8760 之间", http.StatusBadRequest)
		return
	}
	expiresAt := ""
	if ttl > 0 {
		expiresAt = model.FormatTime(s.now().Add(time.Duration(ttl) * time.Hour))
	}

	if body.Password != "" {
		n := utf8.RuneCountInString(body.Password)
		if n < shareMinPasswordLen || n > shareMaxPasswordLen {
			writeError(w, codeInvalid, "password 长度需在 4..64 个字符之间", http.StatusBadRequest)
			return
		}
	}

	sh := &share.Share{
		Path:      clean,
		Name:      entry.Name,
		IsDir:     entry.IsDir,
		Size:      entry.Size,
		ExpiresAt: expiresAt,
	}
	if body.Password != "" {
		salt, hash, herr := share.HashPassword(body.Password)
		if herr != nil {
			s.writeErr(w, r, herr)
			return
		}
		sh.PassSalt, sh.PassHash = salt, hash
	}

	// token 24 字节随机；碰撞概率可忽略，仍最多重试 3 次。
	var createErr error
	for attempt := 0; attempt < 3; attempt++ {
		token, terr := share.NewToken()
		if terr != nil {
			s.writeErr(w, r, terr)
			return
		}
		sh.Token = token
		createErr = s.shares.Create(sh)
		if createErr == nil {
			break
		}
		if !errors.Is(createErr, share.ErrExist) {
			break
		}
	}
	if createErr != nil {
		if errors.Is(createErr, share.ErrLimit) {
			writeError(w, codeLimit, "分享数量已达上限（500）", http.StatusRequestEntityTooLarge)
			return
		}
		s.writeErr(w, r, createErr)
		return
	}

	s.auditf("event=share.create token=%s path=%q expiresAt=%q hasPassword=%t ip=%s",
		share.Token8(sh.Token), sh.Path, sh.ExpiresAt, sh.HasPassword(), clientIP(r))
	writeJSON(w, http.StatusCreated, map[string]any{"share": s.shareToJSON(r, sh)})
}

// handleShareList 实现 GET /api/share。
func (s *Server) handleShareList(w http.ResponseWriter, r *http.Request) {
	list := s.shares.List()
	out := make([]shareJSON, 0, len(list))
	for _, sh := range list {
		out = append(out, s.shareToJSON(r, sh))
	}
	writeJSON(w, http.StatusOK, map[string]any{"shares": out})
}

// handleShareRevoke 实现 DELETE /api/share?token=…：标记撤销（幂等），公开访问随即 404。
func (s *Server) handleShareRevoke(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		writeError(w, codeInvalid, "缺少 token", http.StatusBadRequest)
		return
	}
	if !shareTokenPattern.MatchString(token) {
		writeError(w, codeNotFound, "分享不存在或已撤销", http.StatusNotFound)
		return
	}
	if err := s.shares.Revoke(token); err != nil {
		if errors.Is(err, share.ErrNotFound) {
			writeError(w, codeNotFound, "分享不存在或已撤销", http.StatusNotFound)
			return
		}
		s.writeErr(w, r, err)
		return
	}
	s.auditf("event=share.revoke token=%s ip=%s", share.Token8(token), clientIP(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// shareToJSON 构造对外结构；token 之外的敏感字段（盐/哈希）永不输出。
func (s *Server) shareToJSON(r *http.Request, sh *share.Share) shareJSON {
	var expires any
	if sh.ExpiresAt != "" {
		expires = sh.ExpiresAt
	}
	return shareJSON{
		Token:       sh.Token,
		URL:         s.shareURL(r, sh.Token),
		Path:        sh.Path,
		Name:        sh.Name,
		IsDir:       sh.IsDir,
		Size:        sh.Size,
		HasPassword: sh.HasPassword(),
		ExpiresAt:   expires,
		CreatedAt:   sh.CreatedAt,
		Revoked:     sh.Revoked,
	}
}

// shareURL 用请求头拼绝对地址：优先 X-Forwarded-Proto/Host（nginx 透传），
// 其次本请求的 scheme/Host；两者都没有时回退 https://netdisk.xiaozhai.dev。
func (s *Server) shareURL(r *http.Request, token string) string {
	scheme := firstHeaderValue(r.Header.Get("X-Forwarded-Proto"))
	if scheme != "http" && scheme != "https" {
		scheme = ""
	}
	host := firstHeaderValue(r.Header.Get("X-Forwarded-Host"))
	if host == "" {
		host = strings.TrimSpace(r.Host)
	}
	if host == "" {
		return "https://netdisk.xiaozhai.dev/s/" + token
	}
	if scheme == "" {
		if r.TLS != nil {
			scheme = "https"
		} else {
			scheme = "http"
		}
	}
	return scheme + "://" + host + "/s/" + token
}

func firstHeaderValue(v string) string {
	if i := strings.IndexByte(v, ','); i >= 0 {
		v = v[:i]
	}
	return strings.ToLower(strings.TrimSpace(v))
}

// auditf 输出结构化审计日志（不含完整 token / 密码 / query）。
func (s *Server) auditf(format string, args ...any) {
	s.log.Printf("audit "+format, args...)
}
