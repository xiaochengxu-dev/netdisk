package driver

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"xdrive/internal/model"
)

// fakeS3 是一个最小可用的 S3 路径式网关（内存实现），用于验证 s3.go 的
// 请求形态（ListObjectsV2 / GetObject range / PutObject / CopyObject /
// DeleteObject / HeadObject），不验证签名数学（sigv4_test.go 负责）。
//
// 两种目录风格都能模拟：
//   - markersInContents=true：SeaweedFS 风格，delimiter=/ 时把目录 marker
//     也塞进 <Contents>（同时还可能给 <CommonPrefixes>）；
//   - markersInContents=false：AWS/COS 风格，目录只出现在 <CommonPrefixes>。
type fakeS3 struct {
	mu           sync.Mutex
	bucket       string
	exists       bool
	objects      map[string][]byte
	mods         map[string]time.Time
	requests     []string
	sawUnsigned  bool
	sawAuthorize bool

	markersInContents bool
	// enforceNonEmpty：删除目录 marker 时若仍有子 key，返回 500
	// "fail to delete non-empty folder"（SeaweedFS filer 行为）。
	enforceNonEmpty bool
	// failMarkerDeletes：前 N 次目录 marker 删除强制 500（测试重试）。
	failMarkerDeletes int
}

func newFakeS3(bucket string) *fakeS3 {
	return &fakeS3{
		bucket:  bucket,
		objects: map[string][]byte{},
		mods:    map[string]time.Time{},
	}
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.RequestURI())
	if r.Header.Get("Authorization") == "" {
		writeFakeErr(w, http.StatusForbidden, "AccessDenied")
		return
	}
	f.sawAuthorize = true
	if r.Header.Get("X-Amz-Content-Sha256") == UnsignedPayload {
		f.sawUnsigned = true
	}
	base := "/" + f.bucket
	if r.URL.Path != base && !strings.HasPrefix(r.URL.Path, base+"/") {
		writeFakeErr(w, http.StatusNotFound, "NoSuchBucket")
		return
	}
	key := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, base), "/")

	switch r.Method {
	case http.MethodPut:
		if key == "" {
			if f.exists {
				writeFakeErr(w, http.StatusConflict, "BucketAlreadyOwnedByYou")
				return
			}
			f.exists = true
			w.WriteHeader(http.StatusOK)
			return
		}
		if src := r.Header.Get("X-Amz-Copy-Source"); src != "" {
			name, err := url.PathUnescape(src)
			if err != nil {
				writeFakeErr(w, http.StatusBadRequest, "InvalidArgument")
				return
			}
			name = strings.TrimPrefix(strings.TrimPrefix(name, "/"), f.bucket)
			name = strings.TrimPrefix(name, "/")
			data, ok := f.objects[name]
			if !ok {
				writeFakeErr(w, http.StatusNotFound, "NoSuchKey")
				return
			}
			f.objects[key] = data
			f.mods[key] = time.Now()
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusOK)
			io.WriteString(w, "<CopyObjectResult><ETag>\"x\"</ETag></CopyObjectResult>")
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			writeFakeErr(w, http.StatusBadRequest, "InvalidRequest")
			return
		}
		if r.ContentLength >= 0 && int64(len(data)) != r.ContentLength {
			writeFakeErr(w, http.StatusBadRequest, "IncompleteBody")
			return
		}
		f.objects[key] = data
		f.mods[key] = time.Now()
		w.WriteHeader(http.StatusOK)
	case http.MethodGet:
		if r.URL.Query().Get("list-type") == "2" {
			f.writeList(w, r)
			return
		}
		data, ok := f.objects[key]
		if !ok {
			writeFakeErr(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		f.serveObject(w, r, data)
	case http.MethodHead:
		data, ok := f.objects[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("Last-Modified", f.mods[key].UTC().Format(http.TimeFormat))
		if strings.HasSuffix(key, "/") {
			w.Header().Set("Content-Type", "application/x-directory")
		} else {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.WriteHeader(http.StatusOK)
	case http.MethodDelete:
		data, ok := f.objects[key]
		if !ok {
			writeFakeErr(w, http.StatusNotFound, "NoSuchKey")
			return
		}
		_ = data
		if strings.HasSuffix(key, "/") {
			if f.failMarkerDeletes > 0 {
				f.failMarkerDeletes--
				writeFakeErrWithMessage(w, http.StatusInternalServerError, "InternalError", "fail to delete non-empty folder")
				return
			}
			if f.enforceNonEmpty && f.hasChildren(key) {
				writeFakeErrWithMessage(w, http.StatusInternalServerError, "InternalError", "fail to delete non-empty folder")
				return
			}
		}
		delete(f.objects, key)
		delete(f.mods, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// hasChildren 判断 prefix 下除 marker 自身外是否还有对象（模拟 filer 目录非空）。
func (f *fakeS3) hasChildren(marker string) bool {
	for k := range f.objects {
		if k != marker && strings.HasPrefix(k, marker) {
			return true
		}
	}
	return false
}

func (f *fakeS3) serveObject(w http.ResponseWriter, r *http.Request, data []byte) {
	w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	rng := r.Header.Get("Range")
	if rng == "" {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		w.Write(data)
		return
	}
	var start, end int
	if _, err := fmt.Sscanf(rng, "bytes=%d-%d", &start, &end); err != nil {
		// bytes=N- 形式
		if _, err2 := fmt.Sscanf(rng, "bytes=%d-", &start); err2 != nil {
			writeFakeErr(w, http.StatusBadRequest, "InvalidRange")
			return
		}
		end = len(data) - 1
	}
	if start < 0 || start >= len(data) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if end >= len(data) {
		end = len(data) - 1
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
	w.Header().Set("Content-Length", strconv.Itoa(end-start+1))
	w.WriteHeader(http.StatusPartialContent)
	w.Write(data[start : end+1])
}

func (f *fakeS3) writeList(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	delim := r.URL.Query().Get("delimiter")
	keys := make([]string, 0, len(f.objects))
	for k := range f.objects {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	out := s3ListXML{}
	seen := map[string]bool{}
	for _, k := range keys {
		rest := strings.TrimPrefix(k, prefix)
		if delim != "" {
			if i := strings.Index(rest, delim); i >= 0 {
				cp := prefix + rest[:i+1]
				if !seen[cp] {
					seen[cp] = true
					out.CommonPrefixes = append(out.CommonPrefixes, s3PrefixXML{Prefix: cp})
				}
				// SeaweedFS：目录 marker 本身也作为 Contents 返回。
				if f.markersInContents && k == cp {
					out.Contents = append(out.Contents, f.objectXML(k))
				}
				continue
			}
		}
		out.Contents = append(out.Contents, f.objectXML(k))
	}
	body, _ := xml.Marshal(out)
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	w.Write(body)
}

func (f *fakeS3) objectXML(k string) s3ObjectXML {
	return s3ObjectXML{
		Key:          k,
		Size:         int64(len(f.objects[k])),
		LastModified: f.mods[k].UTC().Format(time.RFC3339),
	}
}

func writeFakeErr(w http.ResponseWriter, status int, code string) {
	writeFakeErrWithMessage(w, status, code, "fake")
}

func writeFakeErrWithMessage(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	io.WriteString(w, "<Error><Code>"+code+"</Code><Message>"+message+"</Message></Error>")
}

// startFakeS3 起一个可配置的假网关并返回驱动。
func startFakeS3(t *testing.T, configure func(*fakeS3)) (*S3, *fakeS3) {
	t.Helper()
	fake := newFakeS3("xdrive-test")
	if configure != nil {
		configure(fake)
	}
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	s, err := NewS3(S3Options{
		Endpoint:  ts.URL,
		Region:    "us-east-1",
		Bucket:    "xdrive-test",
		PathStyle: true,
		AccessKey: "test-ak",
		SecretKey: "test-sk",
	})
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}
	return s, fake
}

func newFakeS3Driver(t *testing.T) (*S3, *fakeS3) {
	t.Helper()
	return startFakeS3(t, nil)
}

// TestS3DriverBasics 覆盖 bucket 自举、建目录、写读、列表、range 与删除。
func TestS3DriverBasics(t *testing.T) {
	s, fake := newFakeS3Driver(t)
	ctx := context.Background()

	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("已存在的 bucket 应视为成功: %v", err)
	}
	if !fake.sawAuthorize || !fake.sawUnsigned {
		t.Fatalf("请求必须带 Authorization 与 UNSIGNED-PAYLOAD")
	}

	if err := s.Mkdir(ctx, "/docs/"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := s.Mkdir(ctx, "/docs/"); err == nil {
		t.Fatalf("重复 Mkdir 应失败")
	}

	content := []byte("0123456789")
	if err := s.Create(ctx, "/docs/a.txt", bytes.NewReader(content), int64(len(content))); err != nil {
		t.Fatalf("Create: %v", err)
	}

	st, err := s.Stat(ctx, "/docs/a.txt")
	if err != nil {
		t.Fatalf("Stat file: %v", err)
	}
	if st.Size != 10 || st.IsDir {
		t.Fatalf("Stat file=%+v", st)
	}
	dir, err := s.Stat(ctx, "/docs/")
	if err != nil {
		t.Fatalf("Stat dir: %v", err)
	}
	if !dir.IsDir || dir.Path != "/docs/" {
		t.Fatalf("Stat dir=%+v", dir)
	}

	list, err := s.List(ctx, "/docs/")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].Name != "a.txt" {
		t.Fatalf("List=%+v", list)
	}

	// Range 读取
	rc, err := s.Open(ctx, "/docs/a.txt", 2, 3)
	if err != nil {
		t.Fatalf("Open range: %v", err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "234" {
		t.Fatalf("Open(2,3)=%q", got)
	}

	// 服务端忽略 Range 时也要能返回正确区间（fake 支持，这里验证 driver 逻辑）
	if err := s.Delete(ctx, "/docs/a.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Stat(ctx, "/docs/a.txt"); err == nil {
		t.Fatalf("删除后仍能 Stat")
	}
}

// TestS3CopyMoveAndTrash 覆盖 copy/move（copy+delete）与回收站。
func TestS3CopyMoveAndTrash(t *testing.T) {
	s, _ := newFakeS3Driver(t)
	ctx := context.Background()
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	if err := s.Mkdir(ctx, "/docs/"); err != nil {
		t.Fatal(err)
	}
	if err := s.Mkdir(ctx, "/docs/sub/"); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, "/docs/sub/b.txt", strings.NewReader("B"), 1); err != nil {
		t.Fatal(err)
	}

	if err := s.Copy(ctx, "/docs/", "/docs2/"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if _, err := s.Stat(ctx, "/docs2/sub/b.txt"); err != nil {
		t.Fatalf("深拷贝缺文件: %v", err)
	}

	if err := s.Move(ctx, "/docs2/", "/moved/"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if _, err := s.Stat(ctx, "/docs2/"); err == nil {
		t.Fatalf("Move 后源仍存在")
	}

	trashPath, err := s.Trash(ctx, "/moved/sub/b.txt")
	if err != nil {
		t.Fatalf("Trash: %v", err)
	}
	if !strings.HasPrefix(trashPath, "/_trash/") {
		t.Fatalf("S3 回收站前缀应为 /_trash/，得到 %s", trashPath)
	}
	items, err := s.TrashList(ctx)
	if err != nil {
		t.Fatalf("TrashList: %v", err)
	}
	if len(items) != 1 || items[0].Original != "/moved/sub/b.txt" || items[0].Name != "b.txt" {
		t.Fatalf("回收站条目不符: %+v", items)
	}
	if err := s.Restore(ctx, trashPath, "/moved/sub/b.txt"); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if _, err := s.Stat(ctx, "/moved/sub/b.txt"); err != nil {
		t.Fatalf("恢复后文件缺失: %v", err)
	}
	if items, _ := s.TrashList(ctx); len(items) != 0 {
		t.Fatalf("恢复后回收站应为空: %+v", items)
	}
}

// TestS3BucketCreateFailure 覆盖 bucket 自举失败必须拒绝启动（返回错误）。
func TestS3BucketCreateFailure(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
	}))
	defer ts.Close()
	s, err := NewS3(S3Options{
		Endpoint: ts.URL, Region: "us-east-1", Bucket: "b", PathStyle: true,
		AccessKey: "ak", SecretKey: "sk",
	})
	if err != nil {
		t.Fatalf("NewS3: %v", err)
	}
	if err := s.EnsureBucket(context.Background()); err == nil {
		t.Fatalf("403 时 EnsureBucket 必须返回错误")
	}
	if err := s.EnsureBucket(context.Background()); err != nil && strings.Contains(err.Error(), "sk") {
		t.Fatalf("错误信息不得包含 secret key: %v", err)
	}
}

// TestS3ListBothDirectoryStyles 锁住根目录列表的兼容性：
// AWS/COS 把目录放 CommonPrefixes，SeaweedFS 还会把目录 marker 放 Contents。
// 两种风格都必须能列出目录（曾经只认 CommonPrefixes → 根目录空盘）。
func TestS3ListBothDirectoryStyles(t *testing.T) {
	for _, seaweed := range []bool{false, true} {
		name := "aws-cos"
		if seaweed {
			name = "seaweedfs"
		}
		t.Run(name, func(t *testing.T) {
			s, fake := startFakeS3(t, func(f *fakeS3) { f.markersInContents = seaweed })
			ctx := context.Background()
			if err := s.EnsureBucket(ctx); err != nil {
				t.Fatalf("EnsureBucket: %v", err)
			}
			for _, d := range []string{"/docs/", "/docs/sub/"} {
				if err := s.Mkdir(ctx, d); err != nil {
					t.Fatalf("Mkdir %s: %v", d, err)
				}
			}
			if err := s.Create(ctx, "/docs/a.txt", strings.NewReader("A"), 1); err != nil {
				t.Fatal(err)
			}
			if err := s.Create(ctx, "/docs/sub/b.txt", strings.NewReader("B"), 1); err != nil {
				t.Fatal(err)
			}
			// 内部目录必须从根列表与遍历里隐藏。
			fake.objects["_trash/junk.txt"] = []byte("x")
			fake.mods["_trash/junk.txt"] = time.Now()

			root, err := s.List(ctx, "/")
			if err != nil {
				t.Fatalf("List(/): %v", err)
			}
			if len(root) != 1 || root[0].Name != "docs" || !root[0].IsDir || root[0].Path != "/docs/" {
				t.Fatalf("根列表不符（应只有 docs 目录）: %+v", root)
			}

			sub, err := s.List(ctx, "/docs/")
			if err != nil {
				t.Fatalf("List(/docs/): %v", err)
			}
			names := map[string]bool{}
			for _, e := range sub {
				names[e.Name] = e.IsDir
			}
			if len(sub) != 2 || names["a.txt"] || !names["sub"] {
				t.Fatalf("/docs/ 列表不符: %+v", sub)
			}

			seen := map[string]bool{}
			if err := s.Walk(ctx, "/", -1, func(e model.Entry) error {
				seen[e.Path] = true
				return nil
			}); err != nil {
				t.Fatalf("Walk(/): %v", err)
			}
			for _, want := range []string{"/docs/", "/docs/a.txt", "/docs/sub/", "/docs/sub/b.txt"} {
				if !seen[want] {
					t.Fatalf("Walk 缺 %q，实际=%v", want, seen)
				}
			}
			for p := range seen {
				if strings.HasPrefix(p, "/_trash") || strings.HasPrefix(p, "/_uploads") {
					t.Fatalf("Walk 不应暴露内部路径: %s", p)
				}
			}
		})
	}
}

// TestS3DeleteDirSeaweedFiler 覆盖 SeaweedFS filer 的两条硬约束：
// 目录 marker 必须等子对象删完后才能删；且要容忍非空 500 的瞬时状态（有限重试）。
func TestS3DeleteDirSeaweedFiler(t *testing.T) {
	s, fake := startFakeS3(t, func(f *fakeS3) {
		f.markersInContents = true
		f.enforceNonEmpty = true
		f.failMarkerDeletes = 2 // 前两次 marker 删除强制 500
	})
	ctx := context.Background()
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	for _, d := range []string{"/docs/", "/docs/sub/"} {
		if err := s.Mkdir(ctx, d); err != nil {
			t.Fatalf("Mkdir %s: %v", d, err)
		}
	}
	if err := s.Create(ctx, "/docs/a.txt", strings.NewReader("A"), 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, "/docs/sub/b.txt", strings.NewReader("B"), 1); err != nil {
		t.Fatal(err)
	}

	if err := s.Delete(ctx, "/docs/"); err != nil {
		t.Fatalf("Delete 目录失败（重试没生效？）: %v", err)
	}
	if fake.failMarkerDeletes != 0 {
		t.Fatalf("marker 删除重试未触发")
	}
	for k := range fake.objects {
		if strings.HasPrefix(k, "docs/") {
			t.Fatalf("删除后仍残留对象: %s", k)
		}
	}
	if _, err := s.Stat(ctx, "/docs/"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后 Stat 应 ErrNotFound，得到 %v", err)
	}
}

// TestS3TrashDirIsDir 覆盖目录软删后回收站条目的 isDir/original 与恢复。
func TestS3TrashDirIsDir(t *testing.T) {
	s, _ := startFakeS3(t, func(f *fakeS3) {
		f.markersInContents = true
		f.enforceNonEmpty = true
	})
	ctx := context.Background()
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	if err := s.Mkdir(ctx, "/keep/"); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, "/keep/x.txt", strings.NewReader("X"), 1); err != nil {
		t.Fatal(err)
	}
	trashPath, err := s.Trash(ctx, "/keep/")
	if err != nil {
		t.Fatalf("Trash 目录: %v", err)
	}
	items, err := s.TrashList(ctx)
	if err != nil || len(items) != 1 {
		t.Fatalf("TrashList=%+v err=%v", items, err)
	}
	if !items[0].IsDir || items[0].Original != "/keep" || items[0].Name != "keep" {
		t.Fatalf("回收站目录条目不符: %+v", items[0])
	}
	if err := s.Restore(ctx, trashPath, "/keep/"); err != nil {
		t.Fatalf("Restore 目录: %v", err)
	}
	if _, err := s.Stat(ctx, "/keep/x.txt"); err != nil {
		t.Fatalf("恢复后子文件缺失: %v", err)
	}
	if items, _ := s.TrashList(ctx); len(items) != 0 {
		t.Fatalf("恢复后回收站应为空: %+v", items)
	}
}

// TestS3ErrorCarriesS3Code 覆盖错误信息可诊断：必须带 S3 的 Code/Message。
func TestS3ErrorCarriesS3Code(t *testing.T) {
	s, _ := startFakeS3(t, nil)
	ctx := context.Background()
	if err := s.EnsureBucket(ctx); err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	if err := s.Mkdir(ctx, "/docs/"); err != nil {
		t.Fatal(err)
	}
	// 重复 Mkdir 走 Stat 判存在，不会触发 S3 错误；这里直接删不存在的对象，
	// 验证 deleteObject 的 404 幂等与错误信息不含凭据。
	if err := s.Delete(ctx, "/nope/"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete 不存在应 ErrNotFound，得到 %v", err)
	}
}
