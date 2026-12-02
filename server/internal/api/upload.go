// 分片上传：begin → part(offset) → finish，落 <data>/.uploads/<id>.part。
//
// 契约要点：
//   - offset 必须等于当前 received，否则 409 EEXIST（客户端据 status.received 续传）；
//   - 分段 ≤ 8 MiB（config.limits.chunk_bytes），单文件 ≤ config.limits.max_file_bytes；
//   - 小文件也走同一接口（begin → 1 part → finish），前端不分支；
//   - finish 原子落位（local 用 temp+rename，S3 用 PutObject 整体写）；
//   - 启动时清理 24h 以上的孤儿分片。
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"xdrive/internal/driver"
	"xdrive/internal/model"
	"xdrive/internal/pathutil"
)

var (
	// errUploadOffset 表示分片 offset 与 received 不一致（→ 409 EEXIST）。
	errUploadOffset = errors.New("分片偏移不一致")
	// errUploadNotFound 表示上传会话不存在（→ 404 ENOTFOUND）。
	errUploadNotFound = errors.New("上传会话不存在")
)

// uploadIDPattern 严格限定 id 形态，杜绝把 uploadId 当路径用造成穿越。
var uploadIDPattern = regexp.MustCompile(`^u_[0-9a-f]{16,64}$`)

// uploadSession 是 <id>.json 的内容，进程重启后仍可续传。
type uploadSession struct {
	ID        string `json:"id"`
	Target    string `json:"target"`
	Size      int64  `json:"size"`
	Mtime     string `json:"mtime,omitempty"`
	Overwrite bool   `json:"overwrite"`
	Created   string `json:"created"`
}

// UploadManager 管理分片暂存区。
type UploadManager struct {
	dir       string
	chunkSize int64
	maxBytes  int64
	now       func() time.Time

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// NewUploadManager 准备暂存目录（永远是本机磁盘，S3 也一样中转）。
func NewUploadManager(dir string, chunkSize, maxBytes int64) (*UploadManager, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("upload: 暂存目录为空")
	}
	if chunkSize <= 0 {
		chunkSize = 8 << 20
	}
	if maxBytes <= 0 {
		maxBytes = driver.MaxFileBytesHard
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("upload: 创建暂存目录失败: %w", err)
	}
	return &UploadManager{
		dir:       filepath.Clean(dir),
		chunkSize: chunkSize,
		maxBytes:  maxBytes,
		now:       time.Now,
		locks:     make(map[string]*sync.Mutex),
	}, nil
}

// ChunkSize 返回分片大小。
func (m *UploadManager) ChunkSize() int64 { return m.chunkSize }

// MaxBytes 返回单文件上限。
func (m *UploadManager) MaxBytes() int64 { return m.maxBytes }

func (m *UploadManager) partPath(id string) string { return filepath.Join(m.dir, id+".part") }
func (m *UploadManager) metaPath(id string) string { return filepath.Join(m.dir, id+".json") }

func (m *UploadManager) lockFor(id string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.locks[id]
	if !ok {
		l = &sync.Mutex{}
		m.locks[id] = l
	}
	return l
}

func (m *UploadManager) releaseLock(id string) {
	m.mu.Lock()
	delete(m.locks, id)
	m.mu.Unlock()
}

// NewUploadID 生成 u_ + 32 hex 的会话 id。
func NewUploadID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "u_" + hex.EncodeToString(buf), nil
}

// Begin 登记会话并落 meta（原子写）。
func (m *UploadManager) Begin(sess uploadSession) error {
	if !uploadIDPattern.MatchString(sess.ID) {
		return fmt.Errorf("%w: uploadId 非法", driver.ErrInvalid)
	}
	data, err := json.Marshal(sess)
	if err != nil {
		return fmt.Errorf("%w: %v", driver.ErrIO, err)
	}
	tmp := m.metaPath(sess.ID) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("%w: 写会话元数据失败: %v", driver.ErrIO, err)
	}
	if err := os.Rename(tmp, m.metaPath(sess.ID)); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("%w: 落会话元数据失败: %v", driver.ErrIO, err)
	}
	return nil
}

