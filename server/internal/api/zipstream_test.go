package api

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"xdrive/internal/config"
)

// zipEntries 读取响应体里的 ZIP，返回 name → content。
func zipEntries(t *testing.T, body []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("ZIP 解析失败: %v", err)
	}
	out := make(map[string][]byte, len(zr.File))
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("打开条目 %s 失败: %v", f.Name, err)
		}
		data, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = data
	}
	return out
}

// TestZipChineseAndNested 覆盖中文条目名、深层目录与内容正确性。
func TestZipChineseAndNested(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/a.txt", []byte("root-a"))
	a.writeFile("/dir/a.txt", []byte("dir-a"))
	a.writeFile("/dir/子目录/深层 文件.txt", []byte("deep"))
	a.writeFile("/dir/sub/deep/中文名.md", []byte("# 标题\n"))

	resp, body := a.raw(http.MethodPost, "/api/zip", mustJSON(map[string]any{
		"paths": []string{"/a.txt", "/dir/"}, "name": "云匣导出",
	}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("zip status=%d body=%s", resp.StatusCode, body)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("Content-Type=%q", ct)
	}
	cd := resp.Header.Get("Content-Disposition")
	if !strings.Contains(cd, "filename*=UTF-8''") || !strings.Contains(cd, "%E4%BA%91%E5%8C%A3") {
		t.Fatalf("Content-Disposition 不允许：%q", cd)
	}
	if resp.Header.Get("Content-Length") != "" {
		t.Fatalf("ZIP 不应有 Content-Length（契约要求流式），实际 %q", resp.Header.Get("Content-Length"))
	}
	if len(resp.TransferEncoding) == 0 || resp.TransferEncoding[0] != "chunked" {
		t.Fatalf("ZIP 应为 chunked 流式，TransferEncoding=%v", resp.TransferEncoding)
	}

	entries := zipEntries(t, body)
	want := []string{
		"a.txt",
		"dir/",
		"dir/a.txt",
		"dir/sub/",
		"dir/sub/deep/",
		"dir/sub/deep/中文名.md",
		"dir/子目录/",
		"dir/子目录/深层 文件.txt",
	}
	for _, name := range want {
		if _, ok := entries[name]; !ok {
			t.Fatalf("ZIP 缺少条目 %q，实际=%v", name, keysOf(entries))
		}
	}
	if string(entries["dir/a.txt"]) != "dir-a" {
		t.Fatalf("dir/a.txt 内容=%q", entries["dir/a.txt"])
	}
	if string(entries["dir/子目录/深层 文件.txt"]) != "deep" {
		t.Fatalf("深层中文文件内容不符")
	}
	if string(entries["a.txt"]) != "root-a" {
		t.Fatalf("a.txt 内容不符")
	}
}

// TestZipNameConflict 覆盖同名顶层项自动改名（a.txt / x/a.txt / y/a.txt）。
func TestZipNameConflict(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/a.txt", []byte("A"))
	a.writeFile("/dir/a.txt", []byte("DIR-A"))
	a.writeFile("/x/同名.txt", []byte("X"))
	a.writeFile("/y/同名.txt", []byte("Y"))

	resp, body := a.raw(http.MethodPost, "/api/zip", mustJSON(map[string]any{
		"paths": []string{"/a.txt", "/dir/a.txt", "/x/同名.txt", "/y/同名.txt"},
	}))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("zip status=%d body=%s", resp.StatusCode, body)
	}
	entries := zipEntries(t, body)
	for _, name := range []string{"a.txt", "a (2).txt", "同名.txt", "同名 (2).txt"} {
		if _, ok := entries[name]; !ok {
			t.Fatalf("缺少去重条目 %q，实际=%v", name, keysOf(entries))
		}
	}
	if string(entries["a.txt"]) != "A" || string(entries["a (2).txt"]) != "DIR-A" {
		t.Fatalf("同名文件内容映射错误")
	}
}

// TestZipEntryLimit 覆盖递归条目上限 → ELIMIT。
func TestZipEntryLimit(t *testing.T) {
	a := newTestAPI(t, func(c *config.Config) {
		c.Limits.ZipMaxEntries = 3
	})
	for i := 0; i < 5; i++ {
		a.writeFile(fmt.Sprintf("/big/f%d.txt", i), []byte("x"))
	}
	resp, body := a.raw(http.MethodPost, "/api/zip", mustJSON(map[string]any{"paths": []string{"/big/"}}))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限 status=%d body=%s", resp.StatusCode, body)
	}
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &errBody); err != nil || errBody.Error.Code != "ELIMIT" {
		t.Fatalf("超限错误码不是 ELIMIT: %s", body)
	}
}

// TestZipTopLevelLimit 覆盖 2000 顶层项上限（在 stat 之前就拒绝）。
func TestZipTopLevelLimit(t *testing.T) {
	a := newTestAPI(t)
	paths := make([]string, maxZipTopLevel+1)
	for i := range paths {
		paths[i] = fmt.Sprintf("/f%d", i)
	}
	resp, body := a.raw(http.MethodPost, "/api/zip", mustJSON(map[string]any{"paths": paths}))
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("顶层超限 status=%d body=%s", resp.StatusCode, body)
	}
}

func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
