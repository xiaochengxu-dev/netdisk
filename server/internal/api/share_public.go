// 公开分享端点 /s/<token>/…：无需登录、只读。
//
// 与 /api/* 完全分开挂载（见 router.go Handler）：
//   - 不经过会话鉴权与 X-XD-Request 校验；
//   - 但共享 recover / 访问日志 / 安全头 / Cache-Control: no-store；
//   - token 在前端展示、日志里只留前 8 位；密码只比对哈希，从不回显。
package api

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"xdrive/internal/driver"
	"xdrive/internal/pathutil"
	"xdrive/internal/share"
)

const (
	// maxShareZipBytes 是单次分享打包的字节上限（meta.maxZipBytes 同步返回）。
	// v1 用一个保守常量，避免一个分享把 mf01 磁盘/带宽占满。
	maxShareZipBytes int64 = 8 << 30
	// shareCookieTTL 是解锁 Cookie 的有效期（秒）。
	shareCookieTTL = 3600
	// maxShareListEntries 是分享内浏览的单层上限（v2：超过标 truncated）。
	maxShareListEntries = 2000
)

// shareTokenPattern 严格限定 token 字符集与长度（24 字节 base64url = 32 字符）。
var shareTokenPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)

// errShareEscaped 表示公开端点的 ?path= 逃出分享根（→ 403 EFORBIDDEN）。
var errShareEscaped = errors.New("分享内路径越界")

// publicRoutes 返回 /s/ 下的路由（外面还有 60 次/分钟限速）。
func (s *Server) publicRoutes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/{token}", s.handleSharePageRedirect)
	mux.HandleFunc("GET /s/{token}/", s.handleSharePage)
	mux.HandleFunc("GET /s/{token}/meta", s.handleShareMeta)
	mux.HandleFunc("GET /s/{token}/list", s.handleShareBrowse)
	mux.HandleFunc("GET /s/{token}/download", s.handleShareDownload)
	mux.HandleFunc("GET /s/{token}/zip", s.handleShareZip)
	mux.HandleFunc("POST /s/{token}/unlock", s.handleShareUnlock)
	mux.HandleFunc("/s/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, codeNotFound, "分享不存在或已撤销", http.StatusNotFound)
	})
	return s.withPublicRateLimit(mux)
}

// withPublicRateLimit 做 60 次/分钟/IP 的粗限速（防枚举与暴力）。
func (s *Server) withPublicRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := clientIP(r)
		if !s.publicLimiter.Allow(ip) {
			writeError(w, codeRate, "访问过于频繁，请稍后再试", http.StatusTooManyRequests)
			return
		}
		s.publicLimiter.Fail(ip) // 记录每一次公开请求
		next.ServeHTTP(w, r)
	})
}

// handleSharePageRedirect 把 /s/<token> 补成 /s/<token>/。
func (s *Server) handleSharePageRedirect(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	http.Redirect(w, r, "/s/"+token+"/", http.StatusFound)
}

// resolveShare 取分享并做过期/撤销校验；失败时已写好响应，返回 nil。
// htmlMode 为 true 时错误用 HTML 页（浏览器访问），否则用契约 JSON 错误体。
func (s *Server) resolveShare(w http.ResponseWriter, r *http.Request, htmlMode bool) (*share.Share, bool) {
	token := r.PathValue("token")
	notFound := func() {
		s.writeShareErr(w, htmlMode, http.StatusNotFound, codeNotFound, "分享不存在或已撤销")
	}
	if !shareTokenPattern.MatchString(token) {
		notFound()
		return nil, false
	}
	sh, ok := s.shares.Get(token)
	if !ok || sh.Revoked {
		notFound() // 撤销与不存在同一文案，防枚举
		return nil, false
	}
	if sh.Expired(s.now()) {
		s.writeShareErr(w, htmlMode, http.StatusGone, "ESHARE_EXPIRED", "分享已过期")
		return nil, false
	}
	return sh, s.shareUnlocked(r, token)
}

