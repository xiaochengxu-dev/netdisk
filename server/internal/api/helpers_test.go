package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"xdrive/internal/auth"
	"xdrive/internal/config"
	"xdrive/internal/driver"
)

const (
	testPassword = "test-pass"
	testSecret   = "0123456789abcdef0123456789abcdef"
)

func hashHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// testAPI 是一套跑在 httptest 上的完整服务（真实 handler + 真实 local 驱动）。
type testAPI struct {
	t      *testing.T
	srv    *httptest.Server
	client *http.Client
	drv    *driver.Local
	api    *Server
	data   string
}

// newTestAPI 起服务；mutate 可以在起服务前改 config（测试限额用）。
func newTestAPI(t *testing.T, mutate ...func(*config.Config)) *testAPI {
	t.Helper()
	root := t.TempDir()
	cfg := config.Default()
	cfg.Local.Root = filepath.Join(root, "data")
	cfg.State.Dir = filepath.Join(root, "state")
	cfg.Auth.PasswordSHA256 = hashHex(testPassword)
	cfg.Auth.SessionSecret = testSecret
	cfg.Auth.SessionTTLHours = 1
	for _, m := range mutate {
		m(&cfg)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("config invalid: %v", err)
	}
	drv, err := driver.NewLocal(cfg.Local.Root)
	if err != nil {
		t.Fatalf("new local driver: %v", err)
	}
	mgr, err := auth.New(cfg.Auth.PasswordSHA256, cfg.Auth.SessionSecret, cfg.SessionTTL())
	if err != nil {
		t.Fatalf("new auth: %v", err)
	}
	srv, err := New(Options{
		Config:  &cfg,
		Driver:  drv,
		Auth:    mgr,
		Logger:  log.New(io.Discard, "", 0),
		Version: "test",
		BuildID: "test-build",
	})
	if err != nil {
		t.Fatalf("new api: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	jar, _ := cookiejar.New(nil)
	a := &testAPI{t: t, srv: ts, client: &http.Client{Jar: jar}, drv: drv, api: srv, data: cfg.Local.Root}
	t.Cleanup(ts.Close)
	// 空密码 = setup 模式，测试自己决定先 setup 还是先断言「未初始化」。
	if cfg.Auth.PasswordSHA256 != "" {
		a.loginOK()
	}
	return a
}

func (a *testAPI) loginOK() {
	a.t.Helper()
	resp, body := a.raw(http.MethodPost, "/api/login", []byte(`{"password":"`+testPassword+`"}`))
	if resp.StatusCode != http.StatusOK {
		a.t.Fatalf("login status=%d body=%s", resp.StatusCode, body)
	}
}

func (a *testAPI) raw(method, pathAndQuery string, body []byte) (*http.Response, []byte) {
	a.t.Helper()
	return a.rawHdr(method, pathAndQuery, body, nil)
}

// rawHdr 可以附加/覆盖请求头（Range、If-Range、空 X-XD-Request 等）。
func (a *testAPI) rawHdr(method, pathAndQuery string, body []byte, hdr map[string]string) (*http.Response, []byte) {
	a.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, a.srv.URL+pathAndQuery, rd)
	if err != nil {
		a.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("X-XD-Request", "1")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		if v == "" {
			req.Header[k] = []string{""}
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := a.client.Do(req)
	if err != nil {
		a.t.Fatalf("%s %s: %v", method, pathAndQuery, err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp, data
}

// doJSON 发 JSON 请求并断言状态码，返回解析后的对象。
func (a *testAPI) doJSON(method, pathAndQuery string, body any, wantStatus int) map[string]any {
	a.t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		if err != nil {
			a.t.Fatalf("marshal: %v", err)
		}
	}
	resp, data := a.raw(method, pathAndQuery, payload)
	if resp.StatusCode != wantStatus {
		a.t.Fatalf("%s %s status=%d want=%d body=%s", method, pathAndQuery, resp.StatusCode, wantStatus, data)
	}
	if len(data) == 0 {
		return nil
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		a.t.Fatalf("%s %s 响应不是 JSON: %s", method, pathAndQuery, data)
	}
	return out
}

// writeFile 直接通过驱动写文件（用于准备测试数据）。
func (a *testAPI) writeFile(p string, data []byte) {
	a.t.Helper()
	ctx := a.t.Context()
	if err := a.mkdirAll(filepath.Dir(p)); err != nil {
		a.t.Fatalf("mkdir: %v", err)
	}
	if err := a.drv.Create(ctx, p, bytes.NewReader(data), int64(len(data))); err != nil {
		a.t.Fatalf("write %s: %v", p, err)
	}
}

func (a *testAPI) mkdirAll(dir string) error {
	ctx := a.t.Context()
	clean := filepath.ToSlash(dir)
	if clean == "/" || clean == "." {
		return nil
	}
	cur := "/"
	for _, seg := range strings.Split(strings.Trim(clean, "/"), "/") {
		if seg == "" {
			continue
		}
		cur += seg + "/"
		if _, err := a.drv.Stat(ctx, cur); err == nil {
			continue
		}
		if err := a.drv.Mkdir(ctx, cur); err != nil {
			return err
		}
	}
	return nil
}

// uploadFile 走真实分片接口上传，返回 finish 的响应。
func (a *testAPI) uploadFile(destDir, name string, data []byte, overwrite bool) map[string]any {
	a.t.Helper()
	begin := a.doJSON(http.MethodPost, "/api/upload/begin", map[string]any{
		"path": destDir, "name": name, "size": len(data), "overwrite": overwrite,
	}, http.StatusOK)
	id, _ := begin["uploadId"].(string)
	chunkFloat, _ := begin["chunkSize"].(float64)
	chunk := int(chunkFloat)
	if chunk <= 0 {
		a.t.Fatalf("chunkSize 非法: %v", begin["chunkSize"])
	}
	for off := 0; off < len(data); off += chunk {
		end := off + chunk
		if end > len(data) {
			end = len(data)
		}
		resp, body := a.raw(http.MethodPut, fmt.Sprintf("/api/upload/part?uploadId=%s&offset=%d", id, off), data[off:end])
		if resp.StatusCode != http.StatusOK {
			a.t.Fatalf("part offset=%d status=%d body=%s", off, resp.StatusCode, body)
		}
	}
	return a.doJSON(http.MethodPost, "/api/upload/finish", map[string]any{"uploadId": id}, http.StatusOK)
}
