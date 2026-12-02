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
		map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "netdisk.xiaochengxu.dev"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("带 X-Forwarded 创建 status=%d body=%s", resp.StatusCode, body)
	}
	var created struct {
		Share map[string]any `json:"share"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("响应不是 JSON: %s", body)
	}
	if got, _ := created.Share["url"].(string); !strings.HasPrefix(got, "https://netdisk.xiaochengxu.dev/s/") {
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

// TestSharePatch 覆盖 PATCH 的「传了才改」语义（v2）。
func TestSharePatch(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/report.txt", []byte("R"))
	token, sh := a.createShare(t, map[string]any{"path": "/docs/report.txt"})
	origExp, _ := sh["expiresAt"].(string)

	// 改有效期 → 24h，meta 同步
	patched := a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token, "expiresInHours": 24}, http.StatusOK)
	ps, _ := patched["share"].(map[string]any)
	newExp, _ := ps["expiresAt"].(string)
	if newExp == "" || newExp == origExp {
		t.Fatalf("PATCH 未改 expiresAt: %q -> %q", origExp, newExp)
	}
	if ps["hasPassword"] != false {
		t.Fatalf("PATCH 后 hasPassword 应仍为 false")
	}
	pub := newPubClient(a, false)
	_, meta, _ := pub.jsonBody(http.MethodGet, "/s/"+token+"/meta", nil)
	if meta["expiresAt"] != newExp {
		t.Fatalf("meta.expiresAt=%v want=%v", meta["expiresAt"], newExp)
	}

	// 设置密码 old-pass，未改之前旧密码可解锁
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token, "password": "old-pass"}, http.StatusOK)
	c1 := newPubClient(a, false)
	if code, _, _ := c1.jsonBody(http.MethodPost, "/s/"+token+"/unlock", map[string]any{"password": "old-pass"}); code != http.StatusOK {
		t.Fatalf("old-pass 解锁 status=%d", code)
	}

	// 改密码 → 旧密码 401、新密码 200
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token, "password": "new-pass"}, http.StatusOK)
	c2 := newPubClient(a, false)
	if code, _, _ := c2.jsonBody(http.MethodPost, "/s/"+token+"/unlock", map[string]any{"password": "old-pass"}); code != http.StatusUnauthorized {
		t.Fatalf("改密码后旧密码应 401，得到 %d", code)
	}
	if code, _, _ := c2.jsonBody(http.MethodPost, "/s/"+token+"/unlock", map[string]any{"password": "new-pass"}); code != http.StatusOK {
		t.Fatalf("新密码应 200，得到 %d", code)
	}

	// 清除密码 → hasPassword=false，无 Cookie 直接下载
	cleared := a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token, "password": ""}, http.StatusOK)
	cs, _ := cleared["share"].(map[string]any)
	if cs["hasPassword"] != false {
		t.Fatalf("清除密码后 hasPassword 应为 false")
	}
	c3 := newPubClient(a, false)
	if code, _, body := c3.do(http.MethodGet, "/s/"+token+"/download", nil, nil); code != http.StatusOK || len(body) != 1 {
		t.Fatalf("清除密码后应可直接下载，得到 %d %q", code, body)
	}

	// 只传 token = 不改
	before := a.doJSON(http.MethodGet, "/api/share", nil, http.StatusOK)
	noop := a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token}, http.StatusOK)
	ns, _ := noop["share"].(map[string]any)
	if ns["expiresAt"] != newExp {
		t.Fatalf("只传 token 不应改 expiresAt: %v", ns["expiresAt"])
	}
	_ = before

	// 参数校验 + 不存在/已撤销
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token, "expiresInHours": 99999}, http.StatusBadRequest)
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token, "expiresInHours": -1}, http.StatusBadRequest)
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token, "password": "abc"}, http.StatusBadRequest)
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token, "password": strings.Repeat("a", 65)}, http.StatusBadRequest)
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": strings.Repeat("z", 32), "expiresInHours": 1}, http.StatusNotFound)
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"expiresInHours": 1}, http.StatusBadRequest)
	a.doJSON(http.MethodDelete, "/api/share?token="+token, nil, http.StatusOK)
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token, "expiresInHours": 1}, http.StatusNotFound)

	// 过期但未撤销的分享：PATCH 续期后立刻可访问
	token2, _ := a.createShare(t, map[string]any{"path": "/docs/report.txt", "expiresInHours": 1})
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if err := a.api.Shares().Update(token2, func(s *share.Share) error {
		s.ExpiresAt = past
		s.UpdatedAt = past
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pub2 := newPubClient(a, false)
	if code, _, _ := pub2.jsonBody(http.MethodGet, "/s/"+token2+"/meta", nil); code != http.StatusGone {
		t.Fatalf("过期后 meta 应 410，得到 %d", code)
	}
	a.doJSON(http.MethodPatch, "/api/share", map[string]any{"token": token2, "expiresInHours": 24}, http.StatusOK)
	if code, _, _ := pub2.jsonBody(http.MethodGet, "/s/"+token2+"/meta", nil); code != http.StatusOK {
		t.Fatalf("续期后 meta 应 200，得到 %d", code)
	}

	// PATCH 缺 CSRF → 403
	csrfResp, _ := a.rawHdr(http.MethodPatch, "/api/share", mustJSON(map[string]any{"token": token2}), map[string]string{"X-XD-Request": ""})
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("PATCH 缺 X-XD-Request status=%d want=403", csrfResp.StatusCode)
	}
}

// TestShareBrowse 覆盖 GET /s/<t>/list 与目录分享页面（v2）。
func TestShareBrowse(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/报告.pdf", []byte("PDF"))
	a.writeFile("/docs/sub/a.txt", []byte("A"))
	token, _ := a.createShare(t, map[string]any{"path": "/docs/"})
	pub := newPubClient(a, false)

	// 根目录
	code, root, raw := pub.jsonBody(http.MethodGet, "/s/"+token+"/list", nil)
	if code != http.StatusOK {
		t.Fatalf("list root status=%d body=%s", code, raw)
	}
	if root["path"] != "" {
		t.Fatalf("根目录 path 应为空串，得到 %v", root["path"])
	}
	crumbs, _ := root["crumbs"].([]any)
	if len(crumbs) != 1 {
		t.Fatalf("根目录 crumbs=%v", root["crumbs"])
	}
	first, _ := crumbs[0].(map[string]any)
	if first["name"] != "docs" || first["path"] != "" {
		t.Fatalf("根 crumb 不符: %v", first)
	}
	entries, _ := root["entries"].([]any)
	byName := map[string]map[string]any{}
	for _, e := range entries {
		m, _ := e.(map[string]any)
		byName[m["name"].(string)] = m
	}
	if sub, ok := byName["sub"]; !ok || sub["isDir"] != true || sub["path"] != "sub/" {
		t.Fatalf("子目录条目不符: %v", byName["sub"])
	}
	if f, ok := byName["报告.pdf"]; !ok || f["isDir"] != false || f["path"] != "报告.pdf" || f["kind"] != "pdf" {
		t.Fatalf("文件条目不符: %v", byName["报告.pdf"])
	}
	if _, ok := byName["sub"]["mtime"].(string); !ok {
		t.Fatalf("条目缺 mtime")
	}

	// 子目录
	code, sub, _ := pub.jsonBody(http.MethodGet, "/s/"+token+"/list?path=sub", nil)
	if code != http.StatusOK || sub["path"] != "sub/" {
		t.Fatalf("list sub status=%d path=%v", code, sub["path"])
	}
	subCrumbs, _ := sub["crumbs"].([]any)
	if len(subCrumbs) != 2 {
		t.Fatalf("子目录 crumbs=%v", subCrumbs)
	}
	lastCrumb, _ := subCrumbs[1].(map[string]any)
	if lastCrumb["name"] != "sub" || lastCrumb["path"] != "sub/" {
		t.Fatalf("子目录 crumb 不符: %v", lastCrumb)
	}
	subEntries, _ := sub["entries"].([]any)
	if len(subEntries) != 1 {
		t.Fatalf("子目录条目数=%d", len(subEntries))
	}
	se, _ := subEntries[0].(map[string]any)
	if se["path"] != "sub/a.txt" || se["name"] != "a.txt" {
		t.Fatalf("子目录条目=%v", se)
	}

	// 越界
	code, _, _ = pub.jsonBody(http.MethodGet, "/s/"+token+"/list?path=..%2Fetc", nil)
	if code != http.StatusForbidden {
		t.Fatalf("list 越界 status=%d want=403", code)
	}

	// 目录页：面包屑 + 列表 + ZIP 链接
	code, _, page := pub.do(http.MethodGet, "/s/"+token+"/", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("目录页 status=%d", code)
	}
	html := string(page)
	for _, want := range []string{"class=\"files\"", "报告.pdf", "?path=sub%2F", "打包下载本目录 ZIP", "/s/" + token + "/zip"} {
		if !strings.Contains(html, want) {
			t.Fatalf("目录页缺 %q", want)
		}
	}
	// 子目录页：crumb + 文件下载链接 + 当前目录 ZIP
	code, _, subPage := pub.do(http.MethodGet, "/s/"+token+"/?path=sub", nil, nil)
	if code != http.StatusOK {
		t.Fatalf("子目录页 status=%d", code)
	}
	subHTML := string(subPage)
	for _, want := range []string{"a.txt", "/download?path=sub%2Fa.txt", "/s/" + token + "/zip?path=sub%2F"} {
		if !strings.Contains(subHTML, want) {
			t.Fatalf("子目录页缺 %q", want)
		}
	}

	// 单文件分享页面不列表
	tokenFile, _ := a.createShare(t, map[string]any{"path": "/docs/报告.pdf"})
	_, _, filePage := pub.do(http.MethodGet, "/s/"+tokenFile+"/", nil, nil)
	if strings.Contains(string(filePage), "class=\"files\"") || !strings.Contains(string(filePage), "下载文件") {
		t.Fatalf("单文件页不应包含列表")
	}
	if code, _, _ := pub.jsonBody(http.MethodGet, "/s/"+tokenFile+"/list", nil); code != http.StatusBadRequest {
		t.Fatalf("单文件分享 list 应 400，得到 %d", code)
	}

	// 锁定分享未解锁 list → 401
	lockedToken, _ := a.createShare(t, map[string]any{"path": "/docs/", "password": "abcd"})
	lockedPub := newPubClient(a, false)
	if code, _, body := lockedPub.jsonBody(http.MethodGet, "/s/"+lockedToken+"/list", nil); code != http.StatusUnauthorized || !bytes.Contains(body, []byte("EFORBIDDEN")) {
		t.Fatalf("锁定分享 list status=%d body=%s", code, body)
	}
}

// TestShareListWindow 覆盖 GET /api/share 的 90 天窗口。
func TestShareListWindow(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/a.txt", []byte("A"))
	token, _ := a.createShare(t, map[string]any{"path": "/docs/a.txt"})
	old := time.Now().Add(-100 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := a.api.Shares().Update(token, func(s *share.Share) error {
		s.CreatedAt, s.UpdatedAt = old, old
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	list := a.doJSON(http.MethodGet, "/api/share", nil, http.StatusOK)
	if shares, _ := list["shares"].([]any); len(shares) != 0 {
		t.Fatalf("100 天前的分享不应出现在列表: %v", shares)
	}
	recent := time.Now().Add(-89 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := a.api.Shares().Update(token, func(s *share.Share) error {
		s.CreatedAt, s.UpdatedAt = recent, recent
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	list = a.doJSON(http.MethodGet, "/api/share", nil, http.StatusOK)
	if shares, _ := list["shares"].([]any); len(shares) != 1 {
		t.Fatalf("89 天前的分享应出现在列表")
	}
}

// TestSharePruneShares 覆盖启动/每日清理入口（30 天撤销/过期）。
func TestSharePruneShares(t *testing.T) {
	a := newTestAPI(t)
	old := time.Now().Add(-40 * 24 * time.Hour).UTC().Format(time.RFC3339)
	if err := a.api.Shares().Create(&share.Share{
		Token: strings.Repeat("P", 32), Path: "/x.txt", Name: "x.txt",
		CreatedAt: old, UpdatedAt: old, Revoked: true,
	}); err != nil {
		t.Fatal(err)
	}
	if removed := a.api.PruneShares(); removed != 1 {
		t.Fatalf("PruneShares removed=%d want=1", removed)
	}
	if _, ok := a.api.Shares().Get(strings.Repeat("P", 32)); ok {
		t.Fatalf("超期撤销记录应被删除")
	}
}

