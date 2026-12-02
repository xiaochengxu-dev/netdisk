// Package localcache 是 xdrive-locald 的本机缓存实现（契约：docs/LOCALCACHE.md）。
//
// 只做三件事：把网盘路径映射成缓存键、把字节与元数据原子落盘、按 LRU 控制总容量。
// 本包不出网、不持有凭据；path 只参与算键，永远不拼进本地路径，因此 `..` 之类
// 的穿越串最多导致 EINVAL，不会触碰缓存目录以外的任何文件。
//
// 落盘布局（-data 指向的目录，0700）：
//
//	<sha256(path)>.bin    原始字节
//	<sha256(path)>.json   元数据 {path,size,mtime,etag,createdAt,lastUsed}（0600）
//
// 并发：一把 sync.Mutex 串行化索引与元数据；PUT 走「临时文件 + rename」，半截文件
// 不会命中。读路径先 open 再放锁，淘汰时删文件不会卡住正在下发的响应（Go 在
// Windows 上也以 FILE_SHARE_DELETE 打开文件，rename/unlink 语义一致）。
package localcache

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// MaxPathBytes 是网盘路径的字节上限（契约：超过 1024 字节拒绝）。
	MaxPathBytes = 1024

	binSuffix  = ".bin"
	metaSuffix = ".json"
	tmpSuffix  = ".tmp"
)

var (
	// ErrNotFound 表示缓存未命中。
	ErrNotFound = errors.New("缓存未命中")
	// ErrInvalid 表示路径非法（不以 / 开头、含 ..、含 NUL、超长等）。
	ErrInvalid = errors.New("网盘路径非法")
	// ErrTooLarge 表示单文件超过 -max-file，拒绝落盘。
	ErrTooLarge = errors.New("文件超过单文件缓存上限")
)

// meta 是 <key>.json 的内容，字段与契约一致（docs/LOCALCACHE.md §3）。
type meta struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Mtime     string `json:"mtime"`
	ETag      string `json:"etag"`
	CreatedAt string `json:"createdAt"`
	LastUsed  string `json:"lastUsed"`
}

// Entry 是一次命中的只读视图；HTTP 层用它填 Content-Length/ETag/Last-Modified。
type Entry struct {
	Path      string
	Size      int64
	Mtime     time.Time
	ETag      string
	CreatedAt time.Time
	LastUsed  time.Time
}

type entry struct {
	meta     meta
	mtime    time.Time
	created  time.Time
	lastUsed time.Time
	// seq 是进程内单调序号：lastUsed 只到 RFC3339 秒级，快速连续写入会撞时间戳，
	// 用 seq 兜底保证 LRU 顺序确定（不落盘，重启后按 lastUsed 排序即可）。
	seq uint64
}

func (e *entry) view() Entry {
	return Entry{
		Path:      e.meta.Path,
		Size:      e.meta.Size,
		Mtime:     e.mtime,
		ETag:      e.meta.ETag,
		CreatedAt: e.created,
		LastUsed:  e.lastUsed,
	}
}

// Stats 是 /status 的数据源。
type Stats struct {
	Entries  int    `json:"entries"`
	Bytes    int64  `json:"bytes"`
	MaxBytes int64  `json:"maxBytes"`
	Dir      string `json:"dir"`
}

// PutResult 是一次写入的结果（HTTP 直接回包）。
type PutResult struct {
	Bytes   int64
	Entries int
	Evicted int
}

// Store 是进程内唯一的缓存索引 + 磁盘目录。
type Store struct {
	dir          string
	maxBytes     int64
	maxFileBytes int64
	logf         func(format string, args ...any)

	mu      sync.Mutex
	entries map[string]*entry
	total   int64
	seq     uint64
	now     func() time.Time
}

