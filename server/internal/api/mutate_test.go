package api

import (
	"net/http"
	"strings"
	"testing"
)

func asList(t *testing.T, v any) []map[string]any {
	t.Helper()
	raw, ok := v.([]any)
	if !ok {
		t.Fatalf("不是数组: %#v", v)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("数组元素不是对象: %#v", item)
		}
		out = append(out, m)
	}
	return out
}

func strField(t *testing.T, m map[string]any, key string) string {
	t.Helper()
	s, _ := m[key].(string)
	return s
}

// TestMkdirRenameMoveCopy 覆盖变更类接口的主要语义。
func TestMkdirRenameMoveCopy(t *testing.T) {
	a := newTestAPI(t)

	a.doJSON(http.MethodPost, "/api/mkdir", map[string]any{"path": "/docs"}, http.StatusOK)
	a.doJSON(http.MethodPost, "/api/mkdir", map[string]any{"path": "/docs"}, http.StatusConflict) // EEXIST
	a.doJSON(http.MethodPost, "/api/mkdir", map[string]any{"path": "/nope/child"}, http.StatusNotFound)

	a.writeFile("/docs/a.txt", []byte("A"))
	rn := a.doJSON(http.MethodPost, "/api/rename", map[string]any{"path": "/docs/a.txt", "name": "b.txt"}, http.StatusOK)
	entry, _ := rn["entry"].(map[string]any)
	if strField(t, entry, "path") != "/docs/b.txt" {
		t.Fatalf("rename 后 path=%q", strField(t, entry, "path"))
	}
	// 非法名字
	a.doJSON(http.MethodPost, "/api/rename", map[string]any{"path": "/docs/b.txt", "name": "a/b"}, http.StatusBadRequest)
	a.doJSON(http.MethodPost, "/api/rename", map[string]any{"path": "/docs/b.txt", "name": "CON"}, http.StatusBadRequest)

	// move
	a.doJSON(http.MethodPost, "/api/mkdir", map[string]any{"path": "/dest"}, http.StatusOK)
	mv := a.doJSON(http.MethodPost, "/api/move", map[string]any{
		"paths": []string{"/docs/b.txt"}, "dest": "/dest/",
	}, http.StatusOK)
	if ok, _ := mv["ok"].(bool); !ok {
		t.Fatalf("move ok=false: %v", mv)
	}
	moved := asList(t, mv["moved"])
	if len(moved) != 1 || strField(t, moved[0], "to") != "/dest/b.txt" {
		t.Fatalf("moved 不符: %v", moved)
	}

	// 目录移进自己的子目录 → 该项 EINVAL，但 HTTP 200
	a.doJSON(http.MethodPost, "/api/mkdir", map[string]any{"path": "/dest/sub"}, http.StatusOK)
	mv = a.doJSON(http.MethodPost, "/api/move", map[string]any{
		"paths": []string{"/dest/"}, "dest": "/dest/sub/",
	}, http.StatusOK)
	if ok, _ := mv["ok"].(bool); ok {
		t.Fatalf("移进自身子目录应失败")
	}
	failed := asList(t, mv["failed"])
	if len(failed) != 1 || strField(t, failed[0], "code") != "EINVAL" {
		t.Fatalf("failed 不符: %v", failed)
	}

	// copy：先成功，再冲突，再 overwrite
	a.doJSON(http.MethodPost, "/api/mkdir", map[string]any{"path": "/dest2"}, http.StatusOK)
	cp := a.doJSON(http.MethodPost, "/api/copy", map[string]any{
		"paths": []string{"/dest/"}, "dest": "/dest2/",
	}, http.StatusOK)
	if ok, _ := cp["ok"].(bool); !ok {
		t.Fatalf("copy ok=false: %v", cp)
	}
	if _, err := a.drv.Stat(t.Context(), "/dest2/dest/b.txt"); err != nil {
		t.Fatalf("目录深拷贝缺文件: %v", err)
	}
	cp = a.doJSON(http.MethodPost, "/api/copy", map[string]any{
		"paths": []string{"/dest/"}, "dest": "/dest2/",
	}, http.StatusOK)
	if ok, _ := cp["ok"].(bool); ok {
		t.Fatalf("重复 copy 应 EEXIST")
	}
	cp = a.doJSON(http.MethodPost, "/api/copy", map[string]any{
		"paths": []string{"/dest/"}, "dest": "/dest2/", "overwrite": true,
	}, http.StatusOK)
	if ok, _ := cp["ok"].(bool); !ok {
		t.Fatalf("overwrite copy 应成功: %v", cp)
	}
}

