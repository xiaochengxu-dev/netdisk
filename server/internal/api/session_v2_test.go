package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"xdrive/internal/auth"
	"xdrive/internal/config"
)

func jsonField(t *testing.T, body []byte, key string) any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("响应不是 JSON: %s", body)
	}
	return m[key]
}

// 首启：没有密码时只能 setup 一次，setup 后拿到 token，Bearer 可直接用。
func TestSetupFlowEnablesBearer(t *testing.T) {
	a := newTestAPI(t, func(c *config.Config) { c.Auth.PasswordSHA256 = "" })

	// healthz 明说未初始化
	var hz map[string]any
	_, body := a.raw(http.MethodGet, "/api/healthz", nil)
	if err := json.Unmarshal(body, &hz); err != nil {
		t.Fatalf("healthz 不是 JSON: %s", body)
	}
	if hz["setupRequired"] != true {
		t.Fatalf("setupRequired 应为 true：%s", body)
	}

	// 未初始化时不能登录
	resp, body := a.raw(http.MethodPost, "/api/login", []byte(`{"password":"whatever-1"}`))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("未初始化登录应 403，得到 %d：%s", resp.StatusCode, body)
	}

	// 短密码被拒
	resp, _ = a.raw(http.MethodPost, "/api/setup", []byte(`{"password":"short"}`))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("短密码应 400，得到 %d", resp.StatusCode)
	}

	// setup 成功 → 返回 token
	_, body = a.raw(http.MethodPost, "/api/setup", []byte(`{"password":"new-pass-123"}`))
	token, _ := jsonField(t, body, "token").(string)
	if token == "" {
		t.Fatalf("setup 应返回 token：%s", body)
	}

	// 第二次 setup 必须 403
	resp, _ = a.raw(http.MethodPost, "/api/setup", []byte(`{"password":"another-pass"}`))
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("重复 setup 应 403，得到 %d", resp.StatusCode)
	}

	// healthz 状态切换
	_, body = a.raw(http.MethodGet, "/api/healthz", nil)
	if got := jsonField(t, body, "setupRequired"); got != false {
		t.Fatalf("setup 后 setupRequired 应为 false：%v", got)
	}

	// Bearer 访问（另一个不带 cookie 的客户端）
	req, _ := http.NewRequest(http.MethodGet, a.srv.URL+"/api/list?path=/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-XD-Request", "1")
	br, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("bearer 请求失败: %v", err)
	}
	br.Body.Close()
	if br.StatusCode != http.StatusOK {
		t.Fatalf("Bearer 访问应 200，得到 %d", br.StatusCode)
	}

	// logout 吊销 token 后不可再用
	req, _ = http.NewRequest(http.MethodPost, a.srv.URL+"/api/logout", strings.NewReader("{}"))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-XD-Request", "1")
	req.Header.Set("Content-Type", "application/json")
	lr, err := http.DefaultClient.Do(req)
	if err != nil || lr.StatusCode != http.StatusOK {
		t.Fatalf("logout 失败: %v %v", err, lr)
	}
	lr.Body.Close()
	req, _ = http.NewRequest(http.MethodGet, a.srv.URL+"/api/list?path=/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-XD-Request", "1")
	br, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("第二次 bearer 请求失败: %v", err)
	}
	br.Body.Close()
	if br.StatusCode != http.StatusUnauthorized {
		t.Fatalf("吊销后应 401，得到 %d", br.StatusCode)
	}
}