// Open 打开（必要时创建）缓存目录：0700，启动时清掉 .tmp 残留、丢弃损坏的
// .json 条目（不影响其它条目），并在总量超限时做一次 LRU 淘汰。
//
// maxBytes 是缓存总字节上限，maxFileBytes 是单文件上限；logf 为 nil 时静默。
func Open(dir string, maxBytes, maxFileBytes int64, logf func(format string, args ...any)) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("缓存目录为空")
	}
	if maxBytes <= 0 {
		return nil, fmt.Errorf("maxBytes 必须为正数: %d", maxBytes)
	}
	if maxFileBytes <= 0 {
		return nil, fmt.Errorf("maxFileBytes 必须为正数: %d", maxFileBytes)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("解析缓存目录失败: %w", err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("创建缓存目录失败: %w", err)
	}
	// Windows 上 Chmod 基本是空操作；类 Unix 上保证 0700（已存在目录也要收紧）。
	_ = os.Chmod(abs, 0o700)

	s := &Store{
		dir:          abs,
		maxBytes:     maxBytes,
		maxFileBytes: maxFileBytes,
		logf:         func(string, ...any) {},
		entries:      make(map[string]*entry),
		now:          time.Now,
	}
	if logf != nil {
		s.logf = logf
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	if evicted := s.evictLocked(""); evicted > 0 {
		s.logf("cache: startup LRU evicted=%d entries=%d bytes=%d", evicted, len(s.entries), s.total)
	}
	return s, nil
}

// Dir 返回缓存目录的绝对路径。
func (s *Store) Dir() string { return s.dir }

// MaxFileBytes 返回单文件上限（HTTP 层用来提前 413）。
func (s *Store) MaxFileBytes() int64 { return s.maxFileBytes }

// Stats 返回当前条目数、总字节、上限与目录。
func (s *Store) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Entries: len(s.entries), Bytes: s.total, MaxBytes: s.maxBytes, Dir: s.dir}
}

// Put 把 r 的内容写进 path 的缓存条目。
//
// path 只用于算键；mtime 为原始文件的修改时间（零值用当前时间）。返回值里的
// Evicted 是本次因超 maxBytes 被淘汰的条数。超过 maxFileBytes 时返回 ErrTooLarge，
// 临时文件与缓存文件都不会留下。
func (s *Store) Put(path string, mtime time.Time, r io.Reader) (PutResult, error) {
	if err := validatePath(path); err != nil {
		return PutResult{}, err
	}
	key := Key(path)
	if mtime.IsZero() {
		mtime = s.now()
	}
	mtime = mtime.UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	binPath := filepath.Join(s.dir, key+binSuffix)
	tmpBin := binPath + tmpSuffix

	f, err := os.OpenFile(tmpBin, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return PutResult{}, fmt.Errorf("创建缓存临时文件失败: %w", err)
	}
	hasher := sha256.New()
	// 多读 1 字节用于判断超限（chunked body 事先不知道长度）；超限就整份丢弃。
	n, cerr := io.Copy(io.MultiWriter(f, hasher), io.LimitReader(r, s.maxFileBytes+1))
	if cerr == nil {
		cerr = f.Close()
	} else {
		_ = f.Close()
	}
	if cerr != nil {
		_ = os.Remove(tmpBin)
		return PutResult{}, fmt.Errorf("写缓存失败: %w", cerr)
	}
	if n > s.maxFileBytes {
		_ = os.Remove(tmpBin)
		return PutResult{}, ErrTooLarge
	}
	if err := os.Rename(tmpBin, binPath); err != nil {
		_ = os.Remove(tmpBin)
		return PutResult{}, fmt.Errorf("替换缓存文件失败: %w", err)
	}

	now := s.now().UTC()
	created := now
	old := s.entries[key]
	if old != nil {
		created = old.created
	}
	m := meta{
		Path:      path,
		Size:      n,
		Mtime:     mtime.Format(time.RFC3339),
		ETag:      hex.EncodeToString(hasher.Sum(nil)),
		CreatedAt: created.Format(time.RFC3339),
		LastUsed:  now.Format(time.RFC3339),
	}
	if err := s.writeMetaLocked(key, m); err != nil {
		// 元数据写不进去就别留无主 .bin：整条丢弃（旧条目也一并作废）。
		if old != nil {
			s.total -= old.meta.Size
			delete(s.entries, key)
		}
		_ = s.removeFilesLocked(key)
		return PutResult{}, err
	}

	if old != nil {
		s.total -= old.meta.Size
	}
	s.seq++
	e := &entry{meta: m, mtime: mtime, created: created, lastUsed: now, seq: s.seq}
	s.entries[key] = e
	s.total += n

	evicted := s.evictLocked(key)
	return PutResult{Bytes: n, Entries: len(s.entries), Evicted: evicted}, nil
}

