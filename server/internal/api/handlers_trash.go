package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"

	"xdrive/internal/driver"
	"xdrive/internal/pathutil"
)

// handleTrashList 实现 GET /api/trash。
func (s *Server) handleTrashList(w http.ResponseWriter, r *http.Request) {
	items, err := s.drv.TrashList(r.Context())
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if items == nil {
		items = []driver.TrashItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// handleTrashRestore 实现 POST /api/trash/restore。
// 原路径被占用时落到「原名 (恢复 N)」。
func (s *Server) handleTrashRestore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TrashPaths []string `json:"trashPaths"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	type restored struct {
		TrashPath string `json:"trashPath"`
		Path      string `json:"path"`
	}
	restoredItems := make([]restored, 0, len(body.TrashPaths))
	failed := make([]failure, 0)
	if len(body.TrashPaths) == 0 {
		writeError(w, codeInvalid, "trashPaths 不能为空", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	items, err := s.drv.TrashList(ctx)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	byPath := make(map[string]driver.TrashItem, len(items))
	for _, item := range items {
		// 目录条目的 trashPath 带尾斜杠，这里统一按 Clean 后的形式建索引，
		// 否则 restore 请求里的 path 永远匹配不上。
		key, kerr := pathutil.Clean(item.TrashPath)
		if kerr != nil {
			key = strings.TrimSuffix(item.TrashPath, "/")
		}
		byPath[key] = item
	}
	for _, raw := range body.TrashPaths {
		clean, cerr := pathutil.Clean(raw)
		if cerr != nil {
			failed = append(failed, failureOf(raw, cerr))
			continue
		}
		if !isTrashPath(s.drv, clean) {
			failed = append(failed, failure{Path: clean, Code: codeInvalid, Message: "不是回收站路径"})
			continue
		}
		item, ok := byPath[clean]
		if !ok {
			failed = append(failed, failure{Path: clean, Code: codeNotFound, Message: "回收站条目不存在"})
			continue
		}
		target, terr := s.pickRestoreTarget(ctx, item)
		if terr != nil {
			failed = append(failed, failureOf(clean, terr))
			continue
		}
		if rerr := s.drv.Restore(ctx, clean, target); rerr != nil {
			failed = append(failed, failureOf(clean, rerr))
			continue
		}
		restoredItems = append(restoredItems, restored{TrashPath: clean, Path: target})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       len(failed) == 0,
		"restored": restoredItems,
		"failed":   failed,
	})
}

// pickRestoreTarget 选第一个不冲突的原路径（原名，原名 (恢复 1)…）。
func (s *Server) pickRestoreTarget(ctx context.Context, item driver.TrashItem) (string, error) {
	original := item.Original
	if !strings.HasPrefix(original, "/") {
		original = "/" + original
	}
	if original == "/" || original == "" {
		original = "/" + item.Name
	}
	candidates := restoreCandidates(original, item.IsDir)
	for _, cand := range candidates {
		if _, err := s.drv.Stat(ctx, cand); err != nil {
			if errors.Is(err, driver.ErrNotFound) {
				return cand, nil
			}
			return "", err
		}
	}
	return "", fmt.Errorf("%w: 同名文件过多，无法恢复", driver.ErrInvalid)
}

func restoreCandidates(original string, isDir bool) []string {
	dir := pathutil.Dir(original)
	base := pathutil.Base(original)
	if base == "" {
		return nil
	}
	out := make([]string, 0, 101)
	if cand, err := pathutil.Join(dir, base); err == nil {
		out = append(out, cand)
	}
	ext := ""
	stem := base
	if !isDir {
		ext = path.Ext(base)
		stem = strings.TrimSuffix(base, ext)
	}
	for i := 1; i <= 100; i++ {
		name := fmt.Sprintf("%s (恢复 %d)%s", stem, i, ext)
		cand, err := pathutil.Join(dir, name)
		if err != nil {
			continue
		}
		out = append(out, cand)
	}
	return out
}

// handleTrashPurge 实现 POST /api/trash/purge：{all:true} 清空，或指定 trashPaths。
func (s *Server) handleTrashPurge(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TrashPaths []string `json:"trashPaths"`
		All        bool     `json:"all"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	ctx := r.Context()
	targets := body.TrashPaths
	if body.All {
		items, err := s.drv.TrashList(ctx)
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		targets = make([]string, 0, len(items))
		for _, item := range items {
			targets = append(targets, item.TrashPath)
		}
	}
	if len(targets) == 0 && !body.All {
		writeError(w, codeInvalid, "trashPaths 不能为空（或传 all:true）", http.StatusBadRequest)
		return
	}
	purged := make([]string, 0, len(targets))
	failed := make([]failure, 0)
	for _, raw := range targets {
		clean, cerr := pathutil.Clean(raw)
		if cerr != nil {
			failed = append(failed, failureOf(raw, cerr))
			continue
		}
		if !isTrashPath(s.drv, clean) {
			failed = append(failed, failure{Path: clean, Code: codeInvalid, Message: "不是回收站路径"})
			continue
		}
		if derr := s.drv.Delete(ctx, clean); derr != nil && !errors.Is(derr, driver.ErrNotFound) {
			failed = append(failed, failureOf(clean, derr))
			continue
		}
		_ = s.drv.Delete(ctx, driver.TrashSidecarPath(clean))
		purged = append(purged, clean)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     len(failed) == 0,
		"purged": purged,
		"failed": failed,
	})
}