// TestTrashRestorePurge 覆盖软删 → 回收站列表 → 恢复（含重名）→ 清空。
func TestTrashRestorePurge(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/docs/b.txt", []byte("B"))

	del := a.doJSON(http.MethodPost, "/api/delete", map[string]any{"paths": []string{"/docs/b.txt"}}, http.StatusOK)
	trashed := asList(t, del["trashed"])
	if len(trashed) != 1 || !strings.HasPrefix(strField(t, trashed[0], "trashPath"), "/.trash/") {
		t.Fatalf("trashed 不符: %v", trashed)
	}
	trashPath := strField(t, trashed[0], "trashPath")

	list := a.doJSON(http.MethodGet, "/api/trash", nil, http.StatusOK)
	items := asList(t, list["items"])
	if len(items) != 1 || strField(t, items[0], "original") != "/docs/b.txt" || strField(t, items[0], "name") != "b.txt" {
		t.Fatalf("回收站条目不符: %v", items)
	}

	// 恢复
	res := a.doJSON(http.MethodPost, "/api/trash/restore", map[string]any{"trashPaths": []string{trashPath}}, http.StatusOK)
	restored := asList(t, res["restored"])
	if len(restored) != 1 || strField(t, restored[0], "path") != "/docs/b.txt" {
		t.Fatalf("restored 不符: %v", restored)
	}
	if _, err := a.drv.Stat(t.Context(), "/docs/b.txt"); err != nil {
		t.Fatalf("恢复后文件不存在: %v", err)
	}

	// 再删一次，占用原路径后恢复 → 落到「b (恢复 1).txt」
	a.doJSON(http.MethodPost, "/api/delete", map[string]any{"paths": []string{"/docs/b.txt"}}, http.StatusOK)
	a.writeFile("/docs/b.txt", []byte("occupied"))
	list = a.doJSON(http.MethodGet, "/api/trash", nil, http.StatusOK)
	items = asList(t, list["items"])
	if len(items) != 1 {
		t.Fatalf("回收站条目数=%d", len(items))
	}
	res = a.doJSON(http.MethodPost, "/api/trash/restore", map[string]any{
		"trashPaths": []string{strField(t, items[0], "trashPath")},
	}, http.StatusOK)
	restored = asList(t, res["restored"])
	if len(restored) != 1 || strField(t, restored[0], "path") != "/docs/b (恢复 1).txt" {
		t.Fatalf("重名恢复未按「原名 (恢复 N)」: %v", restored)
	}

	// 清空回收站（先删掉恢复出来的文件）
	a.doJSON(http.MethodPost, "/api/delete", map[string]any{"paths": []string{"/docs/b.txt"}}, http.StatusOK)
	a.doJSON(http.MethodPost, "/api/trash/purge", map[string]any{"all": true}, http.StatusOK)
	list = a.doJSON(http.MethodGet, "/api/trash", nil, http.StatusOK)
	if items = asList(t, list["items"]); len(items) != 0 {
		t.Fatalf("清空后回收站仍有条目: %v", items)
	}
}

// TestDeletePermanent 覆盖 permanent 删除（不进回收站）。
func TestDeletePermanent(t *testing.T) {
	a := newTestAPI(t)
	a.writeFile("/p.txt", []byte("P"))
	del := a.doJSON(http.MethodPost, "/api/delete", map[string]any{
		"paths": []string{"/p.txt"}, "permanent": true,
	}, http.StatusOK)
	deleted, _ := del["deleted"].([]any)
	if len(deleted) != 1 || deleted[0] != "/p.txt" {
		t.Fatalf("deleted 不符: %v", del)
	}
	if _, err := a.drv.Stat(t.Context(), "/p.txt"); err == nil {
		t.Fatalf("permanent 删除后文件仍在")
	}
	list := a.doJSON(http.MethodGet, "/api/trash", nil, http.StatusOK)
	if items := asList(t, list["items"]); len(items) != 0 {
		t.Fatalf("permanent 删除不应进回收站: %v", items)
	}
}

// TestWriteToInternalRejected 覆盖禁止写内部目录（防止破坏回收站/分片区）。
func TestWriteToInternalRejected(t *testing.T) {
	a := newTestAPI(t)
	resp, body := a.raw(http.MethodPost, "/api/mkdir", mustJSON(map[string]any{"path": "/.trash/evil"}))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("往 .trash 建目录 status=%d body=%s", resp.StatusCode, body)
	}
	resp, _ = a.raw(http.MethodGet, "/api/stat?path="+"/.trash/", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("stat 内部目录 status=%d want=404", resp.StatusCode)
	}
}