// Get 返回命中的文件句柄与元数据视图；调用方负责关闭。
//
// 命中会刷新 lastUsed（并顺手落盘，保证重启后的 LRU 顺序仍然合理）。
// .bin 被外部删除时按未命中处理，并清掉该条的元数据。
func (s *Store) Get(path string) (*os.File, Entry, error) {
	if err := validatePath(path); err != nil {
		return nil, Entry{}, err
	}
	key := Key(path)

	s.mu.Lock()
	e, ok := s.entries[key]
	if !ok {
		s.mu.Unlock()
		return nil, Entry{}, ErrNotFound
	}
	f, err := os.Open(filepath.Join(s.dir, key+binSuffix))
	if err != nil {
		s.total -= e.meta.Size
		delete(s.entries, key)
		_ = s.removeFilesLocked(key)
		s.mu.Unlock()
		if errors.Is(err, os.ErrNotExist) {
			return nil, Entry{}, ErrNotFound
		}
		return nil, Entry{}, fmt.Errorf("打开缓存文件失败: %w", err)
	}
	now := s.now().UTC()
	e.lastUsed = now
	e.meta.LastUsed = now.Format(time.RFC3339)
	s.seq++
	e.seq = s.seq
	ent := e.view()
	metaErr := s.writeMetaLocked(key, e.meta)
	s.mu.Unlock()

	if metaErr != nil {
		s.logf("cache: update lastUsed key=%s err=%v", key, metaErr)
	}
	return f, ent, nil
}

// Delete 删除一条缓存；不存在也算成功。路径非法返回 ErrInvalid。
func (s *Store) Delete(path string) error {
	if err := validatePath(path); err != nil {
		return err
	}
	key := Key(path)

	s.mu.Lock()
	defer s.mu.Unlock()
	if e, ok := s.entries[key]; ok {
		s.total -= e.meta.Size
		delete(s.entries, key)
	}
	if err := s.removeFilesLocked(key); err != nil {
		s.logf("cache: delete key=%s err=%v", key, err)
	}
	return nil
}

// Purge 清空缓存：只删本包创建的 <64hex>.bin / <64hex>.json 及其 .tmp 残留，
// 目录里的其它文件一律不碰。删除失败的条目会重新进入索引（bytes 与实际一致）。
func (s *Store) Purge() (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	des, err := os.ReadDir(s.dir)
	if err != nil {
		return 0, fmt.Errorf("读取缓存目录失败: %w", err)
	}
	removed := 0
	for _, de := range des {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !isCacheFileName(name) {
			continue
		}
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.logf("cache: purge remove %s err=%v", name, err)
			continue
		}
		removed++
	}
	if err := s.loadLocked(); err != nil {
		return removed, err
	}
	return removed, nil
}

// loadLocked 重建索引：丢弃损坏 meta、清 .tmp 残留，并按 lastUsed 计算总量。
func (s *Store) loadLocked() error {
	s.entries = make(map[string]*entry)
	s.total = 0
	s.seq = 0

	des, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("读取缓存目录失败: %w", err)
	}
	for _, de := range des {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		// 进程被强杀留下的临时文件：只清自己命名规则的，别碰陌生文件。
		if strings.HasSuffix(name, tmpSuffix) && isCacheFileName(name) {
			_ = os.Remove(filepath.Join(s.dir, name))
			continue
		}
		if !strings.HasSuffix(name, metaSuffix) {
			continue
		}
		key := strings.TrimSuffix(name, metaSuffix)
		if !isKey(key) {
			continue
		}
		e, lerr := s.loadEntryLocked(key)
		if lerr != nil {
			s.logf("cache: drop damaged entry key=%s err=%v", key, lerr)
			_ = s.removeFilesLocked(key)
			continue
		}
		s.seq++
		e.seq = s.seq
		s.entries[key] = e
		s.total += e.meta.Size
	}
	return nil
}

func (s *Store) loadEntryLocked(key string) (*entry, error) {
	raw, err := os.ReadFile(filepath.Join(s.dir, key+metaSuffix))
	if err != nil {
		return nil, err
	}
	var m meta
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("meta JSON 解析失败: %w", err)
	}
	if err := validatePath(m.Path); err != nil {
		return nil, fmt.Errorf("meta.path 非法: %w", err)
	}
	if Key(m.Path) != key {
		return nil, errors.New("meta.path 与文件名不一致")
	}
	st, err := os.Stat(filepath.Join(s.dir, key+binSuffix))
	if err != nil {
		return nil, fmt.Errorf("数据文件缺失: %w", err)
	}
	if st.Size() != m.Size {
		return nil, fmt.Errorf("数据长度不一致: meta=%d disk=%d", m.Size, st.Size())
	}
	mtime, err := time.Parse(time.RFC3339, m.Mtime)
	if err != nil {
		return nil, fmt.Errorf("meta.mtime 非法: %w", err)
	}
	created, cerr := time.Parse(time.RFC3339, m.CreatedAt)
	if cerr != nil || created.IsZero() {
		created = mtime
	}
	lastUsed, lerr := time.Parse(time.RFC3339, m.LastUsed)
	if lerr != nil || lastUsed.IsZero() {
		lastUsed = mtime
	}
	return &entry{meta: m, mtime: mtime, created: created, lastUsed: lastUsed}, nil
}

