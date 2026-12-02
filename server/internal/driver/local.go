package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"xdrive/internal/model"
	"xdrive/internal/pathutil"
)

// Local 是本地磁盘驱动：数据根目录下的普通文件树，回收站在 .trash/，
// 上传分片在 .uploads/。
type Local struct {
	root string
	now  func() time.Time
}

// NewLocal 创建本地驱动；root 不存在时创建。
func NewLocal(root string) (*Local, error) {
	if strings.TrimSpace(root) == "" {
		return nil, errors.New("local: 数据根目录为空")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("local: 解析数据根目录失败: %v", err)
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, fmt.Errorf("local: 创建数据根目录 %s 失败: %v", abs, err)
	}
	l := &Local{root: abs, now: time.Now}
	// 内部目录一并建好，避免首次写入时临时建目录的竞态。
	for _, d := range []string{".trash", ".uploads"} {
		if err := os.MkdirAll(filepath.Join(abs, d), 0o755); err != nil {
			return nil, fmt.Errorf("local: 创建 %s 失败: %v", d, err)
		}
	}
	return l, nil
}

// Name 实现 Driver。
func (l *Local) Name() string { return "local" }

// Root 实现 Driver。
func (l *Local) Root() string { return l.root }

// TrashRoot 实现 Driver。
func (l *Local) TrashRoot() string { return "/.trash/" }

// Close 实现 Driver。
func (l *Local) Close() error { return nil }

// resolve 把契约路径映射到磁盘绝对路径，并做二次越界校验。
func (l *Local) resolve(p string) (abs, clean string, err error) {
	clean, err = pathutil.Clean(p)
	if err != nil {
		return "", "", err
	}
	rel := strings.TrimPrefix(clean, "/")
	abs = filepath.Join(l.root, filepath.FromSlash(rel))
	if rel != "" {
		r, rerr := filepath.Rel(l.root, abs)
		if rerr != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return "", "", fmt.Errorf("%w: 路径逃逸出数据根", ErrInvalid)
		}
	}
	return abs, clean, nil
}

func internalRoot(clean string) bool {
	for _, name := range []string{".trash", ".uploads", "_trash", "_uploads"} {
		if clean == "/"+name || strings.HasPrefix(clean, "/"+name+"/") {
			return true
		}
	}
	return false
}

func (l *Local) guardWritable(clean string) error {
	if internalRoot(clean) {
		return fmt.Errorf("%w: 不能写入内部目录", ErrInvalid)
	}
	return nil
}

// List 实现 Driver。
func (l *Local) List(ctx context.Context, p string) ([]model.Entry, error) {
	abs, clean, err := l.resolve(p)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
		return nil, fmt.Errorf("%w: %v", ErrIO, err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%w: %s 不是目录", ErrInvalid, clean)
	}
	des, err := os.ReadDir(abs)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIO, err)
	}
	out := make([]model.Entry, 0, len(des))
	for _, de := range des {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := de.Name()
		if clean == "/" && HiddenAtRoot(name) {
			continue
		}
		if strings.HasPrefix(name, TempPrefix) {
			continue
		}
		info, ierr := de.Info()
		if ierr != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// 不跟随符号链接：既防逃逸，也避免把 /etc 之类的软链暴露出去。
			continue
		}
		out = append(out, model.New(path.Join(clean, name), info.IsDir(), info.Size(), info.ModTime()))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a == b {
			return out[i].Name < out[j].Name
		}
		return a < b
	})
	if len(out) > MaxListEntries+1 {
		out = out[:MaxListEntries+1]
	}
	return out, nil
}

// Stat 实现 Driver。
func (l *Local) Stat(ctx context.Context, p string) (*model.Entry, error) {
	abs, clean, err := l.resolve(p)
	if err != nil {
		return nil, err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
		return nil, fmt.Errorf("%w: %v", ErrIO, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: %s 是符号链接", ErrInvalid, clean)
	}
	entry := model.New(clean, fi.IsDir(), fi.Size(), fi.ModTime())
	return &entry, nil
}

// Mkdir 实现 Driver。
func (l *Local) Mkdir(ctx context.Context, p string) error {
	abs, clean, err := l.resolve(p)
	if err != nil {
		return err
	}
	if clean == "/" {
		return nil
	}
	if err := l.guardWritable(clean); err != nil {
		return err
	}
	if _, err := os.Lstat(abs); err == nil {
		return fmt.Errorf("%w: %s", ErrExist, clean)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if err := l.requireParent(pathutil.Dir(clean)); err != nil {
		return err
	}
	if err := os.Mkdir(abs, 0o755); err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("%w: %s", ErrExist, clean)
		}
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	return nil
}

func (l *Local) requireParent(dir string) error {
	abs, clean, err := l.resolve(dir)
	if err != nil {
		return err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: 父目录 %s 不存在", ErrNotFound, clean)
		}
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: 父路径 %s 不是目录", ErrInvalid, clean)
	}
	return nil
}

