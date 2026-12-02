package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xdrive/internal/share"
)

// pubClient 模拟匿名浏览器/curl：独立 cookie jar，不携带会话，也不带 X-XD-Request。
type pubClient struct {
	t      *testing.T
	base   string
	client *http.Client
}

func newPubClient(a *testAPI, stopRedirect bool) *pubClient {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	if stopRedirect {
		c.CheckRedirect = func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	return &pubClient{t: a.t, base: a.srv.URL, client: c}
}

func (p *pubClient) do(method, pathAndQuery string, body []byte, hdr map[string]string) (int, http.Header, []byte) {
	p.t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, p.base+pathAndQuery, rd)
	if err != nil {
		p.t.Fatalf("new request: %v", err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		p.t.Fatalf("%s %s: %v", method, pathAndQuery, err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, resp.Header, data
}

func (p *pubClient) jsonBody(method, pathAndQuery string, body any) (int, map[string]any, []byte) {
	p.t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	code, _, data := p.do(method, pathAndQuery, raw, map[string]string{"Content-Type": "application/json"})
	var out map[string]any
	if len(data) > 0 {
		_ = json.Unmarshal(data, &out)
	}
	return code, out, data
}

// createShare 走 owner 接口创建分享并取回 token。
func (a *testAPI) createShare(t *testing.T, body map[string]any) (string, map[string]any) {
	t.Helper()
	created := a.doJSON(http.MethodPost, "/api/share", body, http.StatusCreated)
	sh, _ := created["share"].(map[string]any)
	token, _ := sh["token"].(string)
	if token == "" || len(token) != 32 {
		t.Fatalf("share 未返回合法 token: %v", created)
	}
	return token, sh
}

func TestShareOwnerCRUD(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/report.txt", []byte("hello share"))

	token, sh := a.createShare(t, map[string]any{"path": "/docs/report.txt"})
	if got, _ := sh["url"].(string); got != a.srv.URL+"/s/"+token {
		t.Fatalf("url=%q want=%q", got, a.srv.URL+"/s/"+token)
	}
	if sh["name"] != "report.txt" || sh["isDir"] != false {
		t.Fatalf("share 字段不符: %v", sh)
	}
	if exp, _ := sh["expiresAt"].(string); exp == "" {
		t.Fatalf("默认 expiresInHours=168 应返回 expiresAt: %v", sh)
	}
	if sh["hasPassword"] != false {
		t.Fatalf("hasPassword 应为 false")
	}
	if _, ok := sh["passHash"]; ok {
		t.Fatalf("响应里不应出现 passHash")
	}
	if _, ok := sh["createdAt"].(string); !ok {
		t.Fatalf("缺 createdAt: %v", sh)
	}

	// 列表
	list := a.doJSON(http.MethodGet, "/api/share", nil, http.StatusOK)
	shares, _ := list["shares"].([]any)
	if len(shares) != 1 {
		t.Fatalf("列表长度=%d", len(shares))
	}
	first, _ := shares[0].(map[string]any)
	if first["token"] != token {
		t.Fatalf("列表 token 不符")
	}
	raw, _ := json.Marshal(list)
	if bytes.Contains(raw, []byte("passHash")) || bytes.Contains(raw, []byte("passSalt")) {
		t.Fatalf("列表泄露密码字段: %s", raw)
	}

	// 永久 + 密码
	_, perm := a.createShare(t, map[string]any{"path": "/docs/report.txt", "expiresInHours": 0})
	if perm["expiresAt"] != nil {
		t.Fatalf("expiresInHours=0 应 expiresAt=null: %v", perm["expiresAt"])
	}
	_, withPw := a.createShare(t, map[string]any{"path": "/docs/report.txt", "password": "abcd"})
	if withPw["hasPassword"] != true {
		t.Fatalf("带密码分享 hasPassword 应为 true")
	}

	// 相对 URL 由反代头决定
	resp, body := a.rawHdr(http.MethodPost, "/api/share", mustJSON(map[string]any{"path": "/docs/report.txt"}),
		map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "netdisk.xiaozhai.dev"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("带 X-Forwarded 创建 status=%d body=%s", resp.StatusCode, body)
	}
	var created struct {
		Share map[string]any `json:"share"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("响应不是 JSON: %s", body)
	}
	if got, _ := created.Share["url"].(string); !strings.HasPrefix(got, "https://netdisk.xiaozhai.dev/s/") {
		t.Fatalf("url 未使用反代头: %q", got)
	}

	// 参数校验
	a.doJSON(http.MethodPost, "/api/share", map[string]any{"path": "/nope.txt"}, http.StatusNotFound)
	a.doJSON(http.MethodPost, "/api/share", map[string]any{"path": "/docs/report.txt", "expiresInHours": 99999}, http.StatusBadRequest)
	a.doJSON(http.MethodPost, "/api/share", map[string]any{"path": "/docs/report.txt", "expiresInHours": -1}, http.StatusBadRequest)
	a.doJSON(http.MethodPost, "/api/share", map[string]any{"path": "/docs/report.txt", "password": "abc"}, http.StatusBadRequest)
	a.doJSON(http.MethodPost, "/api/share", map[string]any{"path": "/docs/report.txt", "password": strings.Repeat("a", 65)}, http.StatusBadRequest)
	a.doJSON(http.MethodPost, "/api/share", map[string]any{}, http.StatusBadRequest)

	// 撤销
	a.doJSON(http.MethodDelete, "/api/share?token="+token, nil, http.StatusOK)
	a.doJSON(http.MethodDelete, "/api/share?token="+token, nil, http.StatusOK) // 幂等
	a.doJSON(http.MethodDelete, "/api/share?token="+strings.Repeat("z", 32), nil, http.StatusNotFound)
}

func TestShareOwnerNeedsAuth(t *testing.T) {
	a := newTestAPI(t)
	anon := &http.Client{}
	req, _ := http.NewRequest(http.MethodGet, a.srv.URL+"/api/share", nil)
	resp, err := anon.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, resp)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("无会话 GET /api/share status=%d want=401", resp.StatusCode)
	}
	// 已登录但缺 X-XD-Request → 403
	a.writeFile("/a.txt", []byte("a"))
	csrfResp, csrfBody := a.rawHdr(http.MethodPost, "/api/share", mustJSON(map[string]any{"path": "/a.txt"}),
		map[string]string{"X-XD-Request": ""})
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("缺 CSRF status=%d body=%s", csrfResp.StatusCode, csrfBody)
	}
}

func TestSharePublicFileFlow(t *testing.T) {
	a := newTestAPI(t)
	content := []byte("share me 中文内容")
	a.writeFile("/docs/报告.txt", content)
	token, _ := a.createShare(t, map[string]any{"path": "/docs/报告.txt"})
	pub := newPubClient(a, false)

	// meta（无会话）
	code, meta, raw := pub.jsonBody(http.MethodGet, "/s/"+token+"/meta", nil)
	if code != http.StatusOK {
		t.Fatalf("meta status=%d body=%s", code, raw)
	}
	if meta["name"] != "报告.txt" || meta["locked"] != false || meta["hasPassword"] != false {
		t.Fatalf("meta 字段不符: %v", meta)
	}
	if _, ok := meta["maxZipBytes"].(float64); !ok {
		t.Fatalf("meta 缺 maxZipBytes: %v", meta)
	}
	// meta 不泄露绝对路径 / 密码材料
	if bytes.Contains(raw, []byte("/docs/")) || bytes.Contains(raw, []byte("pass")) {
		t.Fatalf("meta 泄露内部信息: %s", raw)
	}

	// 下载（无 Cookie）
	code, hdr, body := pub.do(http.MethodGet, "/s/"+token+"/download", nil, nil)
	if code != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("公开下载 status=%d body=%q", code, body)
	}
	if cd := hdr.Get("Content-Disposition"); !strings.Contains(cd, "filename*=UTF-8''") {
		t.Fatalf("Content-Disposition=%q", cd)
	}
	if cc := hdr.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("公开端点 Cache-Control=%q", cc)
	}

	// Range → 206
	code, hdr, body = pub.do(http.MethodGet, "/s/"+token+"/download", nil, map[string]string{"Range": "bytes=0-4"})
	if code != http.StatusPartialContent || len(body) != 5 {
		t.Fatalf("Range status=%d len=%d", code, len(body))
	}
	if cr := hdr.Get("Content-Range"); !strings.HasPrefix(cr, "bytes 0-4/") {
		t.Fatalf("Content-Range=%q", cr)
	}

	// HTML 页
	code, hdr, page := pub.do(http.MethodGet, "/s/"+token+"/", nil, nil)
	if code != http.StatusOK || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") {
		t.Fatalf("page status=%d ct=%q", code, hdr.Get("Content-Type"))
	}
	html := string(page)
	if !strings.Contains(html, "报告.txt") || !strings.Contains(html, "/s/"+token+"/download") {
		t.Fatalf("页面缺文件名或下载链接")
	}
	if strings.Contains(html, "http://") || strings.Contains(html, "https://") || strings.Contains(html, "<script") {
		t.Fatalf("页面不应有外链/JS")
	}
	if hdr.Get("Content-Security-Policy") == "" {
		t.Fatalf("页面应有 CSP")
	}

	// 单文件也能 zip
	code, _, zipBody := pub.do(http.MethodGet, "/s/"+token+"/zip", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("zip status=%d", code)
	}
	entries := zipEntries(t, zipBody)
	if _, ok := entries["报告.txt"]; !ok {
		t.Fatalf("ZIP 条目不符: %v", keysOf(entries))
	}

	// 撤销后统一 404，且与「不存在」同文案
	a.doJSON(http.MethodDelete, "/api/share?token="+token, nil, http.StatusOK)
	code, _, revokedBody := pub.jsonBody(http.MethodGet, "/s/"+token+"/meta", nil)
	if code != http.StatusNotFound || !bytes.Contains(revokedBody, []byte("ENOTFOUND")) {
		t.Fatalf("撤销后 meta status=%d body=%s", code, revokedBody)
	}
	unknown := strings.Repeat("A", 32)
	code2, _, unknownBody := pub.jsonBody(http.MethodGet, "/s/"+unknown+"/meta", nil)
	if code2 != http.StatusNotFound {
		t.Fatalf("未知 token status=%d", code2)
	}
	if string(revokedBody) != string(unknownBody) {
		t.Fatalf("撤销与不存在应同文案: %q vs %q", revokedBody, unknownBody)
	}
	// 页面也 404
	code, _, _ = pub.do(http.MethodGet, "/s/"+token+"/", nil, nil)
	if code != http.StatusNotFound {
		t.Fatalf("撤销后 page status=%d", code)
	}
}

func TestSharePasswordFlow(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/a.txt", []byte("A"))
	a.writeFile("/docs/sub/b.txt", []byte("B"))
	token, _ := a.createShare(t, map[string]any{"path": "/docs/", "password": "abcd"})
	pub := newPubClient(a, false)

	_, meta, _ := pub.jsonBody(http.MethodGet, "/s/"+token+"/meta", nil)
	if meta["locked"] != true || meta["hasPassword"] != true {
		t.Fatalf("meta 应为 locked: %v", meta)
	}
	// 未解锁：download/zip → 401 EFORBIDDEN
	code, _, body := pub.do(http.MethodGet, "/s/"+token+"/download?path=a.txt", nil, nil)
	if code != http.StatusUnauthorized || !bytes.Contains(body, []byte("EFORBIDDEN")) {
		t.Fatalf("未解锁下载 status=%d body=%s", code, body)
	}
	code, _, _ = pub.do(http.MethodGet, "/s/"+token+"/zip", nil, nil)
	if code != http.StatusUnauthorized {
		t.Fatalf("未解锁 zip status=%d", code)
	}
	// 页面显示密码框
	_, _, page := pub.do(http.MethodGet, "/s/"+token+"/", nil, nil)
	if !strings.Contains(string(page), "请输入密码") || strings.Contains(string(page), "/download") {
		t.Fatalf("锁定页应只显示密码框")
	}

	// 密码错 → 401 EAUTH
	code, _, body = pub.do(http.MethodPost, "/s/"+token+"/unlock",
		[]byte(`{"password":"wrong"}`), map[string]string{"Content-Type": "application/json"})
	if code != http.StatusUnauthorized || !bytes.Contains(body, []byte("EAUTH")) {
		t.Fatalf("错误密码 status=%d body=%s", code, body)
	}
	// 正确密码 → 200 + Cookie
	code, hdr, body := pub.do(http.MethodPost, "/s/"+token+"/unlock",
		[]byte(`{"password":"abcd"}`), map[string]string{"Content-Type": "application/json"})
	if code != http.StatusOK || !bytes.Contains(body, []byte(`"ok":true`)) {
		t.Fatalf("解锁 status=%d body=%s", code, body)
	}
	setCookie := hdr.Get("Set-Cookie")
	for _, want := range []string{"xs_u_" + token[:8], "Path=/s/" + token + "/", "HttpOnly", "SameSite=Lax", "Max-Age=3600"} {
		if !strings.Contains(setCookie, want) {
			t.Fatalf("Set-Cookie 缺 %q: %q", want, setCookie)
		}
	}
	// 解锁后可下载子文件（?path=）与 zip
	code, _, dl := pub.do(http.MethodGet, "/s/"+token+"/download?path=a.txt", nil, nil)
	if code != http.StatusOK || string(dl) != "A" {
		t.Fatalf("解锁后下载 status=%d body=%q", code, dl)
	}
	code, _, zipBody := pub.do(http.MethodGet, "/s/"+token+"/zip", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("解锁后 zip status=%d", code)
	}
	entries := zipEntries(t, zipBody)
	if _, ok := entries["docs/a.txt"]; !ok {
		t.Fatalf("目录 ZIP 缺 docs/a.txt: %v", keysOf(entries))
	}
	// 子目录打包：条目以子目录名开头
	code, _, subZip := pub.do(http.MethodGet, "/s/"+token+"/zip?path=sub", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("子目录 zip status=%d", code)
	}
	if _, ok := zipEntries(t, subZip)["sub/b.txt"]; !ok {
		t.Fatalf("子目录 ZIP 条目不符")
	}

	// 表单解锁：303 回页面（不跟随重定向以便断言）
	formPub := newPubClient(a, true)
	code, hdr, _ = formPub.do(http.MethodPost, "/s/"+token+"/unlock",
		[]byte("password=abcd"), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if code != http.StatusSeeOther || hdr.Get("Location") != "/s/"+token+"/" {
		t.Fatalf("表单解锁 status=%d location=%q", code, hdr.Get("Location"))
	}
}

func TestShareExpiredAndRevoked(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/a.txt", []byte("A"))
	token, _ := a.createShare(t, map[string]any{"path": "/docs/a.txt"})
	if err := a.api.Shares().Update(token, func(sh *share.Share) error {
		sh.ExpiresAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
		return nil
	}); err != nil {
		t.Fatalf("update expiry: %v", err)
	}
	pub := newPubClient(a, false)
	code, _, body := pub.jsonBody(http.MethodGet, "/s/"+token+"/meta", nil)
	if code != http.StatusGone || !bytes.Contains(body, []byte("ESHARE_EXPIRED")) {
		t.Fatalf("过期 meta status=%d body=%s", code, body)
	}
	code, _, _ = pub.do(http.MethodGet, "/s/"+token+"/download", nil, nil)
	if code != http.StatusGone {
		t.Fatalf("过期 download status=%d", code)
	}
	code, _, _ = pub.do(http.MethodGet, "/s/"+token+"/", nil, nil)
	if code != http.StatusGone {
		t.Fatalf("过期 page status=%d", code)
	}

	// 非法 token 形态 → 404（不泄漏内部规则）
	code, _, body = pub.jsonBody(http.MethodGet, "/s/../meta", nil)
	if code != http.StatusNotFound {
		t.Fatalf("非法 token status=%d body=%s", code, body)
	}
}

func TestSharePathEscape(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/sub/x.txt", []byte("X"))
	token, _ := a.createShare(t, map[string]any{"path": "/docs/"})
	pub := newPubClient(a, false)

	bad := []string{
		"?path=..%2Fetc%2Fpasswd",
		"?path=%2e%2e%2fetc",
		"?path=..%5C..%5Cwindows%5Cwin.ini",
		"?path=%2Fetc%2Fpasswd",
		"?path=sub%2F..%2F..%2Fetc",
		"?path=" + strings.Repeat("a%2F", 600), // 超长
	}
	for _, q := range bad {
		code, _, body := pub.do(http.MethodGet, "/s/"+token+"/download"+q, nil, nil)
		if code != http.StatusForbidden {
			t.Fatalf("%s status=%d body=%s want=403", q, code, body)
		}
		code, _, _ = pub.do(http.MethodGet, "/s/"+token+"/zip"+q, nil, nil)
		if code != http.StatusForbidden {
			t.Fatalf("%s zip status=%d want=403", q, code)
		}
	}

	// 合法相对路径
	code, _, body := pub.do(http.MethodGet, "/s/"+token+"/download?path=sub%2Fx.txt", nil, nil)
	if code != http.StatusOK || string(body) != "X" {
		t.Fatalf("合法 ?path status=%d body=%q", code, body)
	}

	// 符号链接（指向分享根之外）→ 403；Windows 无权限时跳过
	linkPath := filepath.Join(a.data, "docs", "link-out")
	if err := os.Symlink(a.data, linkPath); err != nil {
		t.Logf("跳过符号链接用例（无法创建 symlink）: %v", err)
	}
	if _, statErr := os.Lstat(linkPath); statErr == nil {
		code, _, body := pub.do(http.MethodGet, "/s/"+token+"/download?path=link-out", nil, nil)
		if code != http.StatusForbidden {
			t.Fatalf("符号链接逃逸 status=%d body=%s want=403", code, body)
		}
	}

	// 单文件分享不允许任何相对路径
	tok2, _ := a.createShare(t, map[string]any{"path": "/docs/sub/x.txt"})
	code, _, _ = pub.do(http.MethodGet, "/s/"+tok2+"/download?path=..%2Fsecret", nil, nil)
	if code != http.StatusForbidden {
		t.Fatalf("单文件分享 ?path 逃逸 status=%d", code)
	}
	code, _, body = pub.do(http.MethodGet, "/s/"+tok2+"/download?path=x.txt", nil, nil)
	if code != http.StatusOK || string(body) != "X" {
		t.Fatalf("单文件分享同名 ?path status=%d body=%q", code, body)
	}
}

func TestShareUnlockRateLimit(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/a.txt", []byte("A"))
	token, _ := a.createShare(t, map[string]any{"path": "/docs/a.txt", "password": "abcd"})
	pub := newPubClient(a, false)
	for i := 0; i < 5; i++ {
		code, _, body := pub.do(http.MethodPost, "/s/"+token+"/unlock",
			[]byte(`{"password":"wrong"}`), map[string]string{"Content-Type": "application/json"})
		if code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次错误密码 status=%d body=%s", i+1, code, body)
		}
	}
	code, _, body := pub.do(http.MethodPost, "/s/"+token+"/unlock",
		[]byte(`{"password":"abcd"}`), map[string]string{"Content-Type": "application/json"})
	if code != http.StatusTooManyRequests || !bytes.Contains(body, []byte("ERATE")) {
		t.Fatalf("第 6 次应 429 ERATE，得到 %d %s", code, body)
	}
}

func TestSharePublicRateLimit(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/a.txt", []byte("A"))
	token, _ := a.createShare(t, map[string]any{"path": "/docs/a.txt"})
	pub := newPubClient(a, false)
	for i := 0; i < 60; i++ {
		code, _, body := pub.jsonBody(http.MethodGet, "/s/"+token+"/meta", nil)
		if code != http.StatusOK {
			t.Fatalf("第 %d 次公开请求 status=%d body=%s", i+1, code, body)
		}
	}
	code, _, body := pub.jsonBody(http.MethodGet, "/s/"+token+"/meta", nil)
	if code != http.StatusTooManyRequests || !bytes.Contains(body, []byte("ERATE")) {
		t.Fatalf("第 61 次应 429，得到 %d %s", code, body)
	}
}

// TestShareZipLimitBoundary 验证 meta.maxZipBytes 与 ZIP 体积上限的一致性。
func TestShareZipLimitBoundary(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/a.txt", []byte("A"))
	token, _ := a.createShare(t, map[string]any{"path": "/docs/a.txt"})
	pub := newPubClient(a, false)
	_, meta, _ := pub.jsonBody(http.MethodGet, "/s/"+token+"/meta", nil)
	if got, _ := meta["maxZipBytes"].(float64); int64(got) != maxShareZipBytes {
		t.Fatalf("maxZipBytes=%v want=%d", meta["maxZipBytes"], maxShareZipBytes)
	}
	code, hdr, _ := pub.do(http.MethodGet, "/s/"+token+"/zip", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("zip status=%d", code)
	}
	if hdr.Get("Content-Length") != "" {
		t.Fatalf("分享 ZIP 应为流式（无 Content-Length）")
	}
}