func (m *UploadManager) load(id string) (*uploadSession, error) {
	if !uploadIDPattern.MatchString(id) {
		return nil, fmt.Errorf("%w: %s", errUploadNotFound, id)
	}
	data, err := os.ReadFile(m.metaPath(id))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("%w: %s", errUploadNotFound, id)
		}
		return nil, fmt.Errorf("%w: %v", driver.ErrIO, err)
	}
	var sess uploadSession
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, fmt.Errorf("%w: 会话元数据损坏", driver.ErrIO)
	}
	return &sess, nil
}

// Received 返回已接收字节数。
func (m *UploadManager) Received(id string) (int64, error) {
	if !uploadIDPattern.MatchString(id) {
		return 0, fmt.Errorf("%w: %s", errUploadNotFound, id)
	}
	fi, err := os.Stat(m.partPath(id))
	if err != nil {
		if os.IsNotExist(err) {
			// 会话存在但还没传分片：received = 0。
			if _, lerr := m.load(id); lerr != nil {
				return 0, lerr
			}
			return 0, nil
		}
		return 0, fmt.Errorf("%w: %v", driver.ErrIO, err)
	}
	return fi.Size(), nil
}

// Status 返回续传所需的 received/size。
func (m *UploadManager) Status(id string) (received, size int64, err error) {
	sess, err := m.load(id)
	if err != nil {
		return 0, 0, err
	}
	received, err = m.Received(id)
	if err != nil {
		return 0, 0, err
	}
	return received, sess.Size, nil
}

// Append 把 r 追加到 offset 处；offset != received 时返回 errUploadOffset。
func (m *UploadManager) Append(ctx context.Context, id string, offset int64, r io.Reader) (int64, error) {
	if !uploadIDPattern.MatchString(id) {
		return 0, fmt.Errorf("%w: %s", errUploadNotFound, id)
	}
	lock := m.lockFor(id)
	lock.Lock()
	defer lock.Unlock()

	sess, err := m.load(id)
	if err != nil {
		return 0, err
	}
	part := m.partPath(id)
	var cur int64
	if fi, statErr := os.Stat(part); statErr == nil {
		cur = fi.Size()
	} else if !os.IsNotExist(statErr) {
		return 0, fmt.Errorf("%w: %v", driver.ErrIO, statErr)
	}
	if offset != cur {
		return cur, fmt.Errorf("%w: 期望 offset=%d，请求 offset=%d", errUploadOffset, cur, offset)
	}
	if sess.Size >= 0 && offset > sess.Size {
		return cur, fmt.Errorf("%w: 已超过声明的文件大小 %d", driver.ErrLimit, sess.Size)
	}
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE, 0o644)
	if err != nil {
		return cur, fmt.Errorf("%w: 打开分片文件失败: %v", driver.ErrIO, err)
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return cur, fmt.Errorf("%w: %v", driver.ErrIO, err)
	}
	limit := m.chunkSize
	if sess.Size >= 0 && sess.Size-offset < limit {
		limit = sess.Size - offset
	}
	written, copyErr := io.Copy(f, io.LimitReader(r, limit+1))
	if written > limit {
		// 多写了 1 字节：回滚到本次 offset，保持 received 一致。
		_ = f.Truncate(offset)
		return offset, fmt.Errorf("%w: 分片超过 %d 字节", driver.ErrLimit, limit)
	}
	if copyErr != nil {
		return offset + written, fmt.Errorf("%w: %w", driver.ErrIO, copyErr)
	}
	return offset + written, nil
}

