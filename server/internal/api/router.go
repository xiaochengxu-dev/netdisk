// Package api 实现 docs/API.md 的 HTTP 契约：路由、中间件、各端点 handler。
//
// 中间件顺序（外 → 内）：
//
//	recover → access log → 安全头 → 鉴权 → CSRF(X-XD-Request) → routes
//
// 所有 API 响应都带 Cache-Control: no-store；写请求必须带 X-XD-Request: 1。
package api

import (
	"crypto/ed25519"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"xdrive/internal/auth"
	"xdrive/internal/config"
	"xdrive/internal/driver"
	"xdrive/internal/share"
)

// Options 是构造 API 服务的参数。
type Options struct {
	Config  *config.Config
	Driver  driver.Driver
	Auth    *auth.Manager
	Uploads *UploadManager
	Shares  *share.Store
	Logger  *log.Logger
	Version string
	BuildID string
	// WebDir 非空时，同一个进程顺带把前端静态站发在 `/`（插件形态：同源就没有 CORS/混合内容问题）。
	WebDir string
	// PersistPassword 在 setup 成功后把密码哈希落盘（插件形态写 `<state>/auth.json`）。
	PersistPassword func(hash string) error
	// Now 可注入时钟（测试用）。
	Now func() time.Time
}

// Server 持有一次进程生命周期内的全部依赖。
type Server struct {
	cfg     *config.Config
	drv     driver.Driver
	auth    *auth.Manager
	limiter *auth.Limiter
	uploads *UploadManager
	shares  *share.Store
	log     *log.Logger
	version string
	buildID string
	started time.Time
	now     func() time.Time

	// 公开分享端点：60 次/分钟/IP；解锁失败 5 次/5 分钟/IP。
	publicLimiter *auth.Limiter
	unlockLimiter *auth.Limiter
	// setup 限速：5 次/5 分钟/IP（与登录同档）。
	setupLimiter *auth.Limiter
	// 插件形态：非空时把前端静态站发在 `/`。
	webDir string
	// setup 成功后落盘（nil = 只留在内存，测试用）。
	persistPassword func(string) error

	// 壳会话（XShell v0.7）：非空 = 认壳转发的 X-Shell-Session 票据。
	shellPub   ed25519.PublicKey
	shellSvcID string
}

// New 组装服务；Uploads/Shares 为 nil 时按 config 自动创建。
func New(o Options) (*Server, error) {
	if o.Config == nil {
		return nil, errors.New("api: 缺少配置")
	}
	if o.Driver == nil {
		return nil, errors.New("api: 缺少存储驱动")
	}
	if o.Auth == nil {
		return nil, errors.New("api: 缺少鉴权管理器")
	}
	logger := o.Logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	uploads := o.Uploads
	if uploads == nil {
		dir := filepath.Join(o.Config.Local.Root, ".uploads")
		var err error
		uploads, err = NewUploadManager(dir, o.Config.Limits.ChunkBytes, o.Config.Limits.MaxFileBytes)
		if err != nil {
			return nil, err
		}
	}
	shares := o.Shares
	if shares == nil {
		var err error
		shares, err = share.Open(o.Config.State.Dir, func(format string, args ...any) {
			logger.Printf(format, args...)
		})
		if err != nil {
			return nil, err
		}
	}
	s := &Server{
		cfg:           o.Config,
		drv:           o.Driver,
		auth:          o.Auth,
		limiter:       auth.NewLimiter(5, 5*time.Minute),
		uploads:       uploads,
		shares:        shares,
		log:           logger,
		version:       o.Version,
		buildID:       o.BuildID,
		started:       now(),
		now:           now,
		publicLimiter: auth.NewLimiter(60, time.Minute),
		unlockLimiter: auth.NewLimiter(5, 5*time.Minute),
		setupLimiter:  auth.NewLimiter(5, 5*time.Minute),
		webDir:        strings.TrimSpace(o.WebDir),

		persistPassword: o.PersistPassword,
	}
	// 壳会话：环境变量给了公钥就打开；格式不对直接报错（插件启动失败比静默回落密码更显眼）。
	pub, err := decodeShellPubKey(o.Config.Auth.ShellPubKey)
	if err != nil {
		return nil, err
	}
	svcID := strings.TrimSpace(o.Config.Auth.ShellSvcID)
	// 两个必须成对：只有公钥没有 id 就没法校验票据里的 svc，宁可当作没配置（回落密码页），不猜。
	if len(pub) > 0 && svcID == "" {
		return nil, errors.New("api: 收到 XSHELL_SVC_PUBKEY 但没有 XSHELL_SVC_ID，拒绝开启壳会话")
	}
	s.shellPub = pub
	s.shellSvcID = svcID
	return s, nil
}

