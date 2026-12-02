package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestTextPreview 覆盖 UTF-8 / GB18030 / 二进制嗅探 / 截断 / 类型限制。
func TestTextPreview(t *testing.T) {
	a := newTestAPI(t)
	utf8Text := "第一行\n第二行 中文 ok\n"
	a.writeFile("/docs/笔记.md", []byte(utf8Text))

	var got struct {
		Path      string `json:"path"`
		Text      string `json:"text"`
		Encoding  string `json:"encoding"`
		Truncated bool   `json:"truncated"`
		Bytes     int    `json:"bytes"`
	}
	resp, body := a.raw(http.MethodGet, "/api/text?path="+url.QueryEscape("/docs/笔记.md"), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("text status=%d body=%s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("text 响应不是 JSON: %s", body)
	}
	if got.Text != utf8Text || got.Encoding != "utf-8" || got.Truncated {
		t.Fatalf("UTF-8 预览不符: %+v", got)
	}

	// GB18030 编码的「你好\n」必须被转码成 UTF-8。
	a.writeFile("/docs/gbk.txt", []byte{0xC4, 0xE3, 0xBA, 0xC3, 0x0A})
	resp, body = a.raw(http.MethodGet, "/api/text?path="+url.QueryEscape("/docs/gbk.txt"), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GB18030 status=%d body=%s", resp.StatusCode, body)
	}
	got = struct {
		Path      string `json:"path"`
		Text      string `json:"text"`
		Encoding  string `json:"encoding"`
		Truncated bool   `json:"truncated"`
		Bytes     int    `json:"bytes"`
	}{}
	_ = json.Unmarshal(body, &got)
	if got.Encoding != "gb18030" || got.Text != "你好\n" {
		t.Fatalf("GB18030 转码不符: %+v", got)
	}

	// 二进制：NUL 字节 → EINVAL
	a.writeFile("/docs/binary.txt", []byte("abc\x00def"))
	resp, body = a.raw(http.MethodGet, "/api/text?path="+url.QueryEscape("/docs/binary.txt"), nil)
	if resp.StatusCode != http.StatusBadRequest || !bytes.Contains(body, []byte("EINVAL")) {
		t.Fatalf("二进制嗅探 status=%d body=%s", resp.StatusCode, body)
	}

	// 类型限制：png 不允许按文本预览
	a.writeFile("/docs/pic.png", []byte{0x89, 'P', 'N', 'G'})
	resp, _ = a.raw(http.MethodGet, "/api/text?path="+url.QueryEscape("/docs/pic.png"), nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("png 文本预览 status=%d", resp.StatusCode)
	}

	// 超过 1 MiB → truncated
	big := bytes.Repeat([]byte("a"), int(maxTextBytes)+100)
	a.writeFile("/docs/big.txt", big)
	resp, body = a.raw(http.MethodGet, "/api/text?path="+url.QueryEscape("/docs/big.txt"), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("大文本 status=%d", resp.StatusCode)
	}
	got = struct {
		Path      string `json:"path"`
		Text      string `json:"text"`
		Encoding  string `json:"encoding"`
		Truncated bool   `json:"truncated"`
		Bytes     int    `json:"bytes"`
	}{}
	_ = json.Unmarshal(body, &got)
	if !got.Truncated || int64(len(got.Text)) != maxTextBytes {
		t.Fatalf("大文本截断不符: truncated=%v len=%d", got.Truncated, len(got.Text))
	}

	// 不存在 → 404
	resp, _ = a.raw(http.MethodGet, "/api/text?path=/nope.txt", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("不存在文本 status=%d", resp.StatusCode)
	}
}

// TestListStatAndPathSafety 覆盖单层列表、目录路径尾斜杠与路径逃逸。
func TestListStatAndPathSafety(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/a.txt", []byte("a"))
	a.writeFile("/dir/b.md", []byte("b"))

	var list struct {
		Path      string           `json:"path"`
		Entries   []map[string]any `json:"entries"`
		Truncated bool             `json:"truncated"`
	}
	resp, body := a.raw(http.MethodGet, "/api/list?path="+url.QueryEscape("/"), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list status=%d body=%s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("list 响应不是 JSON: %s", body)
	}
	if list.Path != "/" {
		t.Fatalf("list.path=%q", list.Path)
	}
	var foundDir, foundFile bool
	for _, e := range list.Entries {
		name, _ := e["name"].(string)
		switch name {
		case "dir":
			foundDir = true
			if p, _ := e["path"].(string); p != "/dir/" {
				t.Fatalf("目录 path 应带尾斜杠，得到 %q", p)
			}
			if kind, _ := e["kind"].(string); kind != "folder" {
				t.Fatalf("目录 kind=%q", kind)
			}
		case "a.txt":
			foundFile = true
			if kind, _ := e["kind"].(string); kind != "text" {
				t.Fatalf("a.txt kind=%q", kind)
			}
			if mime, _ := e["mime"].(string); !strings.HasPrefix(mime, "text/plain") {
				t.Fatalf("a.txt mime=%q", mime)
			}
		case ".trash", ".uploads":
			t.Fatalf("顶层列表不应出现内部目录 %q", name)
		}
	}
	if !foundDir || !foundFile {
		t.Fatalf("列表缺条目: %+v", list.Entries)
	}

	// 路径逃逸 → 403 EFORBIDDEN
	resp, body = a.raw(http.MethodGet, "/api/list?path="+url.QueryEscape("/../../etc"), nil)
	if resp.StatusCode != http.StatusForbidden || !bytes.Contains(body, []byte("EFORBIDDEN")) {
		t.Fatalf("路径逃逸 status=%d body=%s", resp.StatusCode, body)
	}

	// NUL 字节 → 400
	resp, body = a.raw(http.MethodGet, "/api/list?path="+url.QueryEscape("/a\x00b"), nil)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("NUL 路径 status=%d body=%s", resp.StatusCode, body)
	}

	// 内部目录不可浏览
	resp, _ = a.raw(http.MethodGet, "/api/list?path=/.trash/", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("内部目录 list status=%d want=404", resp.StatusCode)
	}

	// stat
	resp, body = a.raw(http.MethodGet, "/api/stat?path="+url.QueryEscape("/dir/"), nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stat status=%d body=%s", resp.StatusCode, body)
	}
	var st struct {
		Entry map[string]any `json:"entry"`
	}
	_ = json.Unmarshal(body, &st)
	if isDir, _ := st.Entry["isDir"].(bool); !isDir {
		t.Fatalf("stat 目录 isDir=false: %s", body)
	}
	resp, _ = a.raw(http.MethodGet, "/api/stat?path=/dir/nope", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stat 不存在 status=%d", resp.StatusCode)
	}
}