// Finish 把分片原子落位成目标文件，并清掉暂存。
func (m *UploadManager) Finish(ctx context.Context, d driver.Driver, id string) (*model.Entry, error) {
	if !uploadIDPattern.MatchString(id) {
		return nil, fmt.Errorf("%w: %s", errUploadNotFound, id)
	}
	lock := m.lockFor(id)
	lock.Lock()
	defer lock.Unlock()

	sess, err := m.load(id)
	if err != nil {
		return nil, err
	}
	received, err := m.Received(id)
	if err != nil {
		return nil, err
	}
	if received != sess.Size {
		return nil, fmt.Errorf("%w: 分片未传完（%d/%d）", driver.ErrInvalid, received, sess.Size)
	}
	if !sess.Overwrite {
		if _, serr := d.Stat(ctx, sess.Target); serr == nil {
			return nil, fmt.Errorf("%w: %s", driver.ErrExist, sess.Target)
		} else if !errors.Is(serr, driver.ErrNotFound) {
			return nil, serr
		}
	}
	f, err := os.Open(m.partPath(id))
	if err != nil {
		return nil, fmt.Errorf("%w: 打开分片失败: %v", driver.ErrIO, err)
	}
	createErr := d.Create(ctx, sess.Target, f, sess.Size)
	f.Close()
	if createErr != nil {
		return nil, createErr
	}
	_ = os.Remove(m.partPath(id))
	_ = os.Remove(m.metaPath(id))
	m.releaseLock(id)

	if sess.Mtime != "" {
		if ts, perr := time.Parse(time.RFC3339, sess.Mtime); perr == nil {
			if setter, ok := d.(driver.MtimeSetter); ok {
				_ = setter.Chtimes(ctx, sess.Target, ts)
			}
		}
	}
	entry, err := d.Stat(ctx, sess.Target)
	if err != nil {
		return nil, err
	}
	return entry, nil
}

// Cancel 删除会话与分片。
func (m *UploadManager) Cancel(id string) error {
	if !uploadIDPattern.MatchString(id) {
		return fmt.Errorf("%w: %s", errUploadNotFound, id)
	}
	lock := m.lockFor(id)
	lock.Lock()
	defer lock.Unlock()
	_, lerr := m.load(id)
	if lerr != nil {
		return lerr
	}
	_ = os.Remove(m.partPath(id))
	_ = os.Remove(m.metaPath(id))
	m.releaseLock(id)
	return nil
}

// CleanupOlderThan 清理超过 maxAge 的孤儿分片（启动与每小时各一次）。
func (m *UploadManager) CleanupOlderThan(maxAge time.Duration) (int, error) {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("upload: 读取暂存目录失败: %w", err)
	}
	cutoff := m.now().Add(-maxAge)
	removed := 0
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !strings.HasSuffix(name, ".part") && !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".tmp") {
			continue
		}
		info, ierr := de.Info()
		if ierr != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			if os.Remove(filepath.Join(m.dir, name)) == nil {
				removed++
			}
		}
	}
	return removed, nil
}