// Open 实现 Driver（支持 Range：off + n）。
func (l *Local) Open(ctx context.Context, p string, off, n int64) (io.ReadCloser, error) {
	abs, clean, err := l.resolve(p)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
		return nil, fmt.Errorf("%w: %v", ErrIO, err)
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%w: %v", ErrIO, err)
	}
	if fi.IsDir() {
		f.Close()
		return nil, fmt.Errorf("%w: %s 是目录", ErrInvalid, clean)
	}
	if off < 0 || off > fi.Size() {
		f.Close()
		return nil, fmt.Errorf("%w: 读取偏移越界", ErrInvalid)
	}
	if n == 0 {
		f.Close()
		return io.NopCloser(strings.NewReader("")), nil
	}
	if off > 0 {
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			f.Close()
			return nil, fmt.Errorf("%w: %v", ErrIO, err)
		}
	}
	if n < 0 || off+n > fi.Size() {
		return f, nil
	}
	return &limitedReadCloser{r: io.LimitReader(f, n), c: f}, nil
}

type limitedReadCloser struct {
	r io.Reader
	c io.Closer
}

func (l *limitedReadCloser) Read(p []byte) (int, error) { return l.r.Read(p) }
func (l *limitedReadCloser) Close() error              { return l.c.Close() }

// Create 实现 Driver：同目录临时文件 + rename 原子落位。
func (l *Local) Create(ctx context.Context, p string, r io.Reader, size int64) error {
	abs, clean, err := l.resolve(p)
	if err != nil {
		return err
	}
	if err := l.guardWritable(clean); err != nil {
		return err
	}
	if err := checkSize(size); err != nil {
		return err
	}
	if err := l.requireParent(pathutil.Dir(clean)); err != nil {
		return err
	}
	if fi, err := os.Lstat(abs); err == nil && fi.IsDir() {
		return fmt.Errorf("%w: %s 是目录", ErrExist, clean)
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), TempPrefix+"*.part")
	if err != nil {
		return fmt.Errorf("%w: 创建临时文件失败: %v", ErrIO, err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	written, err := io.Copy(tmp, io.LimitReader(r, size+1))
	if err != nil {
		cleanup()
		return fmt.Errorf("%w: 写入失败: %v", ErrIO, err)
	}
	if written != size {
		cleanup()
		return fmt.Errorf("%w: 写入字节数不符（期望 %d，实际 %d）", ErrIO, size, written)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("%w: 落盘失败: %v", ErrIO, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("%w: 关闭临时文件失败: %v", ErrIO, err)
	}
	if err := os.Rename(tmpName, abs); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("%w: 落位失败: %v", ErrIO, err)
	}
	return nil
}

// Move 实现 Driver：优先 rename（零拷贝），跨设备时退化为复制+删除。
func (l *Local) Move(ctx context.Context, from, to string) error {
	fromAbs, fromClean, err := l.resolve(from)
	if err != nil {
		return err
	}
	toAbs, toClean, err := l.resolve(to)
	if err != nil {
		return err
	}
	if fromClean == toClean {
		return nil
	}
	if err := l.guardWritable(toClean); err != nil {
		return err
	}
	if isSubPath(toClean, fromClean) {
		return fmt.Errorf("%w: 不能把目录移动到自身子目录", ErrInvalid)
	}
	if _, err := os.Lstat(fromAbs); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", ErrNotFound, fromClean)
		}
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if _, err := os.Lstat(toAbs); err == nil {
		return fmt.Errorf("%w: %s", ErrExist, toClean)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if err := l.requireParent(pathutil.Dir(toClean)); err != nil {
		return err
	}
	if err := os.Rename(fromAbs, toAbs); err == nil {
		return nil
	}
	if err := l.copyTree(ctx, fromAbs, toAbs); err != nil {
		return err
	}
	if err := os.RemoveAll(fromAbs); err != nil {
		return fmt.Errorf("%w: 删除源失败: %v", ErrIO, err)
	}
	return nil
}

// Copy 实现 Driver（目录深拷贝）。
func (l *Local) Copy(ctx context.Context, from, to string) error {
	fromAbs, fromClean, err := l.resolve(from)
	if err != nil {
		return err
	}
	toAbs, toClean, err := l.resolve(to)
	if err != nil {
		return err
	}
	if fromClean == toClean {
		return fmt.Errorf("%w: 源与目标相同", ErrInvalid)
	}
	if err := l.guardWritable(toClean); err != nil {
		return err
	}
	if isSubPath(toClean, fromClean) {
		return fmt.Errorf("%w: 不能把目录复制到自身子目录", ErrInvalid)
	}
	if _, err := os.Lstat(fromAbs); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", ErrNotFound, fromClean)
		}
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if _, err := os.Lstat(toAbs); err == nil {
		return fmt.Errorf("%w: %s", ErrExist, toClean)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if err := l.requireParent(pathutil.Dir(toClean)); err != nil {
		return err
	}
	return l.copyTree(ctx, fromAbs, toAbs)
}

func (l *Local) copyTree(ctx context.Context, fromAbs, toAbs string) error {
	fi, err := os.Lstat(fromAbs)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: 不支持复制符号链接", ErrInvalid)
	}
	if !fi.IsDir() {
		return copyFile(fromAbs, toAbs, fi.Mode().Perm())
	}
	if err := os.Mkdir(toAbs, fi.Mode().Perm()|0o700); err != nil && !os.IsExist(err) {
		return fmt.Errorf("%w: 创建目录失败: %v", ErrIO, err)
	}
	des, err := os.ReadDir(fromAbs)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	for _, de := range des {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := l.copyTree(ctx, filepath.Join(fromAbs, de.Name()), filepath.Join(toAbs, de.Name())); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("%w: 打开源文件失败: %v", ErrIO, err)
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm&0o777|0o600)
	if err != nil {
		return fmt.Errorf("%w: 创建目标文件失败: %v", ErrIO, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return fmt.Errorf("%w: 复制失败: %v", ErrIO, err)
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	// 保留 mtime，让复制出来的文件与源一致（前端按 mtime 排序）。
	_ = os.Chtimes(dst, fi.ModTime(), fi.ModTime())
	return nil
}

// Delete 实现 Driver（永久删除，目录递归）。
func (l *Local) Delete(ctx context.Context, p string) error {
	abs, clean, err := l.resolve(p)
	if err != nil {
		return err
	}
	if clean == "/" {
		return fmt.Errorf("%w: 不能删除根目录", ErrInvalid)
	}
	if _, err := os.Lstat(abs); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if err := os.RemoveAll(abs); err != nil {
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	return nil
}

// Trash 实现 Driver：rename 进 .trash/<ts>/<原相对路径> 并写 sidecar。
func (l *Local) Trash(ctx context.Context, p string) (string, error) {
	abs, clean, err := l.resolve(p)
	if err != nil {
		return "", err
	}
	if clean == "/" {
		return "", fmt.Errorf("%w: 不能删除根目录", ErrInvalid)
	}
	if err := l.guardWritable(clean); err != nil {
		return "", err
	}
	fi, err := os.Lstat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return "", fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
		return "", fmt.Errorf("%w: %v", ErrIO, err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("%w: 不支持软删符号链接", ErrInvalid)
	}
	ts := TrashTimestamp(l.now())
	trashPath := l.TrashRoot() + ts + "/" + strings.TrimPrefix(clean, "/")
	trashAbs, _, err := l.resolve(trashPath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(trashAbs), 0o755); err != nil {
		return "", fmt.Errorf("%w: 创建回收站目录失败: %v", ErrIO, err)
	}
	if _, err := os.Lstat(trashAbs); err == nil {
		return "", fmt.Errorf("%w: 回收站同名条目已存在", ErrExist)
	}
	if err := os.Rename(abs, trashAbs); err != nil {
		if err := l.copyTree(ctx, abs, trashAbs); err != nil {
			return "", err
		}
		if err := os.RemoveAll(abs); err != nil {
			return "", fmt.Errorf("%w: 删除源失败: %v", ErrIO, err)
		}
	}
	sideAbs, _, err := l.resolve(TrashSidecarPath(trashPath))
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(sideAbs, EncodeTrashMeta(clean, l.now()), 0o644); err != nil {
		return "", fmt.Errorf("%w: 写回收站元数据失败: %v", ErrIO, err)
	}
	return trashPath, nil
}

// Restore 实现 Driver。
func (l *Local) Restore(ctx context.Context, trashPath, to string) error {
	fromAbs, fromClean, err := l.resolve(trashPath)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(fromClean, l.TrashRoot()) {
		return fmt.Errorf("%w: 不是回收站路径", ErrInvalid)
	}
	toAbs, toClean, err := l.resolve(to)
	if err != nil {
		return err
	}
	if err := l.guardWritable(toClean); err != nil {
		return err
	}
	if _, err := os.Lstat(fromAbs); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: 回收站条目已不存在", ErrNotFound)
		}
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if _, err := os.Lstat(toAbs); err == nil {
		return fmt.Errorf("%w: %s", ErrExist, toClean)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if err := l.requireParent(pathutil.Dir(toClean)); err != nil {
		return err
	}
	if err := os.Rename(fromAbs, toAbs); err != nil {
		if err := l.copyTree(ctx, fromAbs, toAbs); err != nil {
			return err
		}
		if err := os.RemoveAll(fromAbs); err != nil {
			return fmt.Errorf("%w: 清理回收站失败: %v", ErrIO, err)
		}
	}
	sideAbs, _, serr := l.resolve(TrashSidecarPath(fromClean))
	if serr == nil {
		_ = os.Remove(sideAbs)
	}
	return nil
}

// TrashList 实现 Driver：扫 .trash 下的 sidecar，反推回收站条目。
func (l *Local) TrashList(ctx context.Context) ([]TrashItem, error) {
	rootAbs := filepath.Join(l.root, ".trash")
	items := make([]TrashItem, 0, 16)
	err := filepath.WalkDir(rootAbs, func(full string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		name, ok := ParseTrashSidecar(d.Name())
		if !ok {
			return nil
		}
		itemAbs := filepath.Join(filepath.Dir(full), name)
		info, err := os.Lstat(itemAbs)
		if err != nil {
			// sidecar 还在但条目已没了：孤儿，跳过（下次 purge 时顺带清掉）。
			return nil
		}
		rel, relErr := filepath.Rel(l.root, itemAbs)
		if relErr != nil {
			return nil
		}
		original := "/" + name
		if data, rerr := os.ReadFile(full); rerr == nil {
			if got := DecodeTrashMeta(data); got != "" {
				original = got
			}
		}
		items = append(items, TrashItem{
			TrashPath: "/" + filepath.ToSlash(rel),
			Name:      name,
			Size:      info.Size(),
			Mtime:     model.FormatTime(info.ModTime()),
			IsDir:     info.IsDir(),
			Original:  original,
		})
		return nil
	})
	if err != nil {
		if os.IsNotExist(err) {
			return items, nil
		}
		return nil, fmt.Errorf("%w: %v", ErrIO, err)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Mtime > items[j].Mtime })
	return items, nil
}

// Walk 实现 Driver。
func (l *Local) Walk(ctx context.Context, p string, maxDepth int, fn func(model.Entry) error) error {
	abs, clean, err := l.resolve(p)
	if err != nil {
		return err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("%w: %s", ErrNotFound, clean)
		}
		return fmt.Errorf("%w: %v", ErrIO, err)
	}
	if !fi.IsDir() {
		return fn(model.New(clean, false, fi.Size(), fi.ModTime()))
	}
	return filepath.WalkDir(abs, func(full string, d os.DirEntry, werr error) error {
		if werr != nil {
			if full == abs {
				return werr
			}
			return nil // 单个子项读失败不影响整树
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if full == abs {
			return nil
		}
		rel, rerr := filepath.Rel(abs, full)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		depth := strings.Count(relSlash, "/") + 1
		if d.IsDir() {
			if maxDepth >= 0 && depth > maxDepth {
				return filepath.SkipDir
			}
			if d.Name() == ".trash" || d.Name() == ".uploads" {
				return filepath.SkipDir
			}
		}
		if strings.HasPrefix(d.Name(), TempPrefix) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		childPath := path.Join(clean, relSlash)
		if err := fn(model.New(childPath, d.IsDir(), info.Size(), info.ModTime())); err != nil {
			return err
		}
		if d.IsDir() && maxDepth >= 0 && depth >= maxDepth {
			return filepath.SkipDir
		}
		return nil
	})
}

// Chtimes 实现 MtimeSetter：上传 finish 后恢复客户端给的 mtime。
func (l *Local) Chtimes(ctx context.Context, p string, t time.Time) error {
	abs, _, err := l.resolve(p)
	if err != nil {
		return err
	}
	if err := os.Chtimes(abs, t, t); err != nil {
		return fmt.Errorf("%w: 设置 mtime 失败: %v", ErrIO, err)
	}
	return nil
}

// isSubPath 判断 child 是否在 parent 之下（含相等）。
func isSubPath(child, parent string) bool {
	if child == parent {
		return true
	}
	if parent == "/" {
		return strings.HasPrefix(child, "/")
	}
	return strings.HasPrefix(child, parent+"/")
}