// evictLocked 按 lastUsed 升序淘汰，直到总字节不超 maxBytes。
// keep 是刚写入的键（永不淘汰），返回淘汰条数。
func (s *Store) evictLocked(keep string) int {
	if s.total <= s.maxBytes {
		return 0
	}
	keys := make([]string, 0, len(s.entries))
	for k := range s.entries {
		if k == keep {
			continue
		}
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := s.entries[keys[i]], s.entries[keys[j]]
		if a.lastUsed.Equal(b.lastUsed) {
			return a.seq < b.seq
		}
		return a.lastUsed.Before(b.lastUsed)
	})

	evicted := 0
	for _, k := range keys {
		if s.total <= s.maxBytes {
			break
		}
		e := s.entries[k]
		if err := s.removeFilesLocked(k); err != nil {
			s.logf("cache: evict key=%s err=%v", k, err)
			continue
		}
		delete(s.entries, k)
		s.total -= e.meta.Size
		evicted++
	}
	return evicted
}

// writeMetaLocked 用「临时文件 + rename」原子写 <key>.json（0600）。
func (s *Store) writeMetaLocked(key string, m meta) error {
	raw, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("序列化 meta 失败: %w", err)
	}
	raw = append(raw, '\n')

	path := filepath.Join(s.dir, key+metaSuffix)
	tmp := path + tmpSuffix
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("写缓存元数据失败: %w", err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("写缓存元数据失败: %w", err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("写缓存元数据失败: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("替换缓存元数据失败: %w", err)
	}
	return nil
}

// removeFilesLocked 删掉一条缓存的全部文件（不存在不算错）。
func (s *Store) removeFilesLocked(key string) error {
	var firstErr error
	for _, name := range []string{key + binSuffix, key + metaSuffix, key + binSuffix + tmpSuffix, key + metaSuffix + tmpSuffix} {
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

// Key 返回网盘路径的缓存键（sha256 的 hex，64 字符）。
func Key(path string) string {
	sum := sha256.Sum256([]byte(path))
	return hex.EncodeToString(sum[:])
}

// validatePath 校验网盘路径：必须以 / 开头、≤1024 字节、无 NUL/控制字符/反斜杠、
// 无 `..` 段。path 只用于算键，所以校验的目的不是拼本地路径，而是让非法输入
// 无法拿到任何缓存条目（也避免一个键对应多个写法）。
func validatePath(p string) error {
	if p == "" {
		return fmt.Errorf("%w: 缺少 path 参数", ErrInvalid)
	}
	if len(p) > MaxPathBytes {
		return fmt.Errorf("%w: 路径超过 %d 字节", ErrInvalid, MaxPathBytes)
	}
	if p[0] != '/' {
		return fmt.Errorf("%w: 路径必须以 / 开头", ErrInvalid)
	}
	for i := 0; i < len(p); i++ {
		b := p[i]
		switch {
		case b == 0:
			return fmt.Errorf("%w: 路径含 NUL 字节", ErrInvalid)
		case b < 0x20 || b == 0x7f:
			return fmt.Errorf("%w: 路径含控制字符", ErrInvalid)
		case b == '\\':
			return fmt.Errorf("%w: 路径不能含反斜杠", ErrInvalid)
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return fmt.Errorf("%w: 路径不能含 .. 段", ErrInvalid)
		}
	}
	return nil
}

// isKey 判断是不是 64 位 hex（sha256）。
func isKey(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// isCacheFileName 判断名字是不是本包创建的缓存文件（含 .tmp 残留）。
func isCacheFileName(name string) bool {
	stem := name
	if strings.HasSuffix(stem, tmpSuffix) {
		stem = strings.TrimSuffix(stem, tmpSuffix)
	}
	switch {
	case strings.HasSuffix(stem, binSuffix):
		return isKey(strings.TrimSuffix(stem, binSuffix))
	case strings.HasSuffix(stem, metaSuffix):
		return isKey(strings.TrimSuffix(stem, metaSuffix))
	}
	return false
}
