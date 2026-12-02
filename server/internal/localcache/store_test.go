package localcache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T, maxBytes, maxFileBytes int64) *Store {
	t.Helper()
	s, err := Open(t.TempDir(), maxBytes, maxFileBytes, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return s
}

func putString(t *testing.T, s *Store, p, body string, mtime time.Time) PutResult {
	t.Helper()
	res, err := s.Put(p, mtime, strings.NewReader(body))
	if err != nil {
		t.Fatalf("Put(%q): %v", p, err)
	}
	return res
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// 1. 写 → 读命中：字节一致、ETag=sha256(内容)、Last-Modified 来自 mtime。
func TestPutGetHit(t *testing.T) {
	s := newStore(t, 1<<20, 1<<20)
	body := "云匣本地缓存\nsecond line\n"
	mtime := time.Date(2026, 12, 2, 7, 13, 43, 0, time.UTC)

	res := putString(t, s, "/docs/a.txt", body, mtime)
	if res.Bytes != int64(len(body)) {
		t.Fatalf("bytes=%d want=%d", res.Bytes, len(body))
	}
	if res.Entries != 1 || res.Evicted != 0 {
		t.Fatalf("entries=%d evicted=%d want 1/0", res.Entries, res.Evicted)
	}

	key := Key("/docs/a.txt")
	metaPath := filepath.Join(s.Dir(), key+".json")
	raw, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatalf("读 meta: %v", err)
	}
	var m meta
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("解析 meta: %v", err)
	}
	if m.Path != "/docs/a.txt" || m.Size != int64(len(body)) {
		t.Fatalf("meta path/size 不对: %+v", m)
	}
	if m.ETag != sha256Hex([]byte(body)) {
		t.Fatalf("meta.etag=%s want=%s", m.ETag, sha256Hex([]byte(body)))
	}
	if m.Mtime != "2026-12-02T07:13:43Z" {
		t.Fatalf("meta.mtime=%q want=2026-12-02T07:13:43Z", m.Mtime)
	}
	if m.CreatedAt == "" || m.LastUsed == "" {
		t.Fatalf("meta 缺 createdAt/lastUsed: %+v", m)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(metaPath)
		if err != nil {
			t.Fatalf("stat meta: %v", err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("meta 权限=%v want 0600", st.Mode().Perm())
		}
	}

	f, ent, err := s.Get("/docs/a.txt")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer f.Close()
	got, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, []byte(body)) {
		t.Fatalf("字节不一致: %q", got)
	}
	if ent.ETag != sha256Hex([]byte(body)) {
		t.Fatalf("entry.etag=%s want=%s", ent.ETag, sha256Hex([]byte(body)))
	}
	if ent.Size != int64(len(body)) {
		t.Fatalf("entry.size=%d want=%d", ent.Size, len(body))
	}
	if !ent.Mtime.Equal(mtime) {
		t.Fatalf("entry.mtime=%v want=%v", ent.Mtime, mtime)
	}
	if st := s.Stats(); st.Entries != 1 || st.Bytes != int64(len(body)) {
		t.Fatalf("stats=%+v", st)
	}
}

// 2a. 路径校验：非法输入一律 ErrInvalid，且不会创建任何缓存文件。
func TestValidatePathRejects(t *testing.T) {
	bad := []string{
		"",
		"foo.txt",                 // 无前导 /
		"../../etc/passwd",        // 穿越
		"/a/../../etc/passwd",     // 穿越（藏在中间）
		"/a\x00b",                 // NUL
		"/a\\b",                   // 反斜杠
		strings.Repeat("/x", 600), // >1024 字节
	}
	for _, p := range bad {
		if err := validatePath(p); !errors.Is(err, ErrInvalid) {
			t.Fatalf("validatePath(%q) err=%v want ErrInvalid", p, err)
		}
	}
	good := []string{"/a.txt", "/", "/中文/目录/文件.md", "/a..b.txt"}
	for _, p := range good {
		if err := validatePath(p); err != nil {
			t.Fatalf("validatePath(%q) 应通过: %v", p, err)
		}
	}
}

func TestPutRejectsInvalidPath(t *testing.T) {
	s := newStore(t, 1<<20, 1<<20)
	for _, p := range []string{"../../etc/passwd", "foo.txt", "/a\x00b"} {
		if _, err := s.Put(p, time.Time{}, strings.NewReader("x")); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Put(%q) err=%v want ErrInvalid", p, err)
		}
	}
	if st := s.Stats(); st.Entries != 0 || st.Bytes != 0 {
		t.Fatalf("非法写入不应产生条目: %+v", st)
	}
	des, err := os.ReadDir(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range des {
		if isCacheFileName(de.Name()) {
			t.Fatalf("非法写入留下了文件: %s", de.Name())
		}
	}
}

