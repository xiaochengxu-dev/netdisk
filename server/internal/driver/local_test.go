package driver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"xdrive/internal/model"
)

func newLocalDriver(t *testing.T) *Local {
	t.Helper()
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func createStr(t *testing.T, l *Local, p, content string) {
	t.Helper()
	if err := l.Create(context.Background(), p, strings.NewReader(content), int64(len(content))); err != nil {
		t.Fatalf("Create(%s): %v", p, err)
	}
}

// TestLocalMkdirListStat 覆盖建目录、单层列表、stat 与内部目录隐藏。
func TestLocalMkdirListStat(t *testing.T) {
	l := newLocalDriver(t)
	ctx := context.Background()

	if err := l.Mkdir(ctx, "/docs/"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := l.Mkdir(ctx, "/docs/"); !errors.Is(err, ErrExist) {
		t.Fatalf("重复 Mkdir 应 ErrExist，得到 %v", err)
	}
	if err := l.Mkdir(ctx, "/nope/child/"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("父目录不存在应 ErrNotFound，得到 %v", err)
	}
	createStr(t, l, "/docs/a.txt", "hello")

	list, err := l.List(ctx, "/")
	if err != nil {
		t.Fatalf("List(/): %v", err)
	}
	var sawDocs bool
	for _, e := range list {
		if e.Name == ".trash" || e.Name == ".uploads" {
			t.Fatalf("根列表不应出现内部目录 %q", e.Name)
		}
		if e.Name == "docs" {
			sawDocs = true
			if !e.IsDir || e.Path != "/docs/" || e.Kind != "folder" {
				t.Fatalf("docs 条目不符: %+v", e)
			}
		}
	}
	if !sawDocs {
		t.Fatalf("根列表缺少 docs")
	}

	list, err = l.List(ctx, "/docs/")
	if err != nil {
		t.Fatalf("List(/docs/): %v", err)
	}
	if len(list) != 1 || list[0].Name != "a.txt" || list[0].Size != 5 || list[0].Kind != "text" {
		t.Fatalf("docs 列表不符: %+v", list)
	}

	st, err := l.Stat(ctx, "/docs/")
	if err != nil || !st.IsDir {
		t.Fatalf("Stat(/docs/)=%+v err=%v", st, err)
	}
	st, err = l.Stat(ctx, "/docs/a.txt")
	if err != nil || st.Size != 5 {
		t.Fatalf("Stat(a.txt)=%+v err=%v", st, err)
	}
	if _, err := l.Stat(ctx, "/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Stat(missing) 应 ErrNotFound，得到 %v", err)
	}
	if _, err := l.List(ctx, "/missing/"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("List(missing) 应 ErrNotFound，得到 %v", err)
	}
}

// TestLocalRangeRead 覆盖 Open 的 off/n 语义与边界。
func TestLocalRangeRead(t *testing.T) {
	l := newLocalDriver(t)
	ctx := context.Background()
	createStr(t, l, "/f.bin", "0123456789")

	rc, err := l.Open(ctx, "/f.bin", 2, 3)
	if err != nil {
		t.Fatalf("Open range: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "234" {
		t.Fatalf("Open(2,3)=%q", got)
	}

	rc, err = l.Open(ctx, "/f.bin", 7, -1)
	if err != nil {
		t.Fatalf("Open tail: %v", err)
	}
	got, _ = io.ReadAll(rc)
	rc.Close()
	if string(got) != "789" {
		t.Fatalf("Open(7,-1)=%q", got)
	}

	if _, err := l.Open(ctx, "/f.bin", 11, 1); !errors.Is(err, ErrInvalid) {
		t.Fatalf("越界 offset 应 ErrInvalid，得到 %v", err)
	}
	if _, err := l.Open(ctx, "/nope", 0, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不存在应 ErrNotFound，得到 %v", err)
	}
}

// TestLocalCreateAtomic 覆盖原子落位、字节校验与覆盖写。
func TestLocalCreateAtomic(t *testing.T) {
	l := newLocalDriver(t)
	ctx := context.Background()

	createStr(t, l, "/f.bin", "0123456789")
	createStr(t, l, "/f.bin", "xyz") // 覆盖
	rc, err := l.Open(ctx, "/f.bin", 0, -1)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "xyz" {
		t.Fatalf("覆盖后内容=%q", got)
	}

	// 声明 size 与实际字节不符 → ErrIO，且不留半成品
	err = l.Create(ctx, "/bad.bin", strings.NewReader("abc"), 5)
	if !errors.Is(err, ErrIO) {
		t.Fatalf("size 不符应 ErrIO，得到 %v", err)
	}
	if _, serr := l.Stat(ctx, "/bad.bin"); !errors.Is(serr, ErrNotFound) {
		t.Fatalf("失败后不应留下目标文件: %v", serr)
	}

	// 超过 32 GiB → ErrLimit（不真正写盘）
	if err := l.Create(ctx, "/huge.bin", strings.NewReader(""), 33<<30); !errors.Is(err, ErrLimit) {
		t.Fatalf("超限应 ErrLimit，得到 %v", err)
	}
}

// TestLocalCopyMove 覆盖深拷贝、移动、以及「复制到自身子目录」的保护。
func TestLocalCopyMove(t *testing.T) {
	l := newLocalDriver(t)
	ctx := context.Background()
	if err := l.Mkdir(ctx, "/docs/"); err != nil {
		t.Fatal(err)
	}
	if err := l.Mkdir(ctx, "/docs/sub/"); err != nil {
		t.Fatal(err)
	}
	createStr(t, l, "/docs/a.txt", "A")
	createStr(t, l, "/docs/sub/b.txt", "B")

	if err := l.Copy(ctx, "/docs/", "/docs2/"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	st, err := l.Stat(ctx, "/docs2/sub/b.txt")
	if err != nil || st.Size != 1 {
		t.Fatalf("深拷贝缺文件: %+v err=%v", st, err)
	}
	// 深拷贝是独立的：改源不影响目标
	createStr(t, l, "/docs/a.txt", "AAA")
	st, _ = l.Stat(ctx, "/docs2/a.txt")
	if st.Size != 1 {
		t.Fatalf("拷贝不是深拷贝: size=%d", st.Size)
	}

	// 复制到自身子目录 → ErrInvalid
	if err := l.Copy(ctx, "/docs/", "/docs/inner/"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("自嵌套复制应 ErrInvalid，得到 %v", err)
	}

	if err := l.Move(ctx, "/docs2/", "/moved/"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if _, err := l.Stat(ctx, "/docs2/"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Move 后源仍存在")
	}
	if st, err := l.Stat(ctx, "/moved/a.txt"); err != nil || st.Size != 1 {
		t.Fatalf("Move 后目标缺失: %v", err)
	}
}

// TestLocalTrashRestorePurge 覆盖软删（含 sidecar）、回收站列举、恢复与彻底删除。
func TestLocalTrashRestorePurge(t *testing.T) {
	l := newLocalDriver(t)
	ctx := context.Background()
	if err := l.Mkdir(ctx, "/docs/"); err != nil {
		t.Fatal(err)
	}
	createStr(t, l, "/docs/a.txt", "A")

	trashPath, err := l.Trash(ctx, "/docs/a.txt")
	if err != nil {
		t.Fatalf("Trash: %v", err)
	}
	if !strings.HasPrefix(trashPath, "/.trash/") || !strings.HasSuffix(trashPath, "/docs/a.txt") {
		t.Fatalf("回收站路径不符: %s", trashPath)
	}
	if _, err := l.Stat(ctx, "/docs/a.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("软删后原路径仍存在")
	}
	// sidecar 记录原路径
	side := TrashSidecarPath(trashPath)
	rc, err := l.Open(ctx, side, 0, -1)
	if err != nil {
		t.Fatalf("sidecar 缺失: %v", err)
	}
	data, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Contains(data, []byte(`"/docs/a.txt"`)) {
		t.Fatalf("sidecar 内容不对: %s", data)
	}

	items, err := l.TrashList(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("TrashList=%+v err=%v", items, err)
	}
	if items[0].Original != "/docs/a.txt" || items[0].Name != "a.txt" || items[0].Size != 1 {
		t.Fatalf("回收站条目不符: %+v", items[0])
	}

	// 恢复
	if err := l.Restore(ctx, trashPath, "/docs/a.txt"); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if st, err := l.Stat(ctx, "/docs/a.txt"); err != nil || st.Size != 1 {
		t.Fatalf("恢复后文件缺失: %v", err)
	}
	items, _ = l.TrashList(ctx)
	if len(items) != 0 {
		t.Fatalf("恢复后回收站应为空: %+v", items)
	}
	// 恢复会删 sidecar
	if _, err := l.Stat(ctx, side); !errors.Is(err, ErrNotFound) {
		t.Fatalf("恢复后 sidecar 应被删除")
	}

	// 目录软删 + 彻底删除
	if err := l.Mkdir(ctx, "/dir/"); err != nil {
		t.Fatal(err)
	}
	createStr(t, l, "/dir/x.txt", "X")
	dirTrash, err := l.Trash(ctx, "/dir/")
	if err != nil {
		t.Fatalf("Trash dir: %v", err)
	}
	if _, err := l.Stat(ctx, dirTrash+"/x.txt"); err != nil {
		t.Fatalf("目录软删后回收站里缺子文件: %v", err)
	}
	if err := l.Delete(ctx, dirTrash); err != nil {
		t.Fatalf("Delete trash: %v", err)
	}
	if err := l.Delete(ctx, TrashSidecarPath(dirTrash)); err != nil {
		t.Fatalf("Delete sidecar: %v", err)
	}
	items, _ = l.TrashList(ctx)
	if len(items) != 0 {
		t.Fatalf("彻底删除后回收站应为空: %+v", items)
	}
}

// TestLocalWalk 覆盖遍历深度语义。
func TestLocalWalk(t *testing.T) {
	l := newLocalDriver(t)
	ctx := context.Background()
	if err := l.Mkdir(ctx, "/a/"); err != nil {
		t.Fatal(err)
	}
	if err := l.Mkdir(ctx, "/a/b/"); err != nil {
		t.Fatal(err)
	}
	createStr(t, l, "/a/x.txt", "x")
	createStr(t, l, "/a/b/y.txt", "y")

	collect := func(maxDepth int) map[string]bool {
		t.Helper()
		seen := map[string]bool{}
		if err := l.Walk(ctx, "/", maxDepth, func(e model.Entry) error {
			seen[e.Path] = true
			return nil
		}); err != nil {
			t.Fatalf("Walk(maxDepth=%d): %v", maxDepth, err)
		}
		return seen
	}

	all := collect(-1)
	for _, want := range []string{"/a/", "/a/b/", "/a/x.txt", "/a/b/y.txt"} {
		if !all[want] {
			t.Fatalf("全量 Walk 缺少 %q: %v", want, all)
		}
	}

	shallow := collect(1)
	if len(shallow) != 1 || !shallow["/a/"] {
		t.Fatalf("maxDepth=1 只应有直接子项: %v", shallow)
	}

	sub := map[string]bool{}
	if err := l.Walk(ctx, "/a/", 1, func(e model.Entry) error {
		sub[e.Path] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !sub["/a/x.txt"] || !sub["/a/b/"] || len(sub) != 2 {
		t.Fatalf("maxDepth=1 from /a/ 不符: %v", sub)
	}
}
