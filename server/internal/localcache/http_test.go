package localcache

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testVersion = "0.1.0"

func newTestServer(t *testing.T, maxBytes, maxFileBytes int64) (*Store, *httptest.Server) {
	t.Helper()
	s, err := Open(t.TempDir(), maxBytes, maxFileBytes, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	ts := httptest.NewServer(NewHandler(s, testVersion, nil))
	t.Cleanup(ts.Close)
	return s, ts
}

func fileURL(ts *httptest.Server, p string, extra url.Values) string {
	q := url.Values{}
	q.Set("path", p)
	for k, vs := range extra {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	return ts.URL + "/file?" + q.Encode()
}

func do(t *testing.T, req *http.Request) *http.Response {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	return resp
}

func decode[T any](t *testing.T, resp *http.Response) T {
	t.Helper()
	defer resp.Body.Close()
	var v T
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		t.Fatalf("解析 JSON 失败: %v", err)
	}
	return v
}

// assertNoCacheFiles 断言目录里没有本服务创建的缓存文件（.bin/.json/.tmp）。
func assertNoCacheFiles(t *testing.T, dir string) {
	t.Helper()
	des, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	for _, de := range des {
		if !de.IsDir() && isCacheFileName(de.Name()) {
			t.Fatalf("目录里不应有缓存文件: %s", de.Name())
		}
	}
}

func putFile(t *testing.T, ts *httptest.Server, p string, body []byte, mtime string) putResponse {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, fileURL(ts, p, url.Values{"mtime": {mtime}}), bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp := do(t, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT %s status=%d want 200", p, resp.StatusCode)
	}
	return decode[putResponse](t, resp)
}

// 1. PUT 后 GET 命中：字节一致、X-Cache: hit、Content-Type/Length/ETag/Last-Modified 齐全。
func TestHTTPPutGetHit(t *testing.T) {
	_, ts := newTestServer(t, 1<<20, 1<<20)
	body := []byte("hello 云匣\n第二行\n")
	mtime := "2026-12-02T07:13:43Z"

	put := putFile(t, ts, "/docs/a.txt", body, mtime)
	if !put.OK || put.Bytes != int64(len(body)) || put.Entries != 1 || put.Evicted != 0 {
		t.Fatalf("PUT 回包=%+v", put)
	}

	resp := do(t, mustRequest(t, http.MethodGet, fileURL(ts, "/docs/a.txt", nil), nil))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET status=%d want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("X-Cache"); got != "hit" {
		t.Fatalf("X-Cache=%q want hit", got)
	}
	if got := resp.Header.Get("Content-Type"); got != "text/plain; charset=utf-8" {
		t.Fatalf("Content-Type=%q", got)
	}
	if got := resp.Header.Get("Content-Length"); got != strconv.Itoa(len(body)) {
		t.Fatalf("Content-Length=%q want %d", got, len(body))
	}
	sum := sha256.Sum256(body)
	wantETag := `"` + hex.EncodeToString(sum[:]) + `"`
	if got := resp.Header.Get("ETag"); got != wantETag {
		t.Fatalf("ETag=%q want %q", got, wantETag)
	}
	wantLM := time.Date(2026, 12, 2, 7, 13, 43, 0, time.UTC).Format(http.TimeFormat)
	if got := resp.Header.Get("Last-Modified"); got != wantLM {
		t.Fatalf("Last-Modified=%q want %q", got, wantLM)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q", got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options=%q", got)
	}
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("字节不一致: %q", got)
	}
}

