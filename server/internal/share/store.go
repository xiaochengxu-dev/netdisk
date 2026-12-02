// Package share 是只读分享链接的持久化层（v1）。
//
// 落点：<state.dir>/shares.json（0600），进程内 mutex 串行化所有写操作，
// 每次变更「临时文件 + rename」原子替换，进程崩溃不会留下半截 JSON。
//
// 文件损坏时不让服务起不来：备份成 shares.json.bad-<ts>，WARN 后以空表启动。
// 本包只做存储与密码哈希；HTTP 语义（鉴权/限速/HTML）在 internal/api。
package share

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"xdrive/internal/model"
)

// MaxActive 是单账号同时有效的分享上限（契约：500，超过 ELIMIT）。
// 撤销（revoked）的条目不计入，避免长期运行后无法再建分享。
const MaxActive = 500

// maxTokenBytes 是 token 的随机字节数（24 字节 → 32 字符 base64url）。
const maxTokenBytes = 24

// saltBytes 是密码盐长度。
const saltBytes = 16

var (
	// ErrNotFound 表示 token 不存在。
	ErrNotFound = errors.New("分享不存在")
	// ErrExist 表示 token 冲突（概率极低）。
	ErrExist = errors.New("分享已存在")
	// ErrLimit 表示分享数量达到上限。
	ErrLimit = errors.New("分享数量已达上限")
	// ErrInvalid 表示参数非法。
	ErrInvalid = errors.New("分享参数非法")
)

