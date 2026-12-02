// Package driver 定义存储抽象与两种实现（本地磁盘、S3 兼容）。
//
// 统一错误是本包的核心：handler 只认这五个哨兵错误，再映射成契约里的
// ENOTFOUND/EEXIST/EINVAL/ELIMIT/EIO。驱动内部必须用 fmt.Errorf("%w: ...")
// 包装，不要返回裸 os 错误，否则前端会看到 EIO。
package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"xdrive/internal/model"
)

// 统一错误。
var (
	ErrNotFound = errors.New("路径不存在")
	ErrExist    = errors.New("目标已存在")
	ErrInvalid  = errors.New("参数非法")
	ErrLimit    = errors.New("超出限制")
	ErrIO       = errors.New("存储 IO 错误")
)

const (
	// MaxListEntries 单层列表上限；超过后由 API 层标 truncated。
	MaxListEntries = 10000
	// MaxFileBytesHard 单文件硬上限 32 GiB。
	MaxFileBytesHard int64 = 32 << 30
	// MaxCopyEntries 单次复制/打包递归条目上限。
	MaxCopyEntries = 2000
)

// TrashItem 是回收站条目（GET /api/trash 的 items 元素）。
type TrashItem struct {
	TrashPath string `json:"trashPath"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Mtime     string `json:"mtime"`
	IsDir     bool   `json:"isDir"`
	Original  string `json:"original"`
}

// Driver 是存储抽象。所有路径都是 pathutil.Clean 之后的绝对路径。
type Driver interface {
	// Name 返回驱动名（local / s3）。
	Name() string
	// Root 返回数据根的可读描述（本地是绝对路径，S3 是 s3://bucket）。
	Root() string
	// TrashRoot 返回回收站根路径（本地 "/.trash/"，S3 "/_trash/"）。
	TrashRoot() string

	// List 返回单层条目（目录在前/文件在后由 API 排序，这里不保证）。
	List(ctx context.Context, p string) ([]model.Entry, error)
	// Stat 返回单个条目。
	Stat(ctx context.Context, p string) (*model.Entry, error)
	// Mkdir 创建目录（父目录必须存在）。
	Mkdir(ctx context.Context, p string) error
	// Open 读取 [off, off+n) 区间；n < 0 表示到文件末尾。
	Open(ctx context.Context, p string, off, n int64) (io.ReadCloser, error)
	// Create 写入整个文件（原子落位），已存在则覆盖。
	Create(ctx context.Context, p string, r io.Reader, size int64) error
	// Move 同驱动内移动；S3 用 copy+delete 实现。
	Move(ctx context.Context, from, to string) error
	// Copy 复制（目录深拷贝）。
	Copy(ctx context.Context, from, to string) error
	// Delete 永久删除（目录递归）。
	Delete(ctx context.Context, p string) error

	// Trash 软删到回收站，返回回收站路径（含 sidecar）。
	Trash(ctx context.Context, p string) (string, error)
	// Restore 从回收站恢复；目标已存在返回 ErrExist。
	Restore(ctx context.Context, trashPath, to string) error
	// TrashList 列出回收站条目。
	TrashList(ctx context.Context) ([]TrashItem, error)

	// Walk 深度优先遍历 p 之下（不含 p 自身）；maxDepth < 0 表示不限；
	// depth 从 1 开始（直接子项）。
	Walk(ctx context.Context, p string, maxDepth int, fn func(model.Entry) error) error

	// Close 释放资源。
	Close() error
}

// MtimeSetter 由能保留原始 mtime 的驱动实现（目前只有 local）。
// 上传 finish 后用类型断言调用，S3 没有等价语义就跳过。
type MtimeSetter interface {
	Chtimes(ctx context.Context, p string, t time.Time) error
}

// trashMeta 是回收站 sidecar 内容。
type trashMeta struct {
	Original  string `json:"original"`
	TrashedAt string `json:"trashedAt"`
}

// TrashTimestamp 生成回收站时间戳目录名（UTC，秒精度）。
func TrashTimestamp(t time.Time) string {
	return t.UTC().Format("20060102T150405Z")
}

// TrashMetaName 返回 sidecar 文件名：.<name>.meta.json。
func TrashMetaName(name string) string {
	return "." + name + ".meta.json"
}

// TrashSidecarPath 返回条目的 sidecar 路径（同级、点前缀）。
func TrashSidecarPath(itemPath string) string {
	clean := strings.TrimSuffix(itemPath, "/")
	dir, name := path.Split(clean)
	return dir + TrashMetaName(name)
}

// ParseTrashSidecar 从 sidecar 文件名解析出条目名。
func ParseTrashSidecar(base string) (string, bool) {
	if !strings.HasPrefix(base, ".") || !strings.HasSuffix(base, ".meta.json") {
		return "", false
	}
	name := strings.TrimSuffix(strings.TrimPrefix(base, "."), ".meta.json")
	if name == "" || name == "." || name == ".." {
		return "", false
	}
	return name, true
}

// EncodeTrashMeta 序列化 sidecar 内容。
func EncodeTrashMeta(original string, now time.Time) []byte {
	data, _ := json.Marshal(trashMeta{Original: original, TrashedAt: model.FormatTime(now)})
	return data
}

// DecodeTrashMeta 解析 sidecar；解析失败返回空串由调用方兜底。
func DecodeTrashMeta(data []byte) string {
	var meta trashMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return ""
	}
	return strings.TrimSpace(meta.Original)
}

// TempPrefix 是本地写入时临时文件的前缀（原子 rename 用），
// 列表与遍历都要跳过它，避免用户看到半成品。
const TempPrefix = ".~xd-"

// HiddenAtRoot 判断根目录下的内部路径是否需要隐藏（.trash/.uploads 与 S3 的
// _trash/_uploads），以及写入过程中的临时文件名。
func HiddenAtRoot(name string) bool {
	switch name {
	case ".trash", ".uploads", "_trash", "_uploads":
		return true
	}
	return strings.HasPrefix(name, TempPrefix)
}

// CopyCount 统计 p 之下需要复制的条目数（用于 2000 项限制）。
func CopyCount(ctx context.Context, d Driver, p string, limit int) (int, error) {
	count := 0
	entry, err := d.Stat(ctx, p)
	if err != nil {
		return 0, err
	}
	if !entry.IsDir {
		return 1, nil
	}
	err = d.Walk(ctx, p, -1, func(model.Entry) error {
		count++
		if count > limit {
			return ErrLimit
		}
		return nil
	})
	if errors.Is(err, ErrLimit) {
		return count, ErrLimit
	}
	return count, err
}

// checkSize 校验文件大小上限。
func checkSize(size int64) error {
	if size < 0 {
		return fmt.Errorf("%w: 文件大小非法", ErrInvalid)
	}
	if size > MaxFileBytesHard {
		return fmt.Errorf("%w: 单文件不能超过 32 GiB", ErrLimit)
	}
	return nil
}