// writeShareErr 输出 JSON（默认）或 HTML 错误页。
func (s *Server) writeShareErr(w http.ResponseWriter, htmlMode bool, status int, code, message string) {
	if !htmlMode {
		writeError(w, code, message, status)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'")
	w.WriteHeader(status)
	_ = shareErrTmpl.Execute(w, struct {
		Title   string
		Message string
		Status  int
	}{
		Title:   "分享不可用",
		Message: message,
		Status:  status,
	})
}

// shareCookieName 是解锁 Cookie 名：xs_u_<token 前 8 位>。
func shareCookieName(token string) string {
	t := token
	if len(t) > 8 {
		t = t[:8]
	}
	return "xs_u_" + t
}

func (s *Server) shareUnlocked(r *http.Request, token string) bool {
	c, err := r.Cookie(shareCookieName(token))
	if err != nil || c.Value == "" {
		return false
	}
	return s.auth.VerifyShareCookie(token, c.Value)
}

func (s *Server) setShareUnlocked(w http.ResponseWriter, r *http.Request, token string) {
	http.SetCookie(w, &http.Cookie{
		Name:     shareCookieName(token),
		Value:    s.auth.ShareCookieValue(token),
		Path:     "/s/" + token + "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.cookieSecure(r), // 与登录 Cookie 同理：回环 http 调试不加 Secure
		MaxAge:   shareCookieTTL,
		Expires:  s.now().Add(shareCookieTTL * time.Second),
	})
}

// auditAccess 记录公开访问（token 前 8 位 + 是否解锁 + kind，不记完整 token/query）。
func (s *Server) auditAccess(r *http.Request, sh *share.Share, kind string, unlocked bool) {
	s.auditf("event=share.access token=%s kind=%s unlocked=%t ip=%s",
		share.Token8(sh.Token), kind, unlocked, clientIP(r))
}

// handleShareMeta 实现 GET /s/<token>/meta。
func (s *Server) handleShareMeta(w http.ResponseWriter, r *http.Request) {
	sh, unlocked := s.resolveShare(w, r, false)
	if sh == nil {
		return
	}
	s.auditAccess(r, sh, "meta", unlocked)
	var expires any
	if sh.ExpiresAt != "" {
		expires = sh.ExpiresAt
	}
	locked := sh.HasPassword() && !unlocked
	payload := map[string]any{
		"expiresAt":   expires,
		"hasPassword": sh.HasPassword(),
		"locked":      locked,
		"maxZipBytes": maxShareZipBytes,
	}
	// 锁定状态下不泄露文件名/大小/是否目录：拿到链接的人先过密码这一关。
	if !locked {
		payload["name"] = sh.Name
		payload["isDir"] = sh.IsDir
		payload["size"] = sh.Size
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleShareDownload 实现 GET /s/<token>/download（单文件；支持 Range/206）。
func (s *Server) handleShareDownload(w http.ResponseWriter, r *http.Request) {
	sh, unlocked := s.resolveShare(w, r, false)
	if sh == nil {
		return
	}
	s.auditAccess(r, sh, "download", unlocked)
	if sh.HasPassword() && !unlocked {
		writeError(w, codeForbidden, "分享已加密，请先解锁", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	target, err := s.resolveSharePath(ctx, sh, r.URL.Query().Get("path"))
	if err != nil {
		s.writeSharePathErr(w, r, err)
		return
	}
	entry, err := s.drv.Stat(ctx, target)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if entry.IsDir {
		writeError(w, codeInvalid, "目录请使用打包下载", http.StatusBadRequest)
		return
	}
	s.serveDownload(w, r, target)
}

// handleShareZip 实现 GET /s/<token>/zip：目录/单文件都可以打包下载。
func (s *Server) handleShareZip(w http.ResponseWriter, r *http.Request) {
	sh, unlocked := s.resolveShare(w, r, false)
	if sh == nil {
		return
	}
	s.auditAccess(r, sh, "zip", unlocked)
	if sh.HasPassword() && !unlocked {
		writeError(w, codeForbidden, "分享已加密，请先解锁", http.StatusUnauthorized)
		return
	}
	ctx := r.Context()
	target, err := s.resolveSharePath(ctx, sh, r.URL.Query().Get("path"))
	if err != nil {
		s.writeSharePathErr(w, r, err)
		return
	}
	plan, err := buildZipPlan(ctx, s.drv, []string{target}, s.cfg.Limits.ZipMaxEntries)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	var total int64
	for _, item := range plan {
		total += item.Size
	}
	if total > maxShareZipBytes {
		writeError(w, codeLimit, "打包体积超过分享上限（8 GiB）", http.StatusRequestEntityTooLarge)
		return
	}
	name := pathutil.Base(target)
	if name == "" {
		name = sh.Name
	}
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", pathutil.ContentDisposition(name+".zip"))
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if werr := writeZip(ctx, w, s.drv, plan); werr != nil {
		s.log.Printf("share-zip-aborted token=%s entries=%d err=%v", share.Token8(sh.Token), len(plan), werr)
	}
}

// handleShareUnlock 实现 POST /s/<token>/unlock。
// JSON 请求回 JSON；表单请求（HTML 页面）成功 303 回页面、失败 401 回显错误页。
func (s *Server) handleShareUnlock(w http.ResponseWriter, r *http.Request) {
	sh, _ := s.resolveShare(w, r, false)
	if sh == nil {
		return
	}
	htmlMode := !isJSONRequest(r)
	ip := clientIP(r)

	if !s.unlockLimiter.Allow(ip) {
		s.writeShareErr(w, htmlMode, http.StatusTooManyRequests, codeRate, "密码尝试过于频繁，请 5 分钟后再试")
		return
	}
	if !sh.HasPassword() {
		s.finishShareUnlock(w, r, sh, htmlMode)
		return
	}
	password, err := readUnlockPassword(w, r)
	if err != nil {
		s.writeShareErr(w, htmlMode, http.StatusBadRequest, codeInvalid, "请求体不是合法 JSON")
		return
	}
	if !share.VerifyPassword(sh.PassSalt, sh.PassHash, password) {
		s.unlockLimiter.Fail(ip)
		s.writeShareErr(w, htmlMode, http.StatusUnauthorized, codeAuth, "密码错误")
		return
	}
	s.unlockLimiter.Reset(ip)
	s.finishShareUnlock(w, r, sh, htmlMode)
}

func (s *Server) finishShareUnlock(w http.ResponseWriter, r *http.Request, sh *share.Share, htmlMode bool) {
	s.setShareUnlocked(w, r, sh.Token)
	if htmlMode {
		http.Redirect(w, r, "/s/"+sh.Token+"/", http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func isJSONRequest(r *http.Request) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "application/json")
}

func readUnlockPassword(w http.ResponseWriter, r *http.Request) (string, error) {
	if isJSONRequest(r) {
		var body struct {
			Password string `json:"password"`
		}
		if err := decodeJSONBody(w, r, &body); err != nil {
			return "", err
		}
		return body.Password, nil
	}
	if err := r.ParseForm(); err != nil {
		return "", err
	}
	return r.PostFormValue("password"), nil
}

// resolveSharePath 解析 ?path=（相对分享根）并校验越界/存在性。
func (s *Server) resolveSharePath(ctx context.Context, sh *share.Share, rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	if !sh.IsDir {
		// 单文件分享只允许空路径或同名 basename。
		if rel == "" || rel == pathutil.Base(sh.Path) {
			return sh.Path, nil
		}
		return "", errShareEscaped
	}
	root := pathutil.EnsureDir(sh.Path)
	if rel == "" || rel == "." || rel == "./" {
		return root, nil
	}
	if strings.HasPrefix(rel, "/") || strings.ContainsRune(rel, 0) || strings.ContainsRune(rel, '\\') || len(rel) > pathutil.MaxPathBytes {
		return "", errShareEscaped
	}
	clean, err := pathutil.Clean(root + rel)
	if err != nil {
		return "", errShareEscaped
	}
	// 前缀校验（root 带尾斜杠）：防止 ../ 折回兄弟目录。
	if !strings.HasPrefix(clean+"/", root) {
		return "", errShareEscaped
	}
	if _, serr := s.drv.Stat(ctx, clean); serr != nil {
		if errors.Is(serr, driver.ErrInvalid) {
			return "", errShareEscaped // 本地驱动对符号链接返回 ErrInvalid
		}
		return "", serr
	}
	return clean, nil
}

func (s *Server) writeSharePathErr(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errShareEscaped) {
		writeError(w, codeForbidden, "分享内路径非法", http.StatusForbidden)
		return
	}
	s.writeErr(w, r, err)
}

// shareListEntry 是 GET /s/<t>/list 的条目；Path/Href 一律相对分享根（不泄露服务器路径）。
type shareListEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"isDir"`
	Size  int64  `json:"size"`
	Mtime string `json:"mtime"`
	Kind  string `json:"kind"`
	Path  string `json:"path"`
	// Href 只给 HTML 模板用（不序列化）。
	Href string `json:"-"`
}

// shareCrumb 是分享内浏览的面包屑；根 crumb 的 Path 为空串。
type shareCrumb struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Href string `json:"-"`
}

// shareListing 是 GET /s/<t>/list 的响应体。
type shareListing struct {
	Path      string           `json:"path"`
	Entries   []shareListEntry `json:"entries"`
	Truncated bool             `json:"truncated"`
	Crumbs    []shareCrumb     `json:"crumbs"`
}

// buildShareListing 列出分享内某目录（rel 为空 = 分享根）。所有返回路径相对分享根。
func (s *Server) buildShareListing(ctx context.Context, sh *share.Share, rel string) (*shareListing, error) {
	target, err := s.resolveSharePath(ctx, sh, rel)
	if err != nil {
		return nil, err
	}
	rootAbs := pathutil.EnsureDir(sh.Path)
	curRel := ""
	if target != rootAbs && target != strings.TrimSuffix(rootAbs, "/") {
		curRel = strings.TrimPrefix(target, rootAbs)
		if !strings.HasSuffix(curRel, "/") {
			curRel += "/"
		}
	}
	entries, err := s.drv.List(ctx, target)
	if err != nil {
		return nil, err
	}
	out := make([]shareListEntry, 0, len(entries))
	for _, e := range entries {
		relPath := strings.TrimPrefix(e.Path, rootAbs)
		if relPath == "" || strings.HasPrefix(relPath, "/") || relPath == e.Path {
			continue // 防御：拿不到相对路径就不列
		}
		out = append(out, shareListEntry{
			Name:  e.Name,
			IsDir: e.IsDir,
			Size:  e.Size,
			Mtime: e.Mtime,
			Kind:  e.Kind,
			Path:  relPath,
			Href:  shareEntryHref(sh.Token, relPath, e.IsDir),
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a == b {
			return out[i].Name < out[j].Name
		}
		return a < b
	})
	truncated := false
	if len(out) > maxShareListEntries {
		out = out[:maxShareListEntries]
		truncated = true
	}
	return &shareListing{
		Path:      curRel,
		Entries:   out,
		Truncated: truncated,
		Crumbs:    buildShareCrumbs(sh, curRel),
	}, nil
}

// shareEntryHref 生成条目链接：目录进 ?path=，文件走 download?path=。
func shareEntryHref(token, rel string, isDir bool) string {
	if isDir {
		return "/s/" + token + "/?path=" + url.QueryEscape(rel)
	}
	return "/s/" + token + "/download?path=" + url.QueryEscape(rel)
}

// buildShareCrumbs 生成「分享根 → … → 当前目录」的纯链接面包屑。
func buildShareCrumbs(sh *share.Share, curRel string) []shareCrumb {
	crumbs := []shareCrumb{{Name: sh.Name, Path: "", Href: "/s/" + sh.Token + "/"}}
	trimmed := strings.TrimSuffix(curRel, "/")
	if trimmed == "" {
		return crumbs
	}
	cum := ""
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" {
			continue
		}
		cum += seg + "/"
		crumbs = append(crumbs, shareCrumb{
			Name: seg,
			Path: cum,
			Href: "/s/" + sh.Token + "/?path=" + url.QueryEscape(cum),
		})
	}
	return crumbs
}

// writeShareListErr 把浏览目录的错误映射成契约错误（HTML 模式给错误页）。
func (s *Server) writeShareListErr(w http.ResponseWriter, r *http.Request, err error, htmlMode bool) {
	switch {
	case errors.Is(err, errShareEscaped):
		s.writeShareErr(w, htmlMode, http.StatusForbidden, codeForbidden, "分享内路径非法")
	case errors.Is(err, driver.ErrNotFound):
		s.writeShareErr(w, htmlMode, http.StatusNotFound, codeNotFound, "路径不存在")
	case errors.Is(err, driver.ErrInvalid):
		s.writeShareErr(w, htmlMode, http.StatusBadRequest, codeInvalid, "目标不是目录")
	default:
		s.writeShareErr(w, htmlMode, http.StatusInternalServerError, codeIO, "读取目录失败")
	}
}

// handleShareBrowse 实现 GET /s/<token>/list（v2 分享内浏览）。
func (s *Server) handleShareBrowse(w http.ResponseWriter, r *http.Request) {
	sh, unlocked := s.resolveShare(w, r, false)
	if sh == nil {
		return
	}
	s.auditAccess(r, sh, "list", unlocked)
	if sh.HasPassword() && !unlocked {
		writeError(w, codeForbidden, "分享已加密，请先解锁", http.StatusUnauthorized)
		return
	}
	if !sh.IsDir {
		writeError(w, codeInvalid, "单文件分享不支持浏览", http.StatusBadRequest)
		return
	}
	listing, err := s.buildShareListing(r.Context(), sh, r.URL.Query().Get("path"))
	if err != nil {
		s.writeShareListErr(w, r, err, false)
		return
	}
	writeJSON(w, http.StatusOK, listing)
}

// handleSharePage 实现 GET /s/<token>/（服务端渲染 HTML，零外链零 JS）。
//
// 目录分享：面包屑 + 列表（?path= 指定子目录）+「打包下载本目录」；
// 单文件分享：保持 v1 的单一下载按钮。
func (s *Server) handleSharePage(w http.ResponseWriter, r *http.Request) {
	sh, unlocked := s.resolveShare(w, r, true)
	if sh == nil {
		return
	}
	if r.URL.Path != "/s/"+sh.Token+"/" {
		s.writeShareErr(w, true, http.StatusNotFound, codeNotFound, "分享不存在或已撤销")
		return
	}
	locked := sh.HasPassword() && !unlocked
	if sh.IsDir && !locked {
		listing, err := s.buildShareListing(r.Context(), sh, r.URL.Query().Get("path"))
		if err != nil {
			s.writeShareListErr(w, r, err, true)
			return
		}
		s.renderSharePage(w, r, sh, unlocked, "", listing)
		return
	}
	s.renderSharePage(w, r, sh, unlocked, "", nil)
}

func (s *Server) renderSharePage(w http.ResponseWriter, r *http.Request, sh *share.Share, unlocked bool, errMsg string, listing *shareListing) {
	locked := sh.HasPassword() && !unlocked
	pageName := sh.Name
	sizeText := humanSize(sh.Size)
	if locked {
		// 加密分享在解锁前不显示文件名/大小（只有持有密码的人能看到）。
		pageName = "已加密的分享"
		sizeText = ""
	}
	data := sharePageData{
		Token:       sh.Token,
		Name:        pageName,
		IsDir:       sh.IsDir,
		SizeText:    sizeText,
		ExpiresText: shareExpiresText(sh.ExpiresAt),
		Locked:      locked,
		Error:       errMsg,
	}
	if listing != nil && !locked {
		data.Entries = listing.Entries
		data.Crumbs = listing.Crumbs
		data.Truncated = listing.Truncated
		data.Path = listing.Path
		data.ZipHref = "/s/" + sh.Token + "/zip"
		if listing.Path != "" {
			data.ZipHref += "?path=" + url.QueryEscape(listing.Path)
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.WriteHeader(http.StatusOK)
	_ = sharePageTmpl.Execute(w, data)
}

func humanSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	f := float64(n)
	for i := 0; i < len(units); i++ {
		f /= 1024
		if f < 1024 || i == len(units)-1 {
			return fmt.Sprintf("%.1f %s", f, units[i])
		}
	}
	return fmt.Sprintf("%d B", n)
}

func shareExpiresText(expiresAt string) string {
	if expiresAt == "" {
		return "永久有效"
	}
	t, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return "有效期未知"
	}
	now := time.Now().UTC()
	if !t.After(now) {
		return "已过期"
	}
	// 机器时钟可能是任何时区，所以除了 UTC 绝对时间，再给一个「还剩多久」——
	// 相对时间与时区无关，对方一眼就知道还能不能用。
	return "有效期至 " + t.UTC().Format("2006-01-02 15:04 UTC") + "（还剩 " + humanLeft(t.Sub(now)) + "）"
}

func humanLeft(d time.Duration) string {
	if d >= 24*time.Hour {
		days := int(d / (24 * time.Hour))
		hours := int((d % (24 * time.Hour)) / time.Hour)
		if hours == 0 {
			return fmt.Sprintf("%d 天", days)
		}
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	}
	if d >= time.Hour {
		return fmt.Sprintf("%d 小时", int(d/time.Hour))
	}
	minutes := int(d / time.Minute)
	if minutes < 1 {
		minutes = 1
	}
	return fmt.Sprintf("%d 分钟", minutes)
}

// sharePageData 是分享页模板数据（html/template 自动转义，零注入面）。
type sharePageData struct {
	Token       string
	Name        string
	IsDir       bool
	SizeText    string
	ExpiresText string
	Locked      bool
	Error       string
	// v2：目录分享的浏览视图
	Path      string
	Entries   []shareListEntry
	Crumbs    []shareCrumb
	Truncated bool
	ZipHref   string
}

// 分享页样式：暗色为主，跟随 prefers-color-scheme 切亮色；全部内联。
const sharePageCSS = `
:root{color-scheme:dark}
*{box-sizing:border-box}
body{margin:0;min-height:100vh;display:flex;align-items:center;justify-content:center;
 background:#0f1115;color:#e6e8ee;font:15px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI",
 "PingFang SC","Microsoft YaHei",sans-serif;padding:24px}
.card{width:100%;max-width:560px;background:#171a21;border:1px solid #262b36;border-radius:14px;
 padding:28px;box-shadow:0 10px 40px rgba(0,0,0,.35)}
.brand{font-size:12px;letter-spacing:.12em;color:#7d8698;text-transform:uppercase;margin-bottom:18px}
h1{font-size:20px;line-height:1.35;margin:0 0 8px;word-break:break-all}
.meta{color:#9aa4b5;font-size:13px;margin:0 0 22px}
.meta .dot{margin:0 6px;color:#4a5261}
.btn{display:inline-block;background:#3b6cf6;color:#fff;text-decoration:none;border:0;border-radius:10px;
 padding:12px 22px;font-size:15px;cursor:pointer}
.btn:hover{background:#4b7bff}
.btn:disabled{opacity:.5;cursor:not-allowed}
form{margin:0}
label{display:block;color:#9aa4b5;font-size:13px;margin-bottom:8px}
input[type=password]{width:100%;padding:12px 14px;border-radius:10px;border:1px solid #2f3543;
 background:#0f1115;color:#e6e8ee;font-size:15px;outline:none}
input[type=password]:focus{border-color:#3b6cf6}
.err{color:#ff6b6b;font-size:13px;margin:10px 0 0}
.row{display:flex;gap:10px;align-items:center;margin-top:12px}
.row .btn{flex:1;text-align:center}
.crumbs{font-size:13px;color:#9aa4b5;margin:0 0 14px;word-break:break-all}
.crumbs a{color:#9aa4b5;text-decoration:none}
.crumbs a:hover{color:#e6e8ee;text-decoration:underline}
.crumbs .sep{margin:0 6px;color:#4a5261}
.files{list-style:none;margin:0;padding:0;border-top:1px solid #262b36}
.files li{display:flex;justify-content:space-between;gap:12px;align-items:center;
 padding:10px 2px;border-bottom:1px solid #262b36}
.files a{color:#e6e8ee;text-decoration:none;word-break:break-all}
.files a:hover{color:#8fb0ff}
.files .sz{color:#7d8698;font-size:12px;white-space:nowrap}
.empty{color:#7d8698;font-size:13px;margin:14px 0 0}
footer{margin-top:22px;color:#5b6474;font-size:12px}
@media (prefers-color-scheme:light){
 :root{color-scheme:light}
 body{background:#f4f6fa;color:#1b1f27}
 .card{background:#fff;border-color:#e3e7ef;box-shadow:0 8px 30px rgba(20,30,60,.08)}
 .meta,label,.crumbs,.crumbs a,.files .sz,.empty{color:#5a6474}
 .crumbs a:hover,.files a:hover{color:#2b4fd8}
 .files,.files li{border-color:#e9edf4}
 .files a{color:#1b1f27}
 input[type=password]{background:#fff;border-color:#d6dbe6;color:#1b1f27}
 footer{color:#8a93a3}
}
`

var sharePageTmpl = template.Must(template.New("share-page").Funcs(template.FuncMap{
	"human": humanSize,
}).Parse(`<!doctype html>
<html lang="zh-CN"><head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow">
<title>{{.Name}} · 云匣 XDrive</title>
<style>` + sharePageCSS + `</style>
</head><body>
<main class="card">
<div class="brand">云匣 XDrive · 只读分享</div>
<h1>{{.Name}}</h1>
<p class="meta">
{{if .Locked}}加密分享<span class="dot">·</span>{{else}}{{if .IsDir}}文件夹{{else}}{{.SizeText}}{{end}}<span class="dot">·</span>{{end}}{{.ExpiresText}}
</p>
{{if .Locked}}
<form method="post" action="/s/{{.Token}}/unlock">
<label for="password">此分享已加密，请输入密码</label>
<input id="password" name="password" type="password" autocomplete="current-password" required autofocus>
{{if .Error}}<p class="err">{{.Error}}</p>{{end}}
<div class="row"><button class="btn" type="submit">解锁</button></div>
</form>
{{else}}
{{if .IsDir}}
{{if .Crumbs}}<nav class="crumbs">{{range $i, $c := .Crumbs}}{{if $i}}<span class="sep">›</span>{{end}}<a href="{{$c.Href}}">{{$c.Name}}</a>{{end}}</nav>{{end}}
<p><a class="btn" href="{{.ZipHref}}">打包下载本目录 ZIP</a></p>
{{if .Entries}}
<ul class="files">
{{range .Entries}}<li><a href="{{.Href}}">{{.Name}}</a><span class="sz">{{if .IsDir}}目录{{else}}{{human .Size}}{{end}}</span></li>
{{end}}</ul>
{{if .Truncated}}<p class="empty">仅显示前 2000 项，请用 ZIP 打包下载。</p>{{end}}
{{else}}<p class="empty">空目录</p>{{end}}
{{else}}
<p><a class="btn" href="/s/{{.Token}}/download">下载文件</a></p>
{{end}}
{{end}}
<footer>该链接只读，由分享者控制有效期与访问密码。</footer>
</main>
</body></html>`))

var shareErrTmpl = template.Must(template.New("share-error").Parse(`<!doctype html>
<html lang="zh-CN"><head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex,nofollow">
<title>{{.Title}} · 云匣 XDrive</title>
<style>` + sharePageCSS + `</style>
</head><body>
<main class="card">
<div class="brand">云匣 XDrive · 只读分享</div>
<h1>{{.Title}}</h1>
<p class="meta">{{.Message}}（HTTP {{.Status}}）</p>
<footer>如果这是别人发给你的链接，请联系分享者确认。</footer>
</main>
</body></html>`))
