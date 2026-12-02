package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 插件形态：`-web` 指向前端目录时，同一个 handler 既服务静态站又服务 /api。
// 这里只测静态与回退规则（/api 的行为由其它用例覆盖）。
func newWebDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, body string) {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("index.html", "<!doctype html><title>home</title>")
	write("manifest.webmanifest", `{"name":"x"}`)
	write("js/app.js", "console.log(1);")
	write("icons/icon-512.png", "PNG")
	return dir
}

func TestStaticServesFilesAndFallsBackToIndex(t *testing.T) {
	t.Parallel()
	dir := newWebDir(t)
	h := staticHandler(dir)

	cases := []struct {
		path     string
		want     int
		contains string
		cache    string
	}{
		{"/", 200, "<title>home</title>", "no-cache"},
		{"/index.html", 200, "<title>home</title>", "no-cache"},
		{"/js/app.js", 200, "console.log", "no-cache"},
		{"/icons/icon-512.png", 200, "PNG", "max-age=3600"},
		{"/manifest.webmanifest", 200, `"name"`, "no-cache"},
		// 无扩展名且不存在 → 回退首屏（将来加前端路由也不 404）
		{"/some/route", 200, "<title>home</title>", "no-cache"},
		// 有扩展名且不存在 → 404（不要把 HTML 当脚本返回）
		{"/js/missing.js", 404, "", ""},
		// 目录穿越不能读到根外
		{"/../secret.txt", 404, "", ""},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Fatalf("%s: status=%d want %d body=%q", c.path, rec.Code, c.want, rec.Body.String())
		}
		if c.contains != "" && !strings.Contains(rec.Body.String(), c.contains) {
			t.Fatalf("%s: body=%q want contains %q", c.path, rec.Body.String(), c.contains)
		}
		if c.cache != "" {
			if got := rec.Header().Get("Cache-Control"); !strings.Contains(got, c.cache) {
				t.Fatalf("%s: cache=%q want contains %q", c.path, got, c.cache)
			}
		}
	}
}

func TestStaticRejectsWrites(t *testing.T) {
	t.Parallel()
	dir := newWebDir(t)
	h := staticHandler(dir)
	req := httptest.NewRequest(http.MethodPost, "/index.html", strings.NewReader("x"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d want 405", rec.Code)
	}
}

func TestStaticMissingIndexIs503(t *testing.T) {
	t.Parallel()
	empty := t.TempDir()
	h := staticHandler(empty)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d want 503（提示 -web 指错目录）", rec.Code)
	}
}
