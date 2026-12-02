package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestAuthRequiredAndCSRF 覆盖「全鉴权」与「写请求必须带 X-XD-Request」。
func TestAuthRequiredAndCSRF(t *testing.T) {
	a := newTestAPI(t)
	anon := &http.Client{}

	// healthz 无需会话，且带 buildId
	req, _ := http.NewRequest(http.MethodGet, a.srv.URL+"/api/healthz", nil)
	resp, err := anon.Do(req)
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	var health struct {
		OK      bool   `json:"ok"`
		Driver  string `json:"driver"`
		Version string `json:"version"`
		BuildID string `json:"buildId"`
		UptimeS int64  `json:"uptimeS"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil {
		t.Fatalf("healthz 不是 JSON: %v", err)
	}
	resp.Body.Close()
	if !health.OK || health.Driver != "local" || health.BuildID != "test-build" || health.Version != "test" {
		t.Fatalf("healthz 内容不符: %+v", health)
	}

	// 匿名访问受保护接口 → 401 EAUTH
	req, _ = http.NewRequest(http.MethodGet, a.srv.URL+"/api/list", nil)
	resp, err = anon.Do(req)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusUnauthorized || !bytes.Contains(body, []byte("EAUTH")) {
		t.Fatalf("匿名 list status=%d body=%s", resp.StatusCode, body)
	}

	// 缺 X-XD-Request → 403 EFORBIDDEN（即使已登录）
	respBody := mustJSON(map[string]any{"path": "/should-not-exist"})
	resp, raw := a.rawHdr(http.MethodPost, "/api/mkdir", respBody, map[string]string{"X-XD-Request": ""})
	if resp.StatusCode != http.StatusForbidden || !bytes.Contains(raw, []byte("EFORBIDDEN")) {
		t.Fatalf("缺 CSRF 头 status=%d body=%s", resp.StatusCode, raw)
	}

	// 安全头
	resp, _ = a.raw(http.MethodGet, "/api/list", nil)
	for name, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
		"X-Frame-Options":        "SAMEORIGIN",
		"Cache-Control":          "no-store",
	} {
		if got := resp.Header.Get(name); got != want {
			t.Fatalf("%s=%q want=%q", name, got, want)
		}
	}

	// me
	var me struct {
		User   string `json:"user"`
		Driver string `json:"driver"`
		Root   string `json:"root"`
	}
	resp, raw = a.raw(http.MethodGet, "/api/me", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("me status=%d", resp.StatusCode)
	}
	if err := json.Unmarshal(raw, &me); err != nil || me.Driver != "local" || me.User != "owner" {
		t.Fatalf("me 内容不符: %s", raw)
	}
}

// TestLoginCookieFlagsAndLogout 覆盖 Cookie 属性、会话可用性与注销后的重放拒绝。
func TestLoginCookieFlagsAndLogout(t *testing.T) {
	a := newTestAPI(t)
	plain := &http.Client{}

	loginBody := []byte(`{"password":"` + testPassword + `"}`)
	req, _ := http.NewRequest(http.MethodPost, a.srv.URL+"/api/login", bytes.NewReader(loginBody))
	req.Header.Set("X-XD-Request", "1")
	req.Header.Set("Content-Type", "application/json")
	resp, err := plain.Do(req)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	readAll(t, resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status=%d", resp.StatusCode)
	}
	var sid *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "xd_sid" {
			sid = c
		}
	}
	if sid == nil {
		t.Fatalf("login 未设置 xd_sid")
	}
	parts := strings.Split(sid.Value, ".")
	if len(parts) != 4 || parts[0] != "v1" {
		t.Fatalf("会话格式不符: %q", sid.Value)
	}
	if !sid.HttpOnly {
		t.Fatalf("Cookie 必须 HttpOnly")
	}
	if sid.SameSite != http.SameSiteStrictMode {
		t.Fatalf("Cookie SameSite=%v want=Strict", sid.SameSite)
	}
	if sid.Path != "/" {
		t.Fatalf("Cookie Path=%q", sid.Path)
	}
	if sid.MaxAge != 2592000 {
		t.Fatalf("Cookie Max-Age=%d want=2592000", sid.MaxAge)
	}
	// 来自 127.0.0.1 明文 http 时不能加 Secure（否则本地调试失效）。
	if sid.Secure {
		t.Fatalf("本地 http 不应加 Secure")
	}

	// 用该 Cookie 访问 /api/me
	meReq, _ := http.NewRequest(http.MethodGet, a.srv.URL+"/api/me", nil)
	meReq.AddCookie(sid)
	meResp, err := plain.Do(meReq)
	if err != nil || meResp.StatusCode != http.StatusOK {
		t.Fatalf("带会话 me status=%v err=%v", meResp.StatusCode, err)
	}
	readAll(t, meResp)

	// 注销
	outReq, _ := http.NewRequest(http.MethodPost, a.srv.URL+"/api/logout", nil)
	outReq.Header.Set("X-XD-Request", "1")
	outReq.AddCookie(sid)
	outResp, err := plain.Do(outReq)
	if err != nil || outResp.StatusCode != http.StatusOK {
		t.Fatalf("logout status=%v err=%v", outResp.StatusCode, err)
	}
	readAll(t, outResp)

	// 注销后重放旧 Cookie → 401（nonce 已从登记表删除）
	meReq2, _ := http.NewRequest(http.MethodGet, a.srv.URL+"/api/me", nil)
	meReq2.AddCookie(sid)
	meResp2, err := plain.Do(meReq2)
	if err != nil {
		t.Fatalf("replay me: %v", err)
	}
	body := readAll(t, meResp2)
	if meResp2.StatusCode != http.StatusUnauthorized || !bytes.Contains(body, []byte("EAUTH")) {
		t.Fatalf("注销后重放 status=%d body=%s", meResp2.StatusCode, body)
	}
}

// TestLoginRateLimit 覆盖「同 IP 5 次/5 分钟」：第 6 次 429 ERATE。
func TestLoginRateLimit(t *testing.T) {
	a := newTestAPI(t)
	plain := &http.Client{}
	for i := 0; i < 5; i++ {
		req, _ := http.NewRequest(http.MethodPost, a.srv.URL+"/api/login", bytes.NewReader([]byte(`{"password":"wrong"}`)))
		req.Header.Set("X-XD-Request", "1")
		resp, err := plain.Do(req)
		if err != nil {
			t.Fatalf("bad login %d: %v", i, err)
		}
		readAll(t, resp)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("第 %d 次错误密码 status=%d want=401", i+1, resp.StatusCode)
		}
	}
	// 第 6 次即使密码正确也 429
	req, _ := http.NewRequest(http.MethodPost, a.srv.URL+"/api/login", bytes.NewReader([]byte(`{"password":"`+testPassword+`"}`)))
	req.Header.Set("X-XD-Request", "1")
	resp, err := plain.Do(req)
	if err != nil {
		t.Fatalf("6th login: %v", err)
	}
	body := readAll(t, resp)
	if resp.StatusCode != http.StatusTooManyRequests || !bytes.Contains(body, []byte("ERATE")) {
		t.Fatalf("第 6 次 status=%d body=%s want=429 ERATE", resp.StatusCode, body)
	}
}

func readAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("读响应失败: %v", err)
	}
	return buf.Bytes()
}
