// HTTP 契约实现（docs/LOCALCACHE.md §3）：
//
//	GET    /health                         服务与缓存状态
//	GET    /file?path=                     命中 → 200 + X-Cache: hit + Content-*
//	PUT    /file?path=&mtime=              body 原始字节；超 max-file → 413，不落盘
//	DELETE /file?path=                     幂等，不存在也算成功
//	GET    /status                         entries/bytes/maxBytes/dir
//	POST   /purge                          只清本服务创建的缓存文件
//
// 所有响应都带 Cache-Control: no-store 与 X-Content-Type-Options: nosniff；
// 访问日志只记方法/路径/状态/字节数/耗时，绝不打印 query、请求体或响应体。
package localcache

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

// 契约错误码（与 docs/API.md §0 同一套语义）。
const (
	codeNotFound = "ENOTFOUND"
	codeInvalid  = "EINVAL"
	codeLimit    = "ELIMIT"
	codeIO       = "EIO"
)

type errorEnvelope struct {
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type putResponse struct {
	OK      bool  `json:"ok"`
	Bytes   int64 `json:"bytes"`
	Entries int   `json:"entries"`
	Evicted int   `json:"evicted"`
}

type okResponse struct {
	OK bool `json:"ok"`
}

type healthResponse struct {
	OK           bool   `json:"ok"`
	Version      string `json:"version"`
	Entries      int    `json:"entries"`
	Bytes        int64  `json:"bytes"`
	MaxBytes     int64  `json:"maxBytes"`
	MaxFileBytes int64  `json:"maxFileBytes"`
}

type statusResponse struct {
	Entries  int    `json:"entries"`
	Bytes    int64  `json:"bytes"`
	MaxBytes int64  `json:"maxBytes"`
	Dir      string `json:"dir"`
}

// Handler 是 xdrive-locald 的 HTTP 入口。
type Handler struct {
	store   *Store
	version string
	log     *log.Logger
}

// NewHandler 组装路由与中间件；logger 为 nil 时丢弃日志。
func NewHandler(store *Store, version string, logger *log.Logger) http.Handler {
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	h := &Handler{store: store, version: version, log: logger}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", h.handleHealth)
	mux.HandleFunc("GET /status", h.handleStatus)
	mux.HandleFunc("GET /file", h.handleFileGet)
	mux.HandleFunc("PUT /file", h.handleFilePut)
	mux.HandleFunc("DELETE /file", h.handleFileDelete)
	mux.HandleFunc("POST /purge", h.handlePurge)
	mux.HandleFunc("/", h.handleUnknown)

	return h.withNoStore(h.withRecover(h.withAccessLog(mux)))
}

func (h *Handler) handleFileGet(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("path")
	if err := validatePath(raw); err != nil {
		writeError(w, codeInvalid, err.Error(), http.StatusBadRequest)
		return
	}

	f, ent, err := h.store.Get(raw)
	if err != nil {
		switch {
		case errors.Is(err, ErrNotFound):
			writeError(w, codeNotFound, "本地缓存未命中", http.StatusNotFound)
		case errors.Is(err, ErrInvalid):
			writeError(w, codeInvalid, err.Error(), http.StatusBadRequest)
		default:
			h.log.Printf("cache: get path=%s err=%v", raw, err)
			writeError(w, codeIO, "读取本地缓存失败", http.StatusInternalServerError)
		}
		return
	}
	defer f.Close()

	hdr := w.Header()
	// 命中标记：页面据此判断不用回源（docs/LOCALCACHE.md §4）。
	hdr.Set("X-Cache", "hit")
	hdr.Set("Content-Type", contentType(ent.Path))
	hdr.Set("Content-Length", strconv.FormatInt(ent.Size, 10))
	hdr.Set("ETag", `"`+ent.ETag+`"`)
	hdr.Set("Last-Modified", ent.Mtime.UTC().Format(http.TimeFormat))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, f); err != nil {
		// 客户端提前断开很常见：记一行即可，响应已经发出，不能再写。
		h.log.Printf("cache: stream path=%s err=%v", ent.Path, err)
	}
}

func (h *Handler) handleFilePut(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	raw := q.Get("path")
	if err := validatePath(raw); err != nil {
		writeError(w, codeInvalid, err.Error(), http.StatusBadRequest)
		return
	}

	var mtime time.Time
	if v := strings.TrimSpace(q.Get("mtime")); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeError(w, codeInvalid, "mtime 必须是 RFC3339 时间，例如 2026-12-02T07:13:43Z", http.StatusBadRequest)
			return
		}
		mtime = t
	}

	// 有 Content-Length 时先拒，避免白读一个远超上限的 body；
	// chunked（长度未知）由 Store 边读边计数，超限同样不落盘。
	if r.ContentLength > h.store.MaxFileBytes() {
		writeError(w, codeLimit, limitMessage(h.store.MaxFileBytes()), http.StatusRequestEntityTooLarge)
		return
	}

	res, err := h.store.Put(raw, mtime, r.Body)
	if err != nil {
		switch {
		case errors.Is(err, ErrTooLarge):
			writeError(w, codeLimit, limitMessage(h.store.MaxFileBytes()), http.StatusRequestEntityTooLarge)
		case errors.Is(err, ErrInvalid):
			writeError(w, codeInvalid, err.Error(), http.StatusBadRequest)
		default:
			h.log.Printf("cache: put path=%s err=%v", raw, err)
			writeError(w, codeIO, "写入本地缓存失败", http.StatusInternalServerError)
		}
		return
	}
	writeJSON(w, http.StatusOK, putResponse{OK: true, Bytes: res.Bytes, Entries: res.Entries, Evicted: res.Evicted})
}

