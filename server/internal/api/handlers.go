package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"xdrive/internal/driver"
	"xdrive/internal/model"
	"xdrive/internal/pathutil"
)

// 契约里的错误码（docs/API.md §0）。
const (
	codeAuth      = "EAUTH"
	codeForbidden = "EFORBIDDEN"
	codeNotFound  = "ENOTFOUND"
	codeExist     = "EEXIST"
	codeInvalid   = "EINVAL"
	codeLimit     = "ELIMIT"
	codeRate      = "ERATE"
	codeIO        = "EIO"
)

type errorEnvelope struct {
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeJSON 输出 JSON 响应。
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// writeError 输出契约错误体。
func writeError(w http.ResponseWriter, code, message string, status int) {
	if message == "" {
		message = http.StatusText(status)
	}
	writeJSON(w, status, errorEnvelope{Error: errorPayload{Code: code, Message: message}})
}

// writeErr 把内部错误映射成契约错误。
// 5xx 只回中文兜底文案，细节进日志（避免把磁盘绝对路径透给前端）。
func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	if err == nil {
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		// 客户端断开：没必要也写不出响应。
		return
	}
	code, status := errorCode(err)
	if status >= 500 {
		s.log.Printf("io-error method=%s path=%s err=%v", r.Method, redactLogPath(r.URL.Path), err)
		writeError(w, code, "存储读写失败，请稍后再试", status)
		return
	}
	writeError(w, code, err.Error(), status)
}

func errorCode(err error) (string, int) {
	switch {
	case errors.Is(err, pathutil.ErrEscape):
		return codeForbidden, http.StatusForbidden
	case errors.Is(err, pathutil.ErrInvalid):
		return codeInvalid, http.StatusBadRequest
	case errors.Is(err, driver.ErrNotFound):
		return codeNotFound, http.StatusNotFound
	case errors.Is(err, driver.ErrExist):
		return codeExist, http.StatusConflict
	case errors.Is(err, driver.ErrLimit):
		return codeLimit, http.StatusRequestEntityTooLarge
	case errors.Is(err, driver.ErrInvalid):
		return codeInvalid, http.StatusBadRequest
	case errors.Is(err, errUploadOffset):
		return codeExist, http.StatusConflict
	case errors.Is(err, errUploadNotFound):
		return codeNotFound, http.StatusNotFound
	}
	return codeIO, http.StatusInternalServerError
}

// decodeJSONBody 解析 JSON 请求体（1 MiB 上限）。
func decodeJSONBody(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%w: 请求体不是合法 JSON", driver.ErrInvalid)
	}
	return nil
}

// cleanPathParam 取 ?path= 并规范化；缺省为 "/"。
func cleanPathParam(r *http.Request) (string, error) {
	raw := r.URL.Query().Get("path")
	if strings.TrimSpace(raw) == "" {
		return "/", nil
	}
	return pathutil.Clean(raw)
}

// parseUintQuery 解析非负整数 query 参数，缺省用 def。
func parseUintQuery(r *http.Request, name string, def, max int64) (int64, error) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%w: %s 非法", driver.ErrInvalid, name)
	}
	if n > max {
		n = max
	}
	return n, nil
}

func entryTime(entry model.Entry) time.Time {
	if t, err := time.Parse(time.RFC3339, entry.Mtime); err == nil {
		return t
	}
	return time.Time{}
}

// entriesJSON 保证 JSON 里永远是数组而不是 null。
func entriesJSON(list []model.Entry) []model.Entry {
	if list == nil {
		return []model.Entry{}
	}
	return list
}

// errStopWalk 用于提前结束 Walk（搜索到 limit 时）。
var errStopWalk = errors.New("stop walk")

// internalPath 判断是否是驱动内部目录（回收站 / 分片暂存）。
// 两种驱动用不同名字：local 用 .trash/.uploads，S3 用 _trash/_uploads。
func internalPath(clean string) bool {
	for _, name := range []string{".trash", ".uploads", "_trash", "_uploads"} {
		if clean == "/"+name || strings.HasPrefix(clean, "/"+name+"/") {
			return true
		}
	}
	return false
}

// hideInternal 让浏览类接口把内部路径当成「不存在」。
func hideInternal(clean string) error {
	if internalPath(clean) {
		return fmt.Errorf("%w: %s", driver.ErrNotFound, clean)
	}
	return nil
}

// rejectInternalWrite 禁止用户写内部路径（建目录/改名/移动/复制/上传落位）。
func rejectInternalWrite(clean string) error {
	if internalPath(clean) {
		return fmt.Errorf("%w: 不能写入内部目录", driver.ErrInvalid)
	}
	return nil
}