// 短签名下载：无会话也能读单个文件；改路径或过期都拒绝。
func TestSignedLinkDownload(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/signed/a.txt", []byte("hello-signature"))

	out := a.doJSON(http.MethodGet, "/api/link?path=/signed/a.txt&ttl=60", nil, http.StatusOK)
	link, _ := out["url"].(string)
	if !strings.Contains(link, "st=") || !strings.Contains(link, "exp=") {
		t.Fatalf("link 应带 st/exp：%v", out)
	}

	// 不带 cookie、不带 Authorization
	get := func(u string) (int, []byte) {
		t.Helper()
		resp, err := http.Get(a.srv.URL + u)
		if err != nil {
			t.Fatalf("GET %s: %v", u, err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, data
	}
	if code, data := get(link); code != http.StatusOK || string(data) != "hello-signature" {
		t.Fatalf("签名下载失败 status=%d body=%q", code, data)
	}

	// 改路径但沿用签名 → 401
	tampered := strings.Replace(link, url.QueryEscape("/signed/a.txt"), url.QueryEscape("/signed/b.txt"), 1)
	if code, _ := get(tampered); code != http.StatusUnauthorized {
		t.Fatalf("篡改路径应 401，得到 %d", code)
	}

	// 过期签名 → 401
	other, err := auth.New("", testSecret, time.Hour)
	if err != nil {
		t.Fatalf("new auth: %v", err)
	}
	past := time.Now().Add(-time.Minute).Unix()
	sig := other.SignResource("/signed/a.txt", past)
	expired := "/api/download?path=%2Fsigned%2Fa.txt&exp=" + strconv.FormatInt(past, 10) + "&st=" + url.QueryEscape(sig)
	if code, _ := get(expired); code != http.StatusUnauthorized {
		t.Fatalf("过期签名应 401，得到 %d", code)
	}

	// 有会话时不需要 st
	resp, body := a.raw(http.MethodGet, "/api/download?path=/signed/a.txt", nil)
	if resp.StatusCode != http.StatusOK || string(body) != "hello-signature" {
		t.Fatalf("带会话下载失败 status=%d body=%q", resp.StatusCode, body)
	}

	// 签名 URL 也要支持 Range（<video> 拖进度；跨站同样走这条）
	req, _ := http.NewRequest(http.MethodGet, a.srv.URL+link, nil)
	req.Header.Set("Range", "bytes=0-4")
	rr, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("range 请求失败: %v", err)
	}
	part, _ := io.ReadAll(rr.Body)
	rr.Body.Close()
	if rr.StatusCode != http.StatusPartialContent {
		t.Fatalf("签名 Range 应 206，得到 %d", rr.StatusCode)
	}
	if string(part) != "hello" {
		t.Fatalf("Range 内容不对：%q", part)
	}
	if cr := rr.Header.Get("Content-Range"); !strings.HasPrefix(cr, "bytes 0-4/") {
		t.Fatalf("Content-Range 不对：%q", cr)
	}
}

// CORS：只放行配置里的应用源；预检要允许 Authorization / PUT。
func TestCORSAllowsConfiguredAppOrigin(t *testing.T) {
	const origin = "https://netdisk.xiaochengxu.dev"
	a := newTestAPI(t, func(c *config.Config) {
		c.HTTP.CORSOrigins = []string{origin}
	})

	resp, _ := a.rawHdr(http.MethodOptions, "/api/list", nil, map[string]string{
		"Origin":                        origin,
		"Access-Control-Request-Method": "GET",
	})
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("预检应 204，得到 %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != origin {
		t.Fatalf("Allow-Origin=%q want=%q", got, origin)
	}
	allow := resp.Header.Get("Access-Control-Allow-Headers")
	for _, h := range []string{"Authorization", "X-XD-Request", "Range"} {
		if !strings.Contains(allow, h) {
			t.Fatalf("Allow-Headers 缺 %s：%q", h, allow)
		}
	}
	if methods := resp.Header.Get("Access-Control-Allow-Methods"); !strings.Contains(methods, "PUT") {
		t.Fatalf("Allow-Methods 缺 PUT：%q", methods)
	}

	// 未配置的源不放行
	resp, _ = a.rawHdr(http.MethodOptions, "/api/list", nil, map[string]string{
		"Origin":                        "https://evil.example",
		"Access-Control-Request-Method": "GET",
	})
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("未配置的源不应放行，得到 %q", got)
	}
}
