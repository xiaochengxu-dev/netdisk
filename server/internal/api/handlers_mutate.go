package api

import (
	"errors"
	"fmt"
	"net/http"

	"xdrive/internal/driver"
	"xdrive/internal/pathutil"
)

// pair 是 move/copy 成功项的 {from,to}。
type pair struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// failure 是批量操作的单项失败（HTTP 仍 200）。
type failure struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func failureOf(p string, err error) failure {
	code, status := errorCode(err)
	msg := err.Error()
	if status >= 500 {
		msg = "存储读写失败"
	}
	return failure{Path: p, Code: code, Message: msg}
}

// pathInside 判断 child 是否等于 parent 或在其之下。
func pathInside(child, parent string) bool {
	if child == parent {
		return true
	}
	if parent == "/" {
		return len(child) > 0 && child[0] == '/'
	}
	return len(child) > len(parent) && child[:len(parent)] == parent && child[len(parent)] == '/'
}

// handleMkdir 实现 POST /api/mkdir。
func (s *Server) handleMkdir(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	clean, err := pathutil.CleanDir(body.Path)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if clean == "/" {
		writeError(w, codeExist, "根目录已存在", http.StatusConflict)
		return
	}
	if err := rejectInternalWrite(clean); err != nil {
		s.writeErr(w, r, err)
		return
	}
	ctx := r.Context()
	if err := s.drv.Mkdir(ctx, clean); err != nil {
		s.writeErr(w, r, err)
		return
	}
	entry, err := s.drv.Stat(ctx, clean)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entry": entry})
}

// handleRename 实现 POST /api/rename。
func (s *Server) handleRename(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	clean, err := pathutil.Clean(body.Path)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if clean == "/" {
		writeError(w, codeInvalid, "不能重命名根目录", http.StatusBadRequest)
		return
	}
	if err := pathutil.ValidateName(body.Name); err != nil {
		s.writeErr(w, r, err)
		return
	}
	ctx := r.Context()
	if pathutil.Base(clean) == body.Name {
		entry, err := s.drv.Stat(ctx, clean)
		if err != nil {
			s.writeErr(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entry": entry})
		return
	}
	target, err := pathutil.Join(pathutil.Dir(clean), body.Name)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := rejectInternalWrite(clean); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := rejectInternalWrite(target); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if _, serr := s.drv.Stat(ctx, target); serr == nil {
		writeError(w, codeExist, "目标已存在："+body.Name, http.StatusConflict)
		return
	} else if !errors.Is(serr, driver.ErrNotFound) {
		s.writeErr(w, r, serr)
		return
	}
	if err := s.drv.Move(ctx, clean, target); err != nil {
		s.writeErr(w, r, err)
		return
	}
	entry, err := s.drv.Stat(ctx, target)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entry": entry})
}

// handleMove 实现 POST /api/move。
func (s *Server) handleMove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths     []string `json:"paths"`
		Dest      string   `json:"dest"`
		Overwrite bool     `json:"overwrite"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	moved, failed := s.batchTransfer(r, body.Paths, body.Dest, body.Overwrite, true)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     len(failed) == 0,
		"moved":  moved,
		"failed": failed,
	})
}

// handleCopy 实现 POST /api/copy。
func (s *Server) handleCopy(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths     []string `json:"paths"`
		Dest      string   `json:"dest"`
		Overwrite bool     `json:"overwrite"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	copied, failed := s.batchTransfer(r, body.Paths, body.Dest, body.Overwrite, false)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     len(failed) == 0,
		"copied": copied,
		"failed": failed,
	})
}

