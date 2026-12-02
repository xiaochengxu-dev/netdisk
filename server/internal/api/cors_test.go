package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// 插件形态下前端可能在另一个本机端口（127.0.0.1:8787 → 127.0.0.1:13002），
// 需要 CORS；这里只测中间件本身（不放宽鉴权）。
func TestCORSAllowsLoopbackPreflight(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t)
	h := api.api.withCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("预检不应进业务 handler")
	}))

	for _, origin := range []string{
		"http://127.0.0.1:8787",
		"http://localhost:5173",
		"https://ui.xiaochengxu.dev", // 默认不放行（没有配置白名单）
	} {
		req := httptest.NewRequest(http.MethodOptions, "/api/login", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "POST")
		req.Header.Set("Access-Control-Request-Headers", "content-type,x-xd-request")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s: status=%d want 204", origin, rec.Code)
		}
		allow := rec.Header().Get("Access-Control-Allow-Origin")
		loopback := origin != "https://ui.xiaochengxu.dev"
		if loopback {
			if allow != origin {
				t.Fatalf("%s: ACAO=%q want echo", origin, allow)
			}
			if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
				t.Fatalf("%s: ACAC=%q want true", origin, got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Headers"); got == "" {
				t.Fatalf("%s: 预检没回 Allow-Headers（X-XD-Request 会被拦）", origin)
			}
		} else if allow != "" {
			t.Fatalf("%s: 非白名单来源不该拿到 ACAO（got %q）", origin, allow)
		}
	}
}

func TestCORSDoesNotLeakOnPlainRequests(t *testing.T) {
	t.Parallel()
	api := newTestAPI(t)
	called := false
	h := api.api.withCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/api/healthz", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !called {
		t.Fatalf("普通请求应交给下游")
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("不该给非白名单来源回 ACAO（got %q）", got)
	}
}

func TestLoopbackOriginDetection(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"http://127.0.0.1:13002": true,
		"http://localhost":        true,
		"http://[::1]:8080":       true,
		"https://127.0.0.1:443":   true,
		"http://192.168.3.5:8080": false,
		"https://evil.example":    false,
		"":                        false,
		"127.0.0.1:13002":         false,
	}
	for origin, want := range cases {
		if got := isLoopbackOrigin(origin); got != want {
			t.Fatalf("%q: got %v want %v", origin, got, want)
		}
	}
}
