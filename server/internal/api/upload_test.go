package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestUploadChunksAndResume 覆盖：乱序 offset → 409、status 续传、finish 后字节一致。
// 数据量 = 3 × 8 MiB + 1 个尾片，正好是契约里的分片场景。
func TestUploadChunksAndResume(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/uploads/.keep", []byte{}) // 确保目录存在
	const chunk = 8 << 20
	const tail = 1234
	const total = 3*chunk + tail
	data := make([]byte, total)
	for i := range data {
		data[i] = byte((i*37 + 11) % 251)
	}

	begin := a.doJSON(http.MethodPost, "/api/upload/begin", map[string]any{
		"path": "/uploads/", "name": "大文件 测试.bin", "size": total, "mtime": "2026-12-02T06:12:33Z",
	}, http.StatusOK)
	id, _ := begin["uploadId"].(string)
	if id == "" {
		t.Fatalf("begin 未返回 uploadId: %v", begin)
	}
	if got, _ := begin["chunkSize"].(float64); int(got) != chunk {
		t.Fatalf("chunkSize=%v want=%d", begin["chunkSize"], chunk)
	}
	if got, _ := begin["received"].(float64); got != 0 {
		t.Fatalf("begin received=%v", begin["received"])
	}

	partURL := func(off int) string {
		return fmt.Sprintf("/api/upload/part?uploadId=%s&offset=%d", id, off)
	}

	// 乱序：跳过第 0 片直接发 offset=1234 → 409 EEXIST
	resp, body := a.raw(http.MethodPut, partURL(tail), data[:16])
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("乱序分片 status=%d want=409 body=%s", resp.StatusCode, body)
	}
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &errBody); err != nil || errBody.Error.Code != "EEXIST" {
		t.Fatalf("乱序分片错误码不是 EEXIST: %s", body)
	}

	// status 续传：此刻应为 0
	st := a.doJSON(http.MethodGet, "/api/upload/status?uploadId="+id, nil, http.StatusOK)
	if got, _ := st["received"].(float64); got != 0 {
		t.Fatalf("status received=%v want=0", st["received"])
	}

	// 顺序发 4 片（0,1,2,尾片）
	offsets := []int{0, chunk, 2 * chunk, 3 * chunk}
	for _, off := range offsets {
		end := off + chunk
		if off == 3*chunk {
			end = total
		}
		resp, body := a.raw(http.MethodPut, partURL(off), data[off:end])
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("part offset=%d status=%d body=%s", off, resp.StatusCode, body)
		}
		var pr struct {
			Received int64 `json:"received"`
		}
		if err := json.Unmarshal(body, &pr); err != nil {
			t.Fatalf("part 响应不是 JSON: %s", body)
		}
		if pr.Received != int64(end) {
			t.Fatalf("part received=%d want=%d", pr.Received, end)
		}
	}

	// 再发一次 offset=0 → 409（证明已接收不能重放）
	resp, _ = a.raw(http.MethodPut, partURL(0), data[:16])
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("重放分片 status=%d want=409", resp.StatusCode)
	}

	// status 续传：应为 total
	st = a.doJSON(http.MethodGet, "/api/upload/status?uploadId="+id, nil, http.StatusOK)
	if got, _ := st["received"].(float64); int64(got) != total {
		t.Fatalf("status received=%v want=%d", st["received"], total)
	}
	if got, _ := st["size"].(float64); int64(got) != total {
		t.Fatalf("status size=%v want=%d", st["size"], total)
	}

	done := a.doJSON(http.MethodPost, "/api/upload/finish", map[string]any{"uploadId": id}, http.StatusOK)
	entry, _ := done["entry"].(map[string]any)
	if entry == nil {
		t.Fatalf("finish 未返回 entry: %v", done)
	}
	if got, _ := entry["size"].(float64); int64(got) != total {
		t.Fatalf("entry.size=%v want=%d", entry["size"], total)
	}
	if got, _ := entry["name"].(string); got != "大文件 测试.bin" {
		t.Fatalf("entry.name=%q", got)
	}

	onDisk, err := os.ReadFile(filepath.Join(a.drv.Root(), "uploads", "大文件 测试.bin"))
	if err != nil {
		t.Fatalf("读取落盘文件失败: %v", err)
	}
	if !bytes.Equal(onDisk, data) {
		t.Fatalf("finish 后字节不一致：disk=%d want=%d", len(onDisk), len(data))
	}

	// 会话已清理：再次 finish → 404
	resp, _ = a.raw(http.MethodPost, "/api/upload/finish", []byte(`{"uploadId":"`+id+`"}`))
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("重复 finish status=%d want=404", resp.StatusCode)
	}
}

// TestUploadFinishIncomplete 覆盖未传完就 finish。
func TestUploadFinishIncomplete(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/uploads/.keep", []byte{})
	begin := a.doJSON(http.MethodPost, "/api/upload/begin", map[string]any{
		"path": "/uploads/", "name": "half.bin", "size": 100,
	}, http.StatusOK)
	id := begin["uploadId"].(string)
	resp, _ := a.raw(http.MethodPut, fmt.Sprintf("/api/upload/part?uploadId=%s&offset=0", id), make([]byte, 10))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("part status=%d", resp.StatusCode)
	}
	resp, body := a.raw(http.MethodPost, "/api/upload/finish", []byte(`{"uploadId":"`+id+`"}`))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("未传完 finish status=%d body=%s", resp.StatusCode, body)
	}
}

// TestUploadExistAndCancel 覆盖 overwrite 语义与取消。
func TestUploadExistAndCancel(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/uploads/dup.txt", []byte("old"))
	body := map[string]any{"path": "/uploads/", "name": "dup.txt", "size": 3}
	resp, raw := a.raw(http.MethodPost, "/api/upload/begin", mustJSON(body))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("同名文件 begin status=%d body=%s", resp.StatusCode, raw)
	}

	begin := a.doJSON(http.MethodPost, "/api/upload/begin", map[string]any{
		"path": "/uploads/", "name": "dup.txt", "size": 3, "overwrite": true,
	}, http.StatusOK)
	id := begin["uploadId"].(string)
	resp, _ = a.raw(http.MethodPut, fmt.Sprintf("/api/upload/part?uploadId=%s&offset=0", id), []byte("new"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("part status=%d", resp.StatusCode)
	}
	a.doJSON(http.MethodPost, "/api/upload/finish", map[string]any{"uploadId": id}, http.StatusOK)
	got, err := os.ReadFile(filepath.Join(a.drv.Root(), "uploads", "dup.txt"))
	if err != nil || string(got) != "new" {
		t.Fatalf("overwrite 未生效: %q err=%v", got, err)
	}

	// 取消：DELETE /api/upload
	begin = a.doJSON(http.MethodPost, "/api/upload/begin", map[string]any{
		"path": "/uploads/", "name": "cancel.bin", "size": 10,
	}, http.StatusOK)
	id = begin["uploadId"].(string)
	a.doJSON(http.MethodDelete, "/api/upload?uploadId="+id, nil, http.StatusOK)
	resp, _ = a.raw(http.MethodGet, "/api/upload/status?uploadId="+id, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("取消后 status=%d want=404", resp.StatusCode)
	}
}

// TestUploadIDInjection 验证 uploadId 不能当路径用（严格白名单）。
func TestUploadIDInjection(t *testing.T) {
	a := newTestAPI(t)
	resp, _ := a.raw(http.MethodGet, "/api/upload/status?uploadId=../config", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("非法 uploadId status=%d want=404", resp.StatusCode)
	}
}

func mustJSON(v any) []byte {
	data, _ := json.Marshal(v)
	return data
}
