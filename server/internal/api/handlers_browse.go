package api

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"xdrive/internal/driver"
	"xdrive/internal/model"
	"xdrive/internal/pathutil"
)

// maxTextBytes 是 /api/text 的单次读取上限（契约：≤ 1 MiB）。
const maxTextBytes int64 = 1 << 20

// maxSniffBytes 是二进制嗅探窗口（契约：前 8 KiB）。
const maxSniffBytes = 8 << 10

// handleList 实现 GET /api/list：单层、目录条目路径带尾斜杠、>10000 项截断。
func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	clean, err := cleanPathParam(r)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := hideInternal(clean); err != nil {
		s.writeErr(w, r, err)
		return
	}
	entries, err := s.drv.List(r.Context(), clean)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	truncated := false
	if len(entries) > driver.MaxListEntries {
		entries = entries[:driver.MaxListEntries]
		truncated = true
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":      pathutil.EnsureDir(clean),
		"entries":   entriesJSON(entries),
		"truncated": truncated,
	})
}

// handleStat 实现 GET /api/stat。
func (s *Server) handleStat(w http.ResponseWriter, r *http.Request) {
	clean, err := cleanPathParam(r)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := hideInternal(clean); err != nil {
		s.writeErr(w, r, err)
		return
	}
	entry, err := s.drv.Stat(r.Context(), clean)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entry": entry})
}

// handleSearch 实现 GET /api/search：大小写不敏感子串匹配文件名。
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" || utf8.RuneCountInString(q) > 128 {
		writeError(w, codeInvalid, "q 需要 1..128 个字符", http.StatusBadRequest)
		return
	}
	base, err := cleanPathParam(r)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := hideInternal(base); err != nil {
		s.writeErr(w, r, err)
		return
	}
	limit64, err := parseUintQuery(r, "limit", 200, 1000)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	depth64, err := parseUintQuery(r, "maxDepth", 8, 64)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	needle := strings.ToLower(q)
	results := make([]model.Entry, 0, 32)
	truncated := false
	werr := s.drv.Walk(r.Context(), base, int(depth64), func(e model.Entry) error {
		if strings.Contains(strings.ToLower(e.Name), needle) {
			results = append(results, e)
			if int64(len(results)) >= limit64 {
				truncated = true
				return errStopWalk
			}
		}
		return nil
	})
	if werr != nil && !errors.Is(werr, errStopWalk) {
		s.writeErr(w, r, werr)
		return
	}
	if err := r.Context().Err(); err != nil {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries":   entriesJSON(results),
		"truncated": truncated,
	})
}

// handleText 实现 GET /api/text。
func (s *Server) handleText(w http.ResponseWriter, r *http.Request) {
	clean, err := cleanPathParam(r)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := hideInternal(clean); err != nil {
		s.writeErr(w, r, err)
		return
	}
	maxBytes, err := parseUintQuery(r, "max", maxTextBytes, maxTextBytes)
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
	if entry.IsDir {
		writeError(w, codeInvalid, "目录不能按文本预览", http.StatusBadRequest)
		return
	}
	if !model.IsTextualKind(entry.Kind) {
		writeError(w, codeInvalid, "该文件类型不支持文本预览", http.StatusBadRequest)
		return
	}
	rc, err := s.drv.Open(ctx, clean, 0, -1)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	defer rc.Close()
	buf, err := io.ReadAll(io.LimitReader(rc, maxBytes+1))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	truncated := int64(len(buf)) > maxBytes
	if truncated {
		buf = buf[:maxBytes]
	}
	if looksBinary(buf) {
		writeError(w, codeInvalid, "文件看起来是二进制，不能按文本预览", http.StatusBadRequest)
		return
	}
	text, encoding, derr := decodeText(buf)
	if derr != nil {
		writeError(w, codeInvalid, derr.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"path":      entry.Path,
		"text":      text,
		"encoding":  encoding,
		"truncated": truncated,
		"bytes":     len(text),
	})
}

// looksBinary 判断样本是否像二进制：出现 NUL 或不可打印字节占比 > 30%。
// 只看 ASCII 控制区，不把 UTF-8 高位字节当不可打印（否则中文文本会被误判）。
func looksBinary(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	sample := data
	if len(sample) > maxSniffBytes {
		sample = sample[:maxSniffBytes]
	}
	bad := 0
	for _, b := range sample {
		switch {
		case b == 0:
			return true
		case b < 0x09, b > 0x0d && b < 0x20, b == 0x7f:
			bad++
		}
	}
	return bad*100 > len(sample)*30
}

// decodeText 优先 UTF-8，失败再整体尝试 GB18030。
func decodeText(data []byte) (text, encoding string, err error) {
	trimmed := bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(trimmed) {
		return string(trimmed), "utf-8", nil
	}
	if out, ok := decodeGB18030(data); ok {
		return out, "gb18030", nil
	}
	return "", "", errors.New("文本既不是 UTF-8 也不是 GB18030 编码")
}