// handleUploadBegin 实现 POST /api/upload/begin。
func (s *Server) handleUploadBegin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Path      string `json:"path"`
		Name      string `json:"name"`
		Size      int64  `json:"size"`
		Mtime     string `json:"mtime"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	dir, err := pathutil.CleanDir(body.Path)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	if err := pathutil.ValidateName(body.Name); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if body.Size < 0 {
		writeError(w, codeInvalid, "size 不能为负", http.StatusBadRequest)
		return
	}
	if body.Size > s.cfg.Limits.MaxFileBytes {
		writeError(w, codeLimit, "单文件超过上限", http.StatusRequestEntityTooLarge)
		return
	}
	if body.Mtime != "" {
		if _, perr := time.Parse(time.RFC3339, body.Mtime); perr != nil {
			writeError(w, codeInvalid, "mtime 必须是 RFC3339", http.StatusBadRequest)
			return
		}
	}
	target, err := pathutil.Join(dir, body.Name)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	ctx := r.Context()
	if err := rejectInternalWrite(target); err != nil {
		s.writeErr(w, r, err)
		return
	}
	// 目标目录必须已存在且是目录（S3 没有真实目录，不检查就会写出「幽灵路径」）。
	if dir != "/" {
		parent, serr := s.drv.Stat(ctx, dir)
		if serr != nil {
			s.writeErr(w, r, serr)
			return
		}
		if !parent.IsDir {
			writeError(w, codeInvalid, "path 必须是目录", http.StatusBadRequest)
			return
		}
	}
	if existing, serr := s.drv.Stat(ctx, target); serr == nil {
		if existing.IsDir {
			writeError(w, codeExist, "同名目录已存在", http.StatusConflict)
			return
		}
		if !body.Overwrite {
			writeError(w, codeExist, "目标已存在："+body.Name, http.StatusConflict)
			return
		}
	} else if !errors.Is(serr, driver.ErrNotFound) {
		s.writeErr(w, r, serr)
		return
	}
	id, err := NewUploadID()
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	sess := uploadSession{
		ID:        id,
		Target:    target,
		Size:      body.Size,
		Mtime:     body.Mtime,
		Overwrite: body.Overwrite,
		Created:   model.FormatTime(s.now()),
	}
	if err := s.uploads.Begin(sess); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"uploadId":  id,
		"chunkSize": s.uploads.ChunkSize(),
		"received":  0,
	})
}

// handleUploadPart 实现 PUT /api/upload/part。
func (s *Server) handleUploadPart(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id := strings.TrimSpace(q.Get("uploadId"))
	if id == "" {
		writeError(w, codeInvalid, "缺少 uploadId", http.StatusBadRequest)
		return
	}
	offset, err := parseUintQuery(r, "offset", -1, 1<<62)
	if err != nil || offset < 0 {
		writeError(w, codeInvalid, "offset 非法", http.StatusBadRequest)
		return
	}
	if r.ContentLength > s.uploads.ChunkSize() {
		writeError(w, codeLimit, "单个分片不能超过 8 MiB", http.StatusRequestEntityTooLarge)
		return
	}
	body := http.MaxBytesReader(w, r.Body, s.uploads.ChunkSize())
	received, aerr := s.uploads.Append(r.Context(), id, offset, body)
	if aerr != nil {
		var mbe *http.MaxBytesError
		if errors.As(aerr, &mbe) {
			writeError(w, codeLimit, "单个分片不能超过 8 MiB", http.StatusRequestEntityTooLarge)
			return
		}
		s.writeErr(w, r, aerr)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"uploadId": id, "received": received})
}

// handleUploadStatus 实现 GET /api/upload/status（续传入口）。
func (s *Server) handleUploadStatus(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("uploadId"))
	if id == "" {
		writeError(w, codeInvalid, "缺少 uploadId", http.StatusBadRequest)
		return
	}
	received, size, err := s.uploads.Status(id)
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"uploadId": id,
		"received": received,
		"size":     size,
	})
}

// handleUploadFinish 实现 POST /api/upload/finish。
func (s *Server) handleUploadFinish(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UploadID string `json:"uploadId"`
	}
	if err := decodeJSONBody(w, r, &body); err != nil {
		s.writeErr(w, r, err)
		return
	}
	if strings.TrimSpace(body.UploadID) == "" {
		writeError(w, codeInvalid, "缺少 uploadId", http.StatusBadRequest)
		return
	}
	entry, err := s.uploads.Finish(r.Context(), s.drv, strings.TrimSpace(body.UploadID))
	if err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "entry": entry})
}

// handleUploadCancel 实现 DELETE /api/upload。
func (s *Server) handleUploadCancel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.URL.Query().Get("uploadId"))
	if id == "" {
		writeError(w, codeInvalid, "缺少 uploadId", http.StatusBadRequest)
		return
	}
	if err := s.uploads.Cancel(id); err != nil {
		s.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