// Uploads 暴露上传管理器（main 用它做启动清理与定时清理）。
func (s *Server) Uploads() *UploadManager { return s.uploads }

// Shares 暴露分享存储（main/测试用）。
func (s *Server) Shares() *share.Store { return s.shares }

// Handler 返回挂好中间件的 http.Handler。
//
// /api/* 走「鉴权 + CSRF」，/s/* 是公开只读端点（无会话、无 CSRF 头），
// 但两者共享 recover/访问日志/安全头/no-store。
func (s *Server) Handler() http.Handler {
	apiHandler := s.withAuth(s.withCSRF(s.routes()))

	root := http.NewServeMux()
	root.Handle("/api/", apiHandler)
	root.Handle("/s/", s.publicRoutes())
	// 插件形态：`-web <dir>` 时把前端也发出来；/api/ 与 /s/ 的模式更具体，仍然优先。
	if s.webDir != "" {
		root.Handle("/", staticHandler(s.webDir))
	}

	var h http.Handler = root
	// 预检要跑在鉴权之前：OPTIONS 不带会话与 X-XD-Request 头，鉴权会直接 401。
	h = s.withCORS(h)
	h = s.withSecurityHeaders(h)
	h = s.withAccessLog(h)
	h = s.withRecover(h)
	return h
}

func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// 会话
	mux.HandleFunc("POST /api/setup", s.handleSetup)
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("POST /api/logout", s.handleLogout)
	mux.HandleFunc("GET /api/me", s.handleMe)
	mux.HandleFunc("GET /api/healthz", s.handleHealthz)
	// v0.4.0：存储设置（只改"存哪儿"，凭据由 XShell 的凭据档案注入）。
	mux.HandleFunc("GET /api/storage", s.handleStorageGet)
	mux.HandleFunc("PUT /api/storage", s.handleStoragePut)
	mux.HandleFunc("GET /api/storage/buckets", s.handleStorageBuckets)

	// 浏览
	mux.HandleFunc("GET /api/list", s.handleList)
	mux.HandleFunc("GET /api/stat", s.handleStat)
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/text", s.handleText)

	// 变更
	mux.HandleFunc("POST /api/mkdir", s.handleMkdir)
	mux.HandleFunc("POST /api/rename", s.handleRename)
	mux.HandleFunc("POST /api/move", s.handleMove)
	mux.HandleFunc("POST /api/copy", s.handleCopy)
	mux.HandleFunc("POST /api/delete", s.handleDelete)

	// 回收站
	mux.HandleFunc("GET /api/trash", s.handleTrashList)
	mux.HandleFunc("POST /api/trash/restore", s.handleTrashRestore)
	mux.HandleFunc("POST /api/trash/purge", s.handleTrashPurge)

	// 下载 / 打包
	mux.HandleFunc("GET /api/link", s.handleLink)
	mux.HandleFunc("GET /api/download", s.handleDownload)
	mux.HandleFunc("POST /api/zip", s.handleZip)

	// 上传（分片）
	mux.HandleFunc("POST /api/upload/begin", s.handleUploadBegin)
	mux.HandleFunc("PUT /api/upload/part", s.handleUploadPart)
	mux.HandleFunc("GET /api/upload/status", s.handleUploadStatus)
	mux.HandleFunc("POST /api/upload/finish", s.handleUploadFinish)
	mux.HandleFunc("DELETE /api/upload", s.handleUploadCancel)

	// 分享链接（owner 侧；公开侧在 /s/，见 share_public.go）
	mux.HandleFunc("POST /api/share", s.handleShareCreate)
	mux.HandleFunc("GET /api/share", s.handleShareList)
	mux.HandleFunc("PATCH /api/share", s.handleSharePatch)
	mux.HandleFunc("DELETE /api/share", s.handleShareRevoke)

	// 未匹配的 /api/* 也走契约错误体（否则 Go 默认返回 text/plain 404）。
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, "ENOTFOUND", "接口不存在: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	})

	return mux
}