// batchTransfer 处理 move/copy 的逐项语义：部分成功也是 200。
func (s *Server) batchTransfer(r *http.Request, paths []string, dest string, overwrite, move bool) ([]pair, []failure) {
	out := make([]pair, 0, len(paths))
	failed := make([]failure, 0)
	if len(paths) == 0 {
		return out, append(failed, failureOf(dest, errInvalidPaths))
	}
	destDir, err := pathutil.CleanDir(dest)
	if err != nil {
		out = nil
		return out, append(failed, failureOf(dest, err))
	}
	if err := rejectInternalWrite(destDir); err != nil {
		return out, append(failed, failureOf(dest, err))
	}
	ctx := r.Context()
	total := 0
	for _, raw := range paths {
		src, cerr := pathutil.Clean(raw)
		if cerr != nil {
			failed = append(failed, failureOf(raw, cerr))
			continue
		}
		if src == "/" {
			failed = append(failed, failureOf(src, errRootNotAllowed))
			continue
		}
		if err := rejectInternalWrite(src); err != nil {
			failed = append(failed, failureOf(src, err))
			continue
		}
		target, cerr := pathutil.Join(destDir, pathutil.Base(src))
		if cerr != nil {
			failed = append(failed, failureOf(src, cerr))
			continue
		}
		if err := rejectInternalWrite(target); err != nil {
			failed = append(failed, failureOf(src, err))
			continue
		}
		if target == src {
			out = append(out, pair{From: src, To: target})
			continue
		}
		if pathInside(target, src) {
			failed = append(failed, failure{Path: src, Code: codeInvalid, Message: "不能把目录移到自身子目录"})
			continue
		}
		if _, serr := s.drv.Stat(ctx, target); serr == nil {
			if !overwrite {
				failed = append(failed, failure{Path: src, Code: codeExist, Message: "目标已存在：" + pathutil.Base(src)})
				continue
			}
			if derr := s.drv.Delete(ctx, target); derr != nil {
				failed = append(failed, failureOf(src, derr))
				continue
			}
		} else if !errors.Is(serr, driver.ErrNotFound) {
			failed = append(failed, failureOf(src, serr))
			continue
		}
		if move {
			if merr := s.drv.Move(ctx, src, target); merr != nil {
				failed = append(failed, failureOf(src, merr))
				continue
			}
		} else {
			n, cerr := driver.CopyCount(ctx, s.drv, src, driver.MaxCopyEntries)
			if cerr != nil {
				if errors.Is(cerr, driver.ErrLimit) {
					failed = append(failed, failure{Path: src, Code: codeLimit, Message: "单次复制最多 2000 项"})
				} else {
					failed = append(failed, failureOf(src, cerr))
				}
				continue
			}
			if total+n > driver.MaxCopyEntries {
				failed = append(failed, failure{Path: src, Code: codeLimit, Message: "单次复制最多 2000 项"})
				continue
			}
			total += n
			if cerr := s.drv.Copy(ctx, src, target); cerr != nil {
				failed = append(failed, failureOf(src, cerr))
				continue
			}
		}
		out = append(out, pair{From: src, To: target})
	}
	return out, failed
}

// handleDelete 实现 POST /api/delete：默认软删进回收站，permanent 直接删。
func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths     []string `json:"paths"`
		Permanent bool     `json:"permanent"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	type trashed struct {
		Path      string `json:"path"`
		TrashPath string `json:"trashPath"`
	}
	trashItems := make([]trashed, 0, len(body.Paths))
	deleted := make([]string, 0, len(body.Paths))
	failed := make([]failure, 0)
	ctx := r.Context()
	if len(body.Paths) == 0 {
		writeError(w, codeInvalid, "paths 不能为空", http.StatusBadRequest)
		return
	}
	for _, raw := range body.Paths {
		clean, cerr := pathutil.Clean(raw)
		if cerr != nil {
			failed = append(failed, failureOf(raw, cerr))
			continue
		}
		if clean == "/" {
			failed = append(failed, failureOf(clean, errRootNotAllowed))
			continue
		}
		if body.Permanent {
			if derr := s.drv.Delete(ctx, clean); derr != nil {
				failed = append(failed, failureOf(clean, derr))
				continue
			}
			// 回收站里的条目带 sidecar，顺手清掉，避免孤儿元数据。
			if isTrashPath(s.drv, clean) {
				_ = s.drv.Delete(ctx, driver.TrashSidecarPath(clean))
			}
			deleted = append(deleted, clean)
			continue
		}
		if internalPath(clean) {
			failed = append(failed, failure{Path: clean, Code: codeInvalid, Message: "不能软删内部目录"})
			continue
		}
		trashPath, terr := s.drv.Trash(ctx, clean)
		if terr != nil {
			failed = append(failed, failureOf(clean, terr))
			continue
		}
		trashItems = append(trashItems, trashed{Path: clean, TrashPath: trashPath})
	}
	if trashItems == nil {
		trashItems = []trashed{}
	}
	if deleted == nil {
		deleted = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      len(failed) == 0,
		"trashed": trashItems,
		"deleted": deleted,
		"failed":  failed,
	})
}

func isTrashPath(d driver.Driver, clean string) bool {
	return len(clean) >= len(d.TrashRoot()) && clean[:len(d.TrashRoot())] == d.TrashRoot()
}

// 批量操作里复用的哨兵错误。
var (
	errInvalidPaths   = fmt.Errorf("%w: paths 不能为空", driver.ErrInvalid)
	errRootNotAllowed = fmt.Errorf("%w: 不能操作根目录", driver.ErrInvalid)
)
