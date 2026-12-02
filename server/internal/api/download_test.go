package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

// TestParseRange 覆盖 Range 头解析的各种形态（含非法区间 → 416）。
func TestParseRange(t *testing.T) {
	const size int64 = 1000
	cases := []struct {
		hdr   string
		wantS int64
		wantE int64
		bad   bool
	}{
		{"bytes=0-99", 0, 99, false},
		{"bytes=100-", 100, 999, false},
		{"bytes=-10", 990, 999, false},
		{"bytes=0-2000", 0, 999, false}, // end 越界按 size-1 截断
		{"bytes=999-999", 999, 999, false},
		{"bytes=1000-", 0, 0, true},
		{"bytes=5-3", 0, 0, true},
		{"bytes=abc", 0, 0, true},
		{"items=0-1", 0, 0, true},
		{"bytes=0-1,5-6", 0, 0, true}, // 多区间不支持
		{"bytes=-0", 0, 0, true},
	}
	for _, tc := range cases {
		s, e, err := parseRange(tc.hdr, size)
		if tc.bad {
			if err == nil {
				t.Fatalf("%s: 期望错误，得到 %d-%d", tc.hdr, s, e)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: 不应报错: %v", tc.hdr, err)
		}
		if s != tc.wantS || e != tc.wantE {
			t.Fatalf("%s: 得到 %d-%d，期望 %d-%d", tc.hdr, s, e, tc.wantS, tc.wantE)
		}
	}
	if _, _, err := parseRange("bytes=0-", 0); err == nil {
		t.Fatalf("size=0 时应拒绝 Range")
	}
}

// TestDownloadRange 覆盖 200 / 206 / 416 与 Content-Disposition/ETag 头。
func TestDownloadRange(t *testing.T) {
	a := newTestAPI(t)
	data := make([]byte, 1000)
	for i := range data {
		data[i] = byte(i % 251)
	}
	a.writeFile("/docs/报告.bin", data)
	q := url.Values{"path": {"/docs/报告.bin"}}.Encode()

	// 全量
	resp, body := a.raw(http.MethodGet, "/api/download?"+q, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("全量下载 status=%d", resp.StatusCode)
	}
	if !bytes.Equal(body, data) {
		t.Fatalf("全量下载内容不一致: %d vs %d", len(body), len(data))
	}
	if got := resp.Header.Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("Accept-Ranges=%q", got)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatalf("缺少 ETag")
	}
	cd := resp.Header.Get("Content-Disposition")
	if !bytes.Contains([]byte(cd), []byte("filename*=UTF-8''")) {
		t.Fatalf("Content-Disposition 缺 filename*: %q", cd)
	}
	if !bytes.Contains([]byte(cd), []byte("%E6%8A%A5%E5%91%8A.bin")) {
		t.Fatalf("Content-Disposition 未正确编码中文: %q", cd)
	}
	if lm := resp.Header.Get("Last-Modified"); lm == "" {
		t.Fatalf("缺少 Last-Modified")
	}

	// 206：bytes=0-99
	resp, body = a.rawHdr(http.MethodGet, "/api/download?"+q, nil, map[string]string{"Range": "bytes=0-99"})
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("Range status=%d want=206", resp.StatusCode)
	}
	if len(body) != 100 || !bytes.Equal(body, data[:100]) {
		t.Fatalf("Range 内容错误 len=%d", len(body))
	}
	if cr := resp.Header.Get("Content-Range"); cr != "bytes 0-99/1000" {
		t.Fatalf("Content-Range=%q", cr)
	}

	// 206：bytes=100-
	resp, body = a.rawHdr(http.MethodGet, "/api/download?"+q, nil, map[string]string{"Range": "bytes=100-"})
	if resp.StatusCode != http.StatusPartialContent || len(body) != 900 {
		t.Fatalf("开放区间 status=%d len=%d", resp.StatusCode, len(body))
	}
	if !bytes.Equal(body, data[100:]) {
		t.Fatalf("开放区间内容不一致")
	}

	// 416：起点越界
	resp, body = a.rawHdr(http.MethodGet, "/api/download?"+q, nil, map[string]string{"Range": "bytes=999999-"})
	if resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		t.Fatalf("越界 Range status=%d want=416 body=%s", resp.StatusCode, body)
	}
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &errBody); err != nil || errBody.Error.Code != "EINVAL" {
		t.Fatalf("416 错误体不符: %s", body)
	}
	if cr := resp.Header.Get("Content-Range"); cr != "bytes */1000" {
		t.Fatalf("416 Content-Range=%q", cr)
	}

	// If-Range 匹配 → 206
	resp, _ = a.rawHdr(http.MethodGet, "/api/download?"+q, nil, map[string]string{
		"Range": "bytes=0-9", "If-Range": etag,
	})
	if resp.StatusCode != http.StatusPartialContent {
		t.Fatalf("If-Range 匹配 status=%d want=206", resp.StatusCode)
	}

	// If-Range 不匹配 → 200 全量
	resp, body = a.rawHdr(http.MethodGet, "/api/download?"+q, nil, map[string]string{
		"Range": "bytes=0-9", "If-Range": `"deadbeef"`,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("If-Range 不匹配 status=%d want=200", resp.StatusCode)
	}
	if len(body) != 1000 {
		t.Fatalf("If-Range 不匹配应回全量，实际 %d", len(body))
	}
}

// TestDownloadErrors 覆盖目录/不存在两种情况。
func TestDownloadErrors(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/dir/a.txt", []byte("x"))
	resp, body := a.raw(http.MethodGet, "/api/download?path="+url.QueryEscape("/dir/"), nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("目录下载 status=%d body=%s", resp.StatusCode, body)
	}
	resp, body = a.raw(http.MethodGet, "/api/download?path="+url.QueryEscape("/nope.txt"), nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("不存在文件 status=%d body=%s", resp.StatusCode, body)
	}
}