// Share 是一条分享记录（shares.json 的元素，也是 API 的数据源）。
type Share struct {
	Token     string `json:"token"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	IsDir     bool   `json:"isDir"`
	Size      int64  `json:"size"`
	CreatedAt string `json:"createdAt"`
	// UpdatedAt 记录最后一次修改/撤销时间（v2 的 30 天清理与 90 天列表窗口用）。
	UpdatedAt string `json:"updatedAt,omitempty"`
	// ExpiresAt 为空表示永久有效；过期后记录仍保留（列表可见，公开访问 410）。
	ExpiresAt string `json:"expiresAt,omitempty"`
	// PassSalt/PassHash 只存 sha256(salt||password)，永不回包、永不落日志。
	PassSalt string `json:"passSalt,omitempty"`
	PassHash string `json:"passHash,omitempty"`
	Revoked  bool   `json:"revoked"`
}

// HasPassword 判断是否加密分享。
func (s *Share) HasPassword() bool { return s.PassHash != "" }

// Expired 判断是否已过期（now >= expiresAt）。
func (s *Share) Expired(now time.Time) bool {
	if strings.TrimSpace(s.ExpiresAt) == "" {
		return false
	}
	t, err := time.Parse(time.RFC3339, s.ExpiresAt)
	if err != nil {
		return false // 坏时间按永久处理，绝不因为时间字段让分享意外可用/不可用
	}
	return !now.Before(t)
}

// ExpiresText 返回给 JSON 的 expiresAt（null 由调用方处理空串）。
func (s *Share) ExpiresText() string { return s.ExpiresAt }

// LastTouched 返回最后活动时间（UpdatedAt 优先，其次 CreatedAt）。
func (s *Share) LastTouched() time.Time {
	if t := parseShareTime(s.UpdatedAt); !t.IsZero() {
		return t
	}
	return parseShareTime(s.CreatedAt)
}

func parseShareTime(v string) time.Time {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t
	}
	return time.Time{}
}

// Token8 返回日志里允许出现的 token 前缀。
func Token8(token string) string {
	if len(token) > 8 {
		return token[:8]
	}
	return token
}

// NewToken 生成 24 字节随机 token（base64url，32 字符，URL 安全）。
func NewToken() (string, error) {
	buf := make([]byte, maxTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("share: 生成 token 失败: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// HashPassword 生成盐与 sha256(salt||password) 的 hex。
func HashPassword(password string) (salt, hash string, err error) {
	buf := make([]byte, saltBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("share: 生成盐失败: %v", err)
	}
	salt = base64.RawURLEncoding.EncodeToString(buf)
	return salt, hashWithSalt(buf, password), nil
}

// VerifyPassword 常量时间比対密码。
func VerifyPassword(saltB64, wantHash, password string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(saltB64)
	if err != nil {
		return false
	}
	got := hashWithSalt(raw, password)
	return subtle.ConstantTimeCompare([]byte(got), []byte(wantHash)) == 1
}

func hashWithSalt(salt []byte, password string) string {
	h := sha256.New()
	h.Write(salt)
	h.Write([]byte(password))
	return hex.EncodeToString(h.Sum(nil))
}

// CookieValue 返回解锁 Cookie 的 HMAC 值（secret 只在调用方，本函数用于文档/测试一致性）。
// 实际签名在 auth.Manager 里（复用会话密钥）。
func CookieValue(secret, token string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte("share-unlock:" + token))
	return hex.EncodeToString(m.Sum(nil))
}

// 存储文件格式。
type fileFormat struct {
	Version int      `json:"version"`
	Shares  []*Share `json:"shares"`
}

// Store 是分享记录的进程内存储 + JSON 文件。
type Store struct {
	dir  string
	file string

	mu     sync.Mutex
	shares map[string]*Share
	now    func() time.Time
	warn   func(format string, args ...any)
}

// Open 打开（或初始化）状态目录。dir 为空时报错；不存在则 0700 创建。
// warn 用于「损坏文件已备份、以空表启动」这类告警（可为 nil）。
func Open(dir string, warn func(format string, args ...any)) (*Store, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("share: state.dir 为空")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("share: 解析 state.dir 失败: %v", err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("share: 创建 state.dir 失败: %v", err)
	}
	_ = os.Chmod(abs, 0o700) // Windows 上是 no-op；Linux 上保证 0700
	s := &Store{
		dir:    abs,
		file:   filepath.Join(abs, "shares.json"),
		shares: make(map[string]*Share),
		now:    time.Now,
		warn:   warn,
	}
	if err := s.loadLocked(); err != nil {
		return nil, err
	}
	return s, nil
}

// Dir 返回状态目录（测试/日志用）。
func (s *Store) Dir() string { return s.dir }

func (s *Store) loadLocked() error {
	data, err := os.ReadFile(s.file)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("share: 读取 shares.json 失败: %v", err)
	}
	var ff fileFormat
	unmarshalErr := json.Unmarshal(data, &ff)
	if unmarshalErr != nil || ff.Version != 1 {
		// 损坏/未知版本：备份后以空表启动，绝不让服务起不来。
		backup := s.file + ".bad-" + time.Now().UTC().Format("20060102T150405Z")
		renameErr := os.Rename(s.file, backup)
		if s.warn != nil {
			if renameErr != nil {
				s.warn("WARN share-state 损坏且备份失败（%v），已重置: %v", renameErr, unmarshalErr)
			} else {
				s.warn("WARN share-state 损坏，已备份为 %s，以空表启动: %v", backup, unmarshalErr)
			}
		}
		return nil
	}
	for _, sh := range ff.Shares {
		if sh == nil || strings.TrimSpace(sh.Token) == "" {
			continue
		}
		s.shares[sh.Token] = sh
	}
	return nil
}

// persistLocked 原子写 shares.json（同目录临时文件 + rename），权限 0600。
func (s *Store) persistLocked() error {
	list := make([]*Share, 0, len(s.shares))
	for _, sh := range s.shares {
		list = append(list, sh)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt < list[j].CreatedAt })
	data, err := json.MarshalIndent(fileFormat{Version: 1, Shares: list}, "", "  ")
	if err != nil {
		return fmt.Errorf("share: 序列化失败: %v", err)
	}
	tmp, err := os.CreateTemp(s.dir, "shares.json.tmp-*")
	if err != nil {
		return fmt.Errorf("share: 创建临时文件失败: %v", err)
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("share: 设置权限失败: %v", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("share: 写入失败: %v", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("share: 落盘失败: %v", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("share: 关闭失败: %v", err)
	}
	if err := os.Rename(tmpName, s.file); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("share: 替换 shares.json 失败: %v", err)
	}
	return nil
}

// Create 写入一条分享（createdAt 为空时用当前时间）。
func (s *Store) Create(sh *Share) error {
	if sh == nil || strings.TrimSpace(sh.Token) == "" {
		return ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	active := 0
	for _, x := range s.shares {
		if !x.Revoked {
			active++
		}
	}
	if active >= MaxActive {
		return fmt.Errorf("%w: 最多 %d 个有效分享", ErrLimit, MaxActive)
	}
	if _, ok := s.shares[sh.Token]; ok {
		return ErrExist
	}
	if sh.CreatedAt == "" {
		sh.CreatedAt = model.FormatTime(s.now())
	}
	if sh.UpdatedAt == "" {
		sh.UpdatedAt = sh.CreatedAt
	}
	s.shares[sh.Token] = sh
	if err := s.persistLocked(); err != nil {
		delete(s.shares, sh.Token)
		return err
	}
	return nil
}

// Get 返回副本（调用方修改不影响存储）。
func (s *Store) Get(token string) (*Share, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.shares[token]
	if !ok {
		return nil, false
	}
	cp := *cur
	return &cp, true
}

// List 返回全部分享副本（含已过期/已撤销），按创建时间倒序。
func (s *Store) List() []*Share {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Share, 0, len(s.shares))
	for _, sh := range s.shares {
		cp := *sh
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

// Revoke 标记撤销（保留记录，公开访问变 404）。幂等。
func (s *Store) Revoke(token string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.shares[token]
	if !ok {
		return ErrNotFound
	}
	if cur.Revoked {
		return nil
	}
	cp := *cur
	cp.Revoked = true
	cp.UpdatedAt = model.FormatTime(s.now())
	s.shares[token] = &cp
	if err := s.persistLocked(); err != nil {
		s.shares[token] = cur
		return err
	}
	return nil
}

// Update 事务式修改一条记录（测试/未来扩展用，例如改有效期）。
func (s *Store) Update(token string, mutate func(*Share) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.shares[token]
	if !ok {
		return ErrNotFound
	}
	cp := *cur
	if err := mutate(&cp); err != nil {
		return err
	}
	s.shares[token] = &cp
	if err := s.persistLocked(); err != nil {
		s.shares[token] = cur
		return err
	}
	return nil
}

// ActiveCount 返回未撤销的分享数（上限判定用）。
func (s *Store) ActiveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, sh := range s.shares {
		if !sh.Revoked {
			n++
		}
	}
	return n
}

// ListSince 返回最近活动时间（UpdatedAt/CreatedAt）不早于 cutoff 的记录副本，
// 按创建时间倒序。v2 的 GET /api/share 用 90 天窗口，避免列表无限长。
func (s *Store) ListSince(cutoff time.Time) []*Share {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Share, 0, len(s.shares))
	for _, sh := range s.shares {
		if !sh.LastTouched().IsZero() && sh.LastTouched().Before(cutoff) {
			continue
		}
		cp := *sh
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

// Prune 删除「已撤销或已过期，且对应时间早于 now-olderThan」的记录（v2 的 30 天清理）。
//
// 撤销记录用 UpdatedAt（缺失回退 CreatedAt）判定；过期记录用 ExpiresAt 判定。
// 没有任何时间信息的记录不删（宁可保留也不误删）。返回删除条数。
func (s *Store) Prune(now time.Time, olderThan time.Duration) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := now.Add(-olderThan)
	removed := make(map[string]*Share)
	for tok, sh := range s.shares {
		if !sh.Revoked && !sh.Expired(now) {
			continue
		}
		var ts time.Time
		if sh.Revoked {
			ts = sh.LastTouched()
		} else {
			ts = parseShareTime(sh.ExpiresAt)
		}
		if ts.IsZero() || !ts.Before(cutoff) {
			continue
		}
		removed[tok] = sh
		delete(s.shares, tok)
	}
	if len(removed) == 0 {
		return 0
	}
	if err := s.persistLocked(); err != nil {
		// 落盘失败就回滚，避免「内存删了、文件还在」的不一致。
		for tok, sh := range removed {
			s.shares[tok] = sh
		}
		if s.warn != nil {
			s.warn("WARN share-prune 持久化失败，已回滚: %v", err)
		}
		return 0
	}
	return len(removed)
}