// TestSearch 覆盖大小写不敏感、maxDepth 与 q 校验。
func TestSearch(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/report-2026.md", []byte("x"))
	a.writeFile("/docs/sub/Report-Final.txt", []byte("x"))
	a.writeFile("/docs/sub/deep/report.txt", []byte("x"))
	a.writeFile("/other.txt", []byte("x"))

	search := func(query string) (int, []map[string]any, bool) {
		t.Helper()
		resp, body := a.raw(http.MethodGet, "/api/search?"+query, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("search %s status=%d body=%s", query, resp.StatusCode, body)
		}
		var out struct {
			Entries   []map[string]any `json:"entries"`
			Truncated bool             `json:"truncated"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("search 响应不是 JSON: %s", body)
		}
		return len(out.Entries), out.Entries, out.Truncated
	}

	n, entries, _ := search("q=report&path=/")
	if n != 3 {
		t.Fatalf("search 命中 %d 条，期望 3: %+v", n, entries)
	}

	n, _, _ = search("q=report&path=/docs/&maxDepth=1")
	if n != 1 {
		t.Fatalf("maxDepth=1 命中 %d 条，期望 1", n)
	}

	if resp, _ := a.raw(http.MethodGet, "/api/search?q=", nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("空 q status=%d", resp.StatusCode)
	}
	long := strings.Repeat("q", 129)
	if resp, _ := a.raw(http.MethodGet, "/api/search?q="+long, nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("超长 q status=%d", resp.StatusCode)
	}

	// limit 截断
	a.writeFile("/many/report1.txt", []byte("x"))
	a.writeFile("/many/report2.txt", []byte("x"))
	n, _, truncated := search("q=report&path=/many/&limit=1")
	if n != 1 || !truncated {
		t.Fatalf("limit 截断不符 n=%d truncated=%v", n, truncated)
	}
}