func (s *Server) withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				// 绝不把 panic 内容带给客户端，只进日志。
				s.log.Printf("panic method=%s path=%s err=%v", r.Method, redactLogPath(r.URL.Path), rec)
				writeError(w, "EIO", "服务内部错误", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// statusWriter 记录状态码与字节数，供访问日志使用；同时透传 Flush（ZIP 流式）。
type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += int64(n)
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) withAccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		// 只记路径与状态，不记 query/body/Cookie（可能含路径与凭据）。
		// /s/<token>/… 只保留 token 前 8 位（契约：日志里不许出现完整 token）。
		s.log.Printf("access t=%s method=%s path=%s status=%d bytes=%d dur=%s ip=%s",
			start.UTC().Format(time.RFC3339), r.Method, redactLogPath(r.URL.Path), sw.status,
			sw.bytes, time.Since(start).Round(time.Millisecond).String(), clientIP(r))
	})
}

// redactLogPath 把 /s/<token>/… 的 token 截到前 8 位。
func redactLogPath(p string) string {
	if !strings.HasPrefix(p, "/s/") {
		return p
	}
	rest := strings.TrimPrefix(p, "/s/")
	i := strings.IndexByte(rest, '/')
	if i <= 0 {
		return p
	}
	tok := rest[:i]
	if len(tok) > 8 {
		tok = tok[:8] + "…"
	}
	return "/s/" + tok + rest[i:]
}

func (s *Server) withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		if strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/s/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login", "/api/healthz", "/api/setup":
			next.ServeHTTP(w, r)
			return
		}
		// 短签名下载：无会话也能进 handler（由 handler 校验路径 + 过期）。
		if signedDownloadRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		// 壳会话（XShell v0.7）：本 App 经壳转发来的请求，票据验签通过即视为已登录。
		if s.shellSessionTrusted(r) {
			next.ServeHTTP(w, r)
			return
		}
		token := s.sessionToken(r)
		if token == "" {
			writeError(w, "EAUTH", "未登录", http.StatusUnauthorized)
			return
		}
		if _, verr := s.auth.Verify(token); verr != nil {
			msg := "会话已过期，请重新登录"
			if errors.Is(verr, auth.ErrInvalid) {
				msg = "会话无效，请重新登录"
			}
			writeError(w, "EAUTH", msg, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sessionToken 取会话：`Authorization: Bearer` 优先（跨站），否则 Cookie（同源）。
func (s *Server) sessionToken(r *http.Request) string {
	if h := strings.TrimSpace(r.Header.Get("Authorization")); h != "" {
		if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
			return strings.TrimSpace(h[7:])
		}
	}
	if c, err := r.Cookie(auth.CookieName); err == nil {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

// signedDownloadRequest 是否是「带 st 的单文件下载」（唯一无需会话的 GET 写面）。
func signedDownloadRequest(r *http.Request) bool {
	if r.Method != http.MethodGet || r.URL.Path != "/api/download" {
		return false
	}
	q := r.URL.Query()
	return q.Get("st") != "" && q.Get("exp") != ""
}

func (s *Server) withCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
			if strings.TrimSpace(r.Header.Get("X-XD-Request")) != "1" {
				writeError(w, "EFORBIDDEN", "缺少 X-XD-Request: 1 头", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// cookieSecure 判断是否给会话 Cookie 加 Secure。
// 仅当请求来自回环地址的明文 http（本地调试）时不加，其余一律加。
func (s *Server) cookieSecure(r *http.Request) bool {
	if r.Header.Get("X-Forwarded-Proto") == "https" || r.TLS != nil {
		return true
	}
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return false
	}
	return true
}

// clientIP 优先取反代头（nginx 会写 X-Real-IP），否则用连接地址。
// 只用于登录限速，不用于鉴权。
func clientIP(r *http.Request) string {
	if v := strings.TrimSpace(r.Header.Get("X-Real-IP")); v != "" {
		return v
	}
	if v := r.Header.Get("X-Forwarded-For"); v != "" {
		if i := strings.IndexByte(v, ','); i > 0 {
			v = v[:i]
		}
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