func mustRequest(t *testing.T, method, u string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

// 2. 未命中 404、path 非法 400（GET/PUT/DELETE 一致），非法路径不碰文件系统。
func TestHTTPMissAndInvalidPath(t *testing.T) {
	store, ts := newTestServer(t, 1<<20, 1<<20)

	cases := []struct {
		method string
		path   string
		status int
		code   string
	}{
		{http.MethodGet, "/docs/missing.txt", http.StatusNotFound, "ENOTFOUND"},
		{http.MethodGet, "../../etc/passwd", http.StatusBadRequest, "EINVAL"},
		{http.MethodGet, "foo.txt", http.StatusBadRequest, "EINVAL"},
		{http.MethodGet, "/bad\x00name", http.StatusBadRequest, "EINVAL"},
		{http.MethodPut, "../../etc/passwd", http.StatusBadRequest, "EINVAL"},
		{http.MethodDelete, "foo.txt", http.StatusBadRequest, "EINVAL"},
	}
	for _, c := range cases {
		var body io.Reader
		if c.method == http.MethodPut {
			body = strings.NewReader("x")
		}
		req := mustRequest(t, c.method, fileURL(ts, c.path, nil), body)
		resp := do(t, req)
		if resp.StatusCode != c.status {
			resp.Body.Close()
			t.Fatalf("%s %q status=%d want=%d", c.method, c.path, resp.StatusCode, c.status)
		}
		var env errorEnvelope
		if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
			resp.Body.Close()
			t.Fatalf("%s %q 错误体解析失败: %v", c.method, c.path, err)
		}
		resp.Body.Close()
		if env.Error.Code != c.code {
			t.Fatalf("%s %q code=%q want=%q", c.method, c.path, env.Error.Code, c.code)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store" {
			t.Fatalf("错误响应也必须是 no-store，得到 %q", got)
		}
	}
	if st := store.Stats(); st.Entries != 0 {
		t.Fatalf("非法路径不应产生条目: %+v", st)
	}
	assertNoCacheFiles(t, store.Dir())
}

// 2b. 超大 body：已知 Content-Length 与 chunked 两种都要 413 ELIMIT 且不落盘。
func TestHTTPTooLarge(t *testing.T) {
	store, ts := newTestServer(t, 1<<20, 1024)
	big := bytes.Repeat([]byte("x"), 1025)

	// (a) 带 Content-Length
	req := mustRequest(t, http.MethodPut, fileURL(ts, "/big.bin", nil), bytes.NewReader(big))
	resp := do(t, req)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status=%d want 413", resp.StatusCode)
	}
	if env := decode[errorEnvelope](t, resp); env.Error.Code != "ELIMIT" {
		t.Fatalf("code=%q want ELIMIT", env.Error.Code)
	}
	assertNoCacheFiles(t, store.Dir())

	// (b) chunked（ContentLength=-1，服务端事先不知道长度）
	req2 := mustRequest(t, http.MethodPut, fileURL(ts, "/big2.bin", nil), io.NopCloser(bytes.NewReader(big)))
	req2.ContentLength = -1
	resp2 := do(t, req2)
	if resp2.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("chunked status=%d want 413", resp2.StatusCode)
	}
	if env := decode[errorEnvelope](t, resp2); env.Error.Code != "ELIMIT" {
		t.Fatalf("chunked code=%q want ELIMIT", env.Error.Code)
	}
	assertNoCacheFiles(t, store.Dir())
	if st := store.Stats(); st.Entries != 0 || st.Bytes != 0 {
		t.Fatalf("超限不应产生条目: %+v", st)
	}

	// (c) 恰好等于上限可以写
	exact := bytes.Repeat([]byte("y"), 1024)
	if got := putFile(t, ts, "/exact.bin", exact, "2026-12-02T07:13:43Z"); got.Bytes != 1024 {
		t.Fatalf("恰好等于上限应成功: %+v", got)
	}
}

// 4. 并发 20 个 PUT（不同 path）：entries 正确、无半截文件、无 .tmp 残留。
func TestHTTPConcurrentPuts(t *testing.T) {
	const n = 20
	const size = 4096
	store, ts := newTestServer(t, int64(n*size*2), int64(size*2))

	bodies := make([][]byte, n)
	for i := 0; i < n; i++ {
		bodies[i] = bytes.Repeat([]byte{byte('a' + i%26)}, size)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			p := fmt.Sprintf("/docs/file-%02d.txt", i)
			req, err := http.NewRequest(http.MethodPut, fileURL(ts, p, url.Values{"mtime": {"2026-12-02T07:13:43Z"}}), bytes.NewReader(bodies[i]))
			if err != nil {
				errCh <- err
				return
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errCh <- err
				return
			}
			defer resp.Body.Close()
			var pr putResponse
			if err := json.NewDecoder(resp.Body).Decode(&pr); err != nil {
				errCh <- err
				return
			}
			if resp.StatusCode != http.StatusOK || !pr.OK || pr.Bytes != size {
				errCh <- fmt.Errorf("%s status=%d resp=%+v", p, resp.StatusCode, pr)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("并发 PUT 失败: %v", err)
	}

	if st := store.Stats(); st.Entries != n {
		t.Fatalf("entries=%d want %d", st.Entries, n)
	}
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("/docs/file-%02d.txt", i)
		key := Key(p)
		raw, err := os.ReadFile(filepath.Join(store.Dir(), key+".json"))
		if err != nil {
			t.Fatalf("%s 缺 meta: %v", p, err)
		}
		var m meta
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("%s meta 损坏: %v", p, err)
		}
		if m.Path != p || m.Size != size {
			t.Fatalf("%s meta 不对: %+v", p, m)
		}
		bin, err := os.ReadFile(filepath.Join(store.Dir(), key+".bin"))
		if err != nil {
			t.Fatalf("%s 缺 bin: %v", p, err)
		}
		if len(bin) != size {
			t.Fatalf("%s 半截文件: %d 字节", p, len(bin))
		}
		sum := sha256.Sum256(bin)
		if hex.EncodeToString(sum[:]) != m.ETag {
			t.Fatalf("%s 内容与 etag 不一致", p)
		}
	}
	des, err := os.ReadDir(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range des {
		if strings.HasSuffix(de.Name(), ".tmp") {
			t.Fatalf("留下了临时文件: %s", de.Name())
		}
	}
}

