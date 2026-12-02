// 流式 ZIP 打包（POST /api/zip）。
//
// 设计要点：
//   - 先「走一遍」收集条目再开流：必须在写响应头之前判定 2000/20000 上限，
//     否则会出现「200 但内容被截断」的不可诊断状态；
//   - 条目名 = 相对所请求路径的名字（目录请求保留目录名：dir/sub/x.txt）；
//   - 同名顶层项自动改名（a.txt / a (2).txt），目录与其子项不会出现重复条目；
//   - 压缩策略：文本/office/other/archive 用 deflate，媒体/pdf 用 store；
//   - 无 Content-Length（chunked 流式），前端用 fetch + ReadableStream 显示进度。
package api

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strings"
	"time"

	"xdrive/internal/driver"
	"xdrive/internal/model"
	"xdrive/internal/pathutil"
)

// maxZipTopLevel 是单次打包的顶层项上限（契约 2000）。
const maxZipTopLevel = 2000

// errZipLimit 在收集条目超限时提前中止 Walk。
var errZipLimit = errors.New("zip: 条目超限")

type zipEntry struct {
	Arc   string
	Src   string
	IsDir bool
	Size  int64
	Kind  string
	Mod   time.Time
}

// handleZip 实现 POST /api/zip。
func (s *Server) handleZip(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Paths []string `json:"paths"`
		Name  string   `json:"name"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if len(body.Paths) == 0 {
		writeError(w, codeInvalid, "paths 不能为空", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	plan, err := buildZipPlan(ctx, s.drv, body.Paths, s.cfg.Limits.ZipMaxEntries)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	name := sanitizeArchiveName(body.Name)
	if name == "" {
		name = "xdrive-" + s.now().UTC().Format("20060102-150405")
	}
	h := w.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Content-Disposition", pathutil.ContentDisposition(name+".zip"))
	h.Set("Cache-Control", "no-store")
	// 注意：不写 Content-Length —— 契约要求流式。
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	if err := writeZip(ctx, w, s.drv, plan); err != nil {
		// 头已发出，只能记日志并断开；客户端会看到不完整 ZIP。
		s.log.Printf("zip-aborted entries=%d err=%v", len(plan), err)
	}
}

// buildZipPlan 收集条目并做上限检查。
func buildZipPlan(ctx context.Context, d driver.Driver, paths []string, maxEntries int) ([]zipEntry, error) {
	if maxEntries <= 0 {
		maxEntries = 20000
	}
	if len(paths) > maxZipTopLevel {
		return nil, fmt.Errorf("%w: 单次最多打包 %d 个顶层项", driver.ErrLimit, maxZipTopLevel)
	}
	plan := make([]zipEntry, 0, 32)
	usedTop := make(map[string]bool)
	seenArc := make(map[string]bool)

	add := func(item zipEntry) error {
		if len(plan) >= maxEntries {
			return errZipLimit
		}
		if seenArc[item.Arc] {
			return nil
		}
		seenArc[item.Arc] = true
		plan = append(plan, item)
		return nil
	}

	for _, raw := range paths {
		clean, err := pathutil.Clean(raw)
		if err != nil {
			return nil, err
		}
		entry, err := d.Stat(ctx, clean)
		if err != nil {
			return nil, err
		}
		base := pathutil.Base(clean)
		if base == "" {
			return nil, fmt.Errorf("%w: 不能打包根目录", driver.ErrInvalid)
		}
		arcBase := uniqueTopName(base, entry.IsDir, usedTop)
		if !entry.IsDir {
			err := add(zipEntry{Arc: arcBase, Src: entry.Path, Size: entry.Size, Kind: entry.Kind, Mod: entryTime(*entry)})
			if errors.Is(err, errZipLimit) {
				return nil, fmt.Errorf("%w: 打包条目超过 %d", driver.ErrLimit, maxEntries)
			}
			continue
		}
		if err := add(zipEntry{Arc: arcBase + "/", Src: entry.Path, IsDir: true, Mod: entryTime(*entry)}); err != nil {
			return nil, fmt.Errorf("%w: 打包条目超过 %d", driver.ErrLimit, maxEntries)
		}
		rootDir := pathutil.EnsureDir(entry.Path)
		walkErr := d.Walk(ctx, clean, -1, func(e model.Entry) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			rel := strings.TrimSuffix(strings.TrimPrefix(e.Path, rootDir), "/")
			if rel == "" || !safeArchiveName(rel) {
				return nil
			}
			arc := arcBase + "/" + rel
			if e.IsDir {
				arc += "/"
			}
			if err := add(zipEntry{Arc: arc, Src: e.Path, IsDir: e.IsDir, Size: e.Size, Kind: e.Kind, Mod: entryTime(e)}); err != nil {
				return err
			}
			return nil
		})
		if errors.Is(walkErr, errZipLimit) {
			return nil, fmt.Errorf("%w: 打包条目超过 %d（递归）", driver.ErrLimit, maxEntries)
		}
		if walkErr != nil {
			return nil, walkErr
		}
	}
	return plan, nil
}

// uniqueTopName 为同名顶层项生成不冲突的归档名。
func uniqueTopName(base string, isDir bool, used map[string]bool) string {
	candidate := base
	for i := 2; ; i++ {
		if !used[strings.ToLower(candidate)] {
			used[strings.ToLower(candidate)] = true
			return candidate
		}
		if isDir {
			candidate = fmt.Sprintf("%s (%d)", base, i)
			continue
		}
		ext := path.Ext(base)
		candidate = fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(base, ext), i, ext)
	}
}

// safeArchiveName 校验归档内相对路径（防路径穿越与注入）。
func safeArchiveName(rel string) bool {
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") {
		return false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for i := 0; i < len(seg); i++ {
			if seg[i] < 0x20 || seg[i] == 0x7f {
				return false
			}
		}
	}
	return true
}

func sanitizeArchiveName(name string) string {
	name = strings.TrimSpace(name)
	name = strings.TrimSuffix(strings.TrimSuffix(name, ".zip"), ".ZIP")
	name = strings.ReplaceAll(name, "/", "-")
	name = strings.ReplaceAll(name, "\\", "-")
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	return strings.TrimSpace(name)
}

// writeZip 边读边写；条目超限时返回错误（此时已无法回退响应头）。
func writeZip(ctx context.Context, w io.Writer, d driver.Driver, plan []zipEntry) error {
	zw := zip.NewWriter(w)
	for _, item := range plan {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr := &zip.FileHeader{Name: item.Arc, Method: zip.Deflate}
		if !item.Mod.IsZero() {
			hdr.Modified = item.Mod
		}
		if item.IsDir {
			hdr.Method = zip.Store
			hdr.SetMode(os.ModeDir | 0o755)
			if _, err := zw.CreateHeader(hdr); err != nil {
				return err
			}
			continue
		}
		if model.ZipStoreKind(item.Kind) {
			hdr.Method = zip.Store
		} else {
			hdr.SetMode(0o644)
		}
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		rc, err := d.Open(ctx, item.Src, 0, -1)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(fw, rc)
		rc.Close()
		if copyErr != nil {
			return copyErr
		}
	}
	return zw.Close()
}