func (h *Handler) handleFileDelete(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("path")
	if err := validatePath(raw); err != nil {
		writeError(w, codeInvalid, err.Error(), http.StatusBadRequest)
		return
	}
	if err := h.store.Delete(raw); err != nil {
		h.log.Printf("cache: delete path=%s err=%v", raw, err)
		writeError(w, codeIO, "删除本地缓存失败", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	st := h.store.Stats()
	writeJSON(w, http.StatusOK, healthResponse{
		OK:           true,
		Version:      h.version,
		Entries:      st.Entries,
		Bytes:        st.Bytes,
		MaxBytes:     st.MaxBytes,
		MaxFileBytes: h.store.MaxFileBytes(),
	})
}

func (h *Handler) handleStatus(w http.ResponseWriter, r *http.Request) {
	st := h.store.Stats()
	writeJSON(w, http.StatusOK, statusResponse{
		Entries:  st.Entries,
		Bytes:    st.Bytes,
		MaxBytes: st.MaxBytes,
		Dir:      st.Dir,
	})
}

func (h *Handler) handlePurge(w http.ResponseWriter, r *http.Request) {
	n, err := h.store.Purge()
	if err != nil {
		h.log.Printf("cache: purge err=%v", err)
		writeError(w, codeIO, "清空本地缓存失败", http.StatusInternalServerError)
		return
	}
	h.log.Printf("cache: purge removed=%d", n)
	writeJSON(w, http.StatusOK, okResponse{OK: true})
}

func (h *Handler) handleUnknown(w http.ResponseWriter, r *http.Request) {
	writeError(w, codeNotFound, "接口不存在: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
}

// withNoStore 给所有响应加头：缓存控制交给页面，本服务自己不允许被缓存。
func (h *Handler) withNoStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

func (h *Handler) withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				// 绝不把 panic 内容带给客户端，只进日志。
				h.log.Printf("panic method=%s path=%s err=%v", r.Method, r.URL.Path, rec)
				writeError(w, codeIO, "服务内部错误", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// statusWriter 记录状态码与字节数，供访问日志使用。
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

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (h *Handler) withAccessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		// 只记路径与状态：不记 query（含网盘路径）、不记请求体/响应体。
		h.log.Printf("access t=%s method=%s path=%s status=%d bytes=%d dur=%s",
			start.UTC().Format(time.RFC3339), r.Method, r.URL.Path, sw.status,
			sw.bytes, time.Since(start).Round(time.Millisecond).String())
	})
}

func limitMessage(max int64) string {
	return fmt.Sprintf("文件超过单文件缓存上限（%d 字节）", max)
}

// contentType 按扩展名给 Content-Type。
// 刻意不查系统 MIME 表（Windows 注册表会漂移），纯查表保证离线与跨平台一致。
func contentType(p string) string {
	if ct, ok := contentTypes[strings.ToLower(path.Ext(p))]; ok {
		return ct
	}
	return "application/octet-stream"
}

var contentTypes = map[string]string{
	".txt":      "text/plain; charset=utf-8",
	".text":     "text/plain; charset=utf-8",
	".log":      "text/plain; charset=utf-8",
	".md":       "text/markdown; charset=utf-8",
	".markdown": "text/markdown; charset=utf-8",
	".csv":      "text/csv; charset=utf-8",
	".json":     "application/json; charset=utf-8",
	".html":     "text/html; charset=utf-8",
	".htm":      "text/html; charset=utf-8",
	".css":      "text/css; charset=utf-8",
	".js":       "text/javascript; charset=utf-8",
	".mjs":      "text/javascript; charset=utf-8",
	".xml":      "application/xml; charset=utf-8",
	".svg":      "image/svg+xml",
	".png":      "image/png",
	".jpg":      "image/jpeg",
	".jpeg":     "image/jpeg",
	".gif":      "image/gif",
	".webp":     "image/webp",
	".ico":      "image/x-icon",
	".pdf":      "application/pdf",
	".zip":      "application/zip",
	".mp3":      "audio/mpeg",
	".wav":      "audio/wav",
	".mp4":      "video/mp4",
	".webm":     "video/webm",
	".woff2":    "font/woff2",
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// writeError 输出契约错误体；message 只用于本机排障，不含磁盘绝对路径以外的敏感信息。
func writeError(w http.ResponseWriter, code, message string, status int) {
	if message == "" {
		message = http.StatusText(status)
	}
	writeJSON(w, status, errorEnvelope{Error: errorPayload{Code: code, Message: message}})
}