// 6. /purge 只删缓存文件：陌生文件与陌生目录必须还在。
func TestHTTPPurgeOnlyCacheFiles(t *testing.T) {
	store, ts := newTestServer(t, 1<<20, 1<<20)
	putFile(t, ts, "/docs/a.txt", []byte("aaa"), "2026-12-02T07:13:43Z")
	putFile(t, ts, "/docs/b.md", []byte("bbb"), "2026-12-02T07:13:43Z")

	foreign := filepath.Join(store.Dir(), "keep-me.txt")
	if err := os.WriteFile(foreign, []byte("do not delete"), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(store.Dir(), "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}

	resp := do(t, mustRequest(t, http.MethodPost, ts.URL+"/purge", nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("purge status=%d", resp.StatusCode)
	}
	if got := decode[okResponse](t, resp); !got.OK {
		t.Fatalf("purge 回包=%+v", got)
	}

	raw, err := os.ReadFile(foreign)
	if err != nil || string(raw) != "do not delete" {
		t.Fatalf("陌生文件被误删: err=%v content=%q", err, raw)
	}
	if _, err := os.Stat(sub); err != nil {
		t.Fatalf("陌生目录被误删: %v", err)
	}
	assertNoCacheFiles(t, store.Dir())
	if st := store.Stats(); st.Entries != 0 || st.Bytes != 0 {
		t.Fatalf("purge 后 stats=%+v", st)
	}
}

// 7. DELETE 幂等、/health 字段完整、/status 字段完整。
func TestHTTPDeleteIdempotent(t *testing.T) {
	_, ts := newTestServer(t, 1<<20, 1<<20)
	for i := 0; i < 2; i++ {
		resp := do(t, mustRequest(t, http.MethodDelete, fileURL(ts, "/docs/none.txt", nil), nil))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("第 %d 次 DELETE 不存在的 path status=%d", i+1, resp.StatusCode)
		}
		if got := decode[okResponse](t, resp); !got.OK {
			t.Fatalf("DELETE 回包=%+v", got)
		}
	}
	putFile(t, ts, "/docs/a.txt", []byte("abc"), "2026-12-02T07:13:43Z")
	resp := do(t, mustRequest(t, http.MethodDelete, fileURL(ts, "/docs/a.txt", nil), nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE 已存在 status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = do(t, mustRequest(t, http.MethodDelete, fileURL(ts, "/docs/a.txt", nil), nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE 第二次 status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	miss := do(t, mustRequest(t, http.MethodGet, fileURL(ts, "/docs/a.txt", nil), nil))
	if miss.StatusCode != http.StatusNotFound {
		t.Fatalf("删除后 GET status=%d", miss.StatusCode)
	}
	miss.Body.Close()
}

func TestHTTPHealthAndStatus(t *testing.T) {
	store, ts := newTestServer(t, 1<<20, 1<<20)
	putFile(t, ts, "/docs/a.txt", []byte("abc"), "2026-12-02T07:13:43Z")

	resp := do(t, mustRequest(t, http.MethodGet, ts.URL+"/health", nil))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health status=%d", resp.StatusCode)
	}
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatalf("health JSON: %v", err)
	}
	resp.Body.Close()
	for _, k := range []string{"ok", "version", "entries", "bytes", "maxBytes", "maxFileBytes"} {
		if _, ok := raw[k]; !ok {
			t.Fatalf("/health 缺字段 %q: %v", k, raw)
		}
	}
	if raw["ok"] != true || raw["version"] != testVersion {
		t.Fatalf("/health 值不对: %v", raw)
	}
	if raw["entries"] != float64(1) || raw["bytes"] != float64(3) {
		t.Fatalf("/health entries/bytes 不对: %v", raw)
	}
	if raw["maxBytes"] != float64(1<<20) || raw["maxFileBytes"] != float64(1<<20) {
		t.Fatalf("/health 上限不对: %v", raw)
	}

	sresp := do(t, mustRequest(t, http.MethodGet, ts.URL+"/status", nil))
	if sresp.StatusCode != http.StatusOK {
		t.Fatalf("status status=%d", sresp.StatusCode)
	}
	st := decode[statusResponse](t, sresp)
	if st.Entries != 1 || st.Bytes != 3 || st.MaxBytes != 1<<20 {
		t.Fatalf("/status=%+v", st)
	}
	if !filepath.IsAbs(st.Dir) || st.Dir != store.Dir() {
		t.Fatalf("/status dir=%q want %q（绝对路径）", st.Dir, store.Dir())
	}

	// 未知端点也走契约错误体。
	uresp := do(t, mustRequest(t, http.MethodGet, ts.URL+"/nope", nil))
	if uresp.StatusCode != http.StatusNotFound {
		t.Fatalf("未知端点 status=%d", uresp.StatusCode)
	}
	if env := decode[errorEnvelope](t, uresp); env.Error.Code != "ENOTFOUND" {
		t.Fatalf("未知端点 code=%q", env.Error.Code)
	}
}

// 覆盖不同扩展名的 Content-Type（页面靠它决定怎么预览）。
func TestHTTPContentTypes(t *testing.T) {
	_, ts := newTestServer(t, 1<<20, 1<<20)
	cases := []struct{ path, want string }{
		{"/a.txt", "text/plain; charset=utf-8"},
		{"/a.md", "text/markdown; charset=utf-8"},
		{"/a.json", "application/json; charset=utf-8"},
		{"/a.pdf", "application/pdf"},
		{"/a.png", "image/png"},
		{"/a.unknownext", "application/octet-stream"},
	}
	for _, c := range cases {
		putFile(t, ts, c.path, []byte("x"), "2026-12-02T07:13:43Z")
		resp := do(t, mustRequest(t, http.MethodGet, fileURL(ts, c.path, nil), nil))
		got := resp.Header.Get("Content-Type")
		resp.Body.Close()
		if got != c.want {
			t.Fatalf("%s Content-Type=%q want=%q", c.path, got, c.want)
		}
	}
}

// PUT 不带 mtime 时用当前时间，Last-Modified 仍然合法。
func TestHTTPPutWithoutMtime(t *testing.T) {
	_, ts := newTestServer(t, 1<<20, 1<<20)
	req := mustRequest(t, http.MethodPut, fileURL(ts, "/docs/a.txt", nil), strings.NewReader("abc"))
	resp := do(t, req)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	resp.Body.Close()
	gresp := do(t, mustRequest(t, http.MethodGet, fileURL(ts, "/docs/a.txt", nil), nil))
	defer gresp.Body.Close()
	if gresp.StatusCode != http.StatusOK {
		t.Fatalf("GET status=%d", gresp.StatusCode)
	}
	if _, err := http.ParseTime(gresp.Header.Get("Last-Modified")); err != nil {
		t.Fatalf("Last-Modified 非法: %q", gresp.Header.Get("Last-Modified"))
	}
}

// 非法 mtime → 400 EINVAL。
func TestHTTPPutBadMtime(t *testing.T) {
	_, ts := newTestServer(t, 1<<20, 1<<20)
	req := mustRequest(t, http.MethodPut, fileURL(ts, "/docs/a.txt", url.Values{"mtime": {"not-a-time"}}), strings.NewReader("abc"))
	resp := do(t, req)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d want 400", resp.StatusCode)
	}
	if env := decode[errorEnvelope](t, resp); env.Error.Code != "EINVAL" {
		t.Fatalf("code=%q", env.Error.Code)
	}
}

// 空目录 Open 不应报错；Start 时 maxBytes 下调触发一次 LRU（Store 层已覆盖，这里只验不炸）。
func TestStoreDirCreated(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "cache")
	s, err := Open(dir, 1<<20, 1<<20, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if st, err := os.Stat(s.Dir()); err != nil || !st.IsDir() {
		t.Fatalf("缓存目录未创建: %v", err)
	}
	if _, err := s.Put("/a.txt", time.Time{}, strings.NewReader("x")); err != nil {
		t.Fatalf("Put: %v", err)
	}
}
