package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"xdrive/internal/pathutil"
)

// handleDownload 实现 GET /api/download。
func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	clean, err := cleanPathParam(r)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := hideInternal(clean); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if !s.downloadAuthorized(w, r, clean) {
		return
	}
	s.serveDownload(w, r, clean)
}

// downloadAuthorized：有会话就过；没有会话则要求 `st`/`exp` 短签名对得上。
// 这是唯一允许「无会话读」的路径（媒体元素带不了 Authorization）。
//
// 壳会话（XShell v0.7）也要放行：壳转发时会注入 X-Shell-Session，
// 但这条路径不经过 withAuth 的会话判定，所以必须在这里单独认一次，
// 否则壳会话下「下载到本机」会被判 401（2026-12-05 实测）。
func (s *Server) downloadAuthorized(w http.ResponseWriter, r *http.Request, clean string) bool {
	if s.shellSessionTrusted(r) {
		return true
	}
	if token := s.sessionToken(r); token != "" {
		if _, err := s.auth.Verify(token); err == nil {
			return true
		}
	}
	q := r.URL.Query()
	sig := q.Get("st")
	exp, perr := strconv.ParseInt(q.Get("exp"), 10, 64)
	if sig != "" && perr == nil && s.auth.VerifyResource(clean, sig, exp) {
		return true
	}
	writeError(w, codeAuth, "未登录或下载链接已过期", http.StatusUnauthorized)
	return false
}

// serveDownload 是下载实现（/api/download 与 /s/<token>/download 共用）：
// Range/206、ETag、Last-Modified、If-Range、Content-Disposition。
//
// 只支持单区间（浏览器 <video> 也只用单区间）；多区间按 416 处理，
// 避免实现 multipart/byteranges。
func (s *Server) serveDownload(w http.ResponseWriter, r *http.Request, clean string) {
	ctx := r.Context()
	entry, err := s.drv.Stat(ctx, clean)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if entry.IsDir {
		writeError(w, codeInvalid, "目录不能直接下载，请使用打包", http.StatusBadRequest)
		return
	}
	mod := entryTime(*entry)
	etag := fmt.Sprintf(`"%d-%d"`, entry.Size, mod.Unix())

	h := w.Header()
	h.Set("Content-Type", entry.Mime)
	h.Set("Accept-Ranges", "bytes")
	h.Set("ETag", etag)
	if !mod.IsZero() {
		h.Set("Last-Modified", mod.UTC().Format(http.TimeFormat))
	}
	h.Set("Content-Disposition", pathutil.ContentDisposition(entry.Name))

	rangeHeader := r.Header.Get("Range")
	if ir := strings.TrimSpace(r.Header.Get("If-Range")); ir != "" && !ifRangeMatches(ir, etag, mod) {
		// If-Range 不匹配：忽略 Range，回 200 全量。
		rangeHeader = ""
	}

	var start, length int64
	status := http.StatusOK
	if rangeHeader != "" && entry.Size > 0 {
		st, en, rerr := parseRange(rangeHeader, entry.Size)
		if rerr != nil {
			h.Set("Content-Range", fmt.Sprintf("bytes */%d", entry.Size))
			h.Del("Content-Disposition")
			writeError(w, codeInvalid, "Range 请求无法满足", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		start, length = st, en-st+1
		status = http.StatusPartialContent
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", st, en, entry.Size))
	} else {
		length = entry.Size
	}
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(status)
	if length == 0 {
		return
	}
	rc, err := s.drv.Open(ctx, clean, start, length)
	if err != nil {
		// 头已发出，客户端会看到截断的响应；细节进日志。
		s.log.Printf("download-open-failed path=%s err=%v", entry.Path, err)
		return
	}
	defer rc.Close()
	if _, err := io.CopyN(w, rc, length); err != nil {
		if !errors.Is(err, io.EOF) && ctx.Err() == nil {
			s.log.Printf("download-aborted path=%s err=%v", entry.Path, err)
		}
	}
}

// parseRange 解析单区间 Range。size 为 0 或区间非法都返回错误（→ 416）。
func parseRange(header string, size int64) (start, end int64, err error) {
	header = strings.TrimSpace(header)
	const prefix = "bytes="
	if !strings.HasPrefix(strings.ToLower(header), prefix) {
		return 0, 0, errBadRange
	}
	spec := strings.TrimSpace(header[len(prefix):])
	if spec == "" || strings.Contains(spec, ",") {
		return 0, 0, errBadRange // 多区间不支持
	}
	dash := strings.IndexByte(spec, '-')
	if dash < 0 {
		return 0, 0, errBadRange
	}
	startStr := strings.TrimSpace(spec[:dash])
	endStr := strings.TrimSpace(spec[dash+1:])
	if size <= 0 {
		return 0, 0, errBadRange
	}
	if startStr == "" {
		// 后缀区间：bytes=-N 表示最后 N 字节。
		n, perr := strconv.ParseInt(endStr, 10, 64)
		if perr != nil || n <= 0 {
			return 0, 0, errBadRange
		}
		if n > size {
			n = size
		}
		return size - n, size - 1, nil
	}
	start, perr := strconv.ParseInt(startStr, 10, 64)
	if perr != nil || start < 0 || start >= size {
		return 0, 0, errBadRange
	}
	if endStr == "" {
		return start, size - 1, nil
	}
	end, perr = strconv.ParseInt(endStr, 10, 64)
	if perr != nil || end < start {
		return 0, 0, errBadRange
	}
	if end >= size {
		end = size - 1
	}
	return start, end, nil
}

// ifRangeMatches 判断 If-Range 是否仍然匹配当前资源。
func ifRangeMatches(ir, etag string, lastMod time.Time) bool {
	ir = strings.TrimSpace(ir)
	if strings.HasPrefix(ir, "W/") {
		return false // 弱校验不用于 If-Range
	}
	if strings.HasPrefix(ir, `"`) {
		return ir == etag
	}
	t, err := http.ParseTime(ir)
	if err != nil {
		return false
	}
	return !lastMod.IsZero() && t.Equal(lastMod.UTC().Truncate(time.Second))
}

var errBadRange = errors.New("range 非法")