// 2b. 超过 maxFileBytes → ErrTooLarge，且不落盘；恰好等于上限可以写。
func TestPutRejectsOversize(t *testing.T) {
	s := newStore(t, 1<<20, 16)
	if _, err := s.Put("/big.bin", time.Time{}, strings.NewReader(strings.Repeat("x", 17))); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err=%v want ErrTooLarge", err)
	}
	if st := s.Stats(); st.Entries != 0 || st.Bytes != 0 {
		t.Fatalf("超限不应产生条目: %+v", st)
	}
	des, err := os.ReadDir(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range des {
		if isCacheFileName(de.Name()) {
			t.Fatalf("超限写入留下了文件: %s", de.Name())
		}
	}
	res := putString(t, s, "/exact.bin", strings.Repeat("y", 16), time.Time{})
	if res.Bytes != 16 || res.Entries != 1 {
		t.Fatalf("恰好等于上限应成功: %+v", res)
	}
}

// 3. LRU：容量 = 3 个文件，写第 4 个后最老的被淘汰，evicted>=1。
func TestLRUEvictsOldest(t *testing.T) {
	const size = 100
	s := newStore(t, 3*size, 1<<20)
	base := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	for i, p := range []string{"/f1", "/f2", "/f3"} {
		putString(t, s, p, strings.Repeat(string(rune('a'+i)), size), base)
	}
	res := putString(t, s, "/f4", strings.Repeat("d", size), base)
	if res.Evicted < 1 {
		t.Fatalf("evicted=%d want >=1", res.Evicted)
	}
	st := s.Stats()
	if st.Entries != 3 {
		t.Fatalf("entries=%d want 3", st.Entries)
	}
	if st.Bytes > 3*size {
		t.Fatalf("bytes=%d 超过上限 %d", st.Bytes, 3*size)
	}
	if _, _, err := s.Get("/f1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("最老的 /f1 应被淘汰，err=%v", err)
	}
	for _, p := range []string{"/f2", "/f3", "/f4"} {
		f, _, err := s.Get(p)
		if err != nil {
			t.Fatalf("%s 应还在: %v", p, err)
		}
		_ = f.Close()
	}
}

// 5. 损坏的 .json：重启时丢弃并删除该条，其它条目照常。
func TestOpenDropsCorruptMeta(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, 1<<20, 1<<20, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	putString(t, s, "/good.txt", "good", time.Time{})
	putString(t, s, "/bad.txt", "bad", time.Time{})

	badKey := Key("/bad.txt")
	if err := os.WriteFile(filepath.Join(dir, badKey+".json"), []byte("{这不是 JSON"), 0o600); err != nil {
		t.Fatal(err)
	}

	s2, err := Open(dir, 1<<20, 1<<20, nil)
	if err != nil {
		t.Fatalf("重新 Open: %v", err)
	}
	if st := s2.Stats(); st.Entries != 1 {
		t.Fatalf("entries=%d want 1（损坏条目应被丢弃）", st.Entries)
	}
	for _, suffix := range []string{".json", ".bin"} {
		if _, err := os.Stat(filepath.Join(dir, badKey+suffix)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("损坏条目 %s 应被删除，stat err=%v", badKey+suffix, err)
		}
	}
	f, ent, err := s2.Get("/good.txt")
	if err != nil {
		t.Fatalf("正常条目应保留: %v", err)
	}
	body, _ := io.ReadAll(f)
	_ = f.Close()
	if string(body) != "good" {
		t.Fatalf("正常条目内容=%q", body)
	}
	if ent.ETag != sha256Hex([]byte("good")) {
		t.Fatalf("etag=%s", ent.ETag)
	}
}

// 元数据与 .bin 长度不一致（外部改坏）也按损坏处理。
func TestOpenDropsSizeMismatch(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir, 1<<20, 1<<20, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	putString(t, s, "/a.txt", "1234", time.Time{})
	key := Key("/a.txt")
	if err := os.WriteFile(filepath.Join(dir, key+".bin"), []byte("12"), 0o600); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(dir, 1<<20, 1<<20, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if st := s2.Stats(); st.Entries != 0 {
		t.Fatalf("长度不一致的条目应被丢弃: %+v", st)
	}
}

// Delete 幂等；Get 未命中返回 ErrNotFound。
func TestDeleteIdempotent(t *testing.T) {
	s := newStore(t, 1<<20, 1<<20)
	putString(t, s, "/a.txt", "abc", time.Time{})
	for i := 0; i < 2; i++ {
		if err := s.Delete("/a.txt"); err != nil {
			t.Fatalf("Delete 第 %d 次: %v", i+1, err)
		}
	}
	if st := s.Stats(); st.Entries != 0 || st.Bytes != 0 {
		t.Fatalf("stats=%+v", st)
	}
	if _, _, err := s.Get("/a.txt"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err=%v want ErrNotFound", err)
	}
}

func TestKeyStable(t *testing.T) {
	if Key("/a.txt") != Key("/a.txt") {
		t.Fatal("Key 不稳定")
	}
	if Key("/a.txt") == Key("/b.txt") {
		t.Fatal("不同路径键冲突")
	}
	if len(Key("/a.txt")) != 64 {
		t.Fatalf("键长度=%d", len(Key("/a.txt")))
	}
}
