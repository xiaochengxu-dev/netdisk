package share

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func newStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	var warnings []string
	s, err := Open(dir, func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = warnings })
	return s, dir
}

func sampleShare(token string) *Share {
	return &Share{Token: token, Path: "/docs/报告.pdf", Name: "报告.pdf", IsDir: false, Size: 1283402}
}

func TestNewTokenAndPassword(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		tok, err := NewToken()
		if err != nil {
			t.Fatalf("NewToken: %v", err)
		}
		if len(tok) != 32 {
			t.Fatalf("token 长度=%d want=32", len(tok))
		}
		for _, r := range tok {
			if !(r == '-' || r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')) {
				t.Fatalf("token 含非 URL 安全字符: %q", tok)
			}
		}
		if seen[tok] {
			t.Fatalf("token 重复: %s", tok)
		}
		seen[tok] = true
	}

	salt, hash, err := HashPassword("abcd")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if salt == "" || hash == "" || len(hash) != 64 {
		t.Fatalf("salt/hash 形态不对: %q %q", salt, hash)
	}
	if strings.Contains(hash, "abcd") {
		t.Fatalf("哈希里不应出现明文")
	}
	if !VerifyPassword(salt, hash, "abcd") {
		t.Fatalf("正确密码应通过")
	}
	if VerifyPassword(salt, hash, "abce") || VerifyPassword("bad-salt", hash, "abcd") || VerifyPassword(salt, hash, "") {
		t.Fatalf("错误密码/坏盐不应通过")
	}
	// 相同密码两次哈希的盐不同 → 结果不同
	_, hash2, _ := HashPassword("abcd")
	if hash == hash2 {
		t.Fatalf("不同盐应产生不同哈希")
	}
	// 常量时间比较用的 HMAC 一致性
	if CookieValue("k", "tok") != CookieValue("k", "tok") || CookieValue("k", "tok") == CookieValue("k2", "tok") {
		t.Fatalf("CookieValue 不稳定")
	}
}

func TestStoreCreateGetListRevoke(t *testing.T) {
	s, dir := newStore(t)
	sh := sampleShare("tok-aaaaaaaa")
	if err := s.Create(sh); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if sh.CreatedAt == "" {
		t.Fatalf("Create 应填 createdAt")
	}
	got, ok := s.Get(sh.Token)
	if !ok || got.Path != sh.Path || got.Size != sh.Size {
		t.Fatalf("Get=%+v ok=%v", got, ok)
	}
	// 副本语义：改返回值不影响存储
	got.Path = "/hacked"
	if again, _ := s.Get(sh.Token); again.Path != sh.Path {
		t.Fatalf("Get 必须返回副本")
	}
	if list := s.List(); len(list) != 1 {
		t.Fatalf("List=%d", len(list))
	}
	// 持久化：重开可见
	s2, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if _, ok := s2.Get(sh.Token); !ok {
		t.Fatalf("重开后记录丢失")
	}

	if err := s.Revoke(sh.Token); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if got, _ := s.Get(sh.Token); !got.Revoked {
		t.Fatalf("Revoke 未生效")
	}
	if err := s.Revoke(sh.Token); err != nil {
		t.Fatalf("重复 Revoke 应幂等: %v", err)
	}
	if s.ActiveCount() != 0 {
		t.Fatalf("撤销后 active=%d", s.ActiveCount())
	}
	if err := s.Revoke("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("撤销不存在应 ErrNotFound，得到 %v", err)
	}
	// 重开后撤销状态保留
	s3, _ := Open(dir, nil)
	if got, ok := s3.Get(sh.Token); !ok || !got.Revoked {
		t.Fatalf("撤销状态未持久化")
	}
}

func TestStoreExpiry(t *testing.T) {
	perm := &Share{Token: "t-perm"}
	if perm.Expired(time.Now()) {
		t.Fatalf("空 expiresAt 应视为永久")
	}
	future := &Share{Token: "t-future", ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	if future.Expired(time.Now()) {
		t.Fatalf("未来时间不应过期")
	}
	past := &Share{Token: "t-past", ExpiresAt: time.Now().Add(-time.Second).UTC().Format(time.RFC3339)}
	if !past.Expired(time.Now()) {
		t.Fatalf("过去时间应过期")
	}
	bad := &Share{Token: "t-bad", ExpiresAt: "not-a-time"}
	if bad.Expired(time.Now()) {
		t.Fatalf("坏时间按永久处理")
	}
}

func TestStoreLimit(t *testing.T) {
	s, _ := newStore(t)
	for i := 0; i < MaxActive; i++ {
		tok := fmt.Sprintf("tok-limit-%04d", i)
		if err := s.Create(sampleShare(tok)); err != nil {
			t.Fatalf("第 %d 条创建失败: %v", i, err)
		}
	}
	if err := s.Create(sampleShare("tok-over")); !errors.Is(err, ErrLimit) {
		t.Fatalf("超限应 ErrLimit，得到 %v", err)
	}
	// 撤销一条后可以再建（撤销条目不计入上限）
	if err := s.Revoke("tok-limit-0000"); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(sampleShare("tok-after-revoke")); err != nil {
		t.Fatalf("撤销后应可再建: %v", err)
	}
}

func TestStoreCorruptRecovery(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shares.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	s, err := Open(dir, func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	})
	if err != nil {
		t.Fatalf("损坏文件不应让 Open 失败: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatalf("损坏文件应打 WARN")
	}
	if list := s.List(); len(list) != 0 {
		t.Fatalf("坏文件应以空表启动: %d", len(list))
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "shares.json.bad-*"))
	if len(matches) != 1 {
		t.Fatalf("应备份为 shares.json.bad-<ts>，实际 %v", matches)
	}
	if data, _ := os.ReadFile(matches[0]); string(data) != "{not json" {
		t.Fatalf("备份内容不对")
	}
	// 版本不认识也按损坏处理
	os.Remove(filepath.Join(dir, "shares.json"))
	os.WriteFile(filepath.Join(dir, "shares.json"), []byte(`{"version":99,"shares":[]}`), 0o600)
	if _, err := Open(dir, nil); err != nil {
		t.Fatalf("未知版本不应报错: %v", err)
	}
}

func TestStoreConcurrentCreates(t *testing.T) {
	s, dir := newStore(t)
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tok, err := NewToken()
			if err != nil {
				errs <- err
				return
			}
			if err := s.Create(sampleShare(tok)); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("并发创建失败: %v", err)
	}
	if got := len(s.List()); got != n {
		t.Fatalf("内存里 %d 条，期望 %d", got, n)
	}
	// 落盘也必须完整（原子写，不丢条目）
	raw, err := os.ReadFile(filepath.Join(dir, "shares.json"))
	if err != nil {
		t.Fatalf("读 shares.json: %v", err)
	}
	var ff fileFormat
	if err := json.Unmarshal(raw, &ff); err != nil {
		t.Fatalf("shares.json 不是合法 JSON: %v", err)
	}
	if len(ff.Shares) != n {
		t.Fatalf("文件里 %d 条，期望 %d", len(ff.Shares), n)
	}
	// 权限（Linux 上应是 0600；Windows 的权限位是模拟的，跳过）
	if runtime.GOOS != "windows" {
		if fi, err := os.Stat(filepath.Join(dir, "shares.json")); err == nil && fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("shares.json 权限过宽: %v", fi.Mode().Perm())
		}
	}
}

func TestStoreUpdate(t *testing.T) {
	s, _ := newStore(t)
	if err := s.Create(sampleShare("tok-upd")); err != nil {
		t.Fatal(err)
	}
	if err := s.Update("tok-upd", func(sh *Share) error {
		sh.ExpiresAt = "2020-01-01T00:00:00Z"
		return nil
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, _ := s.Get("tok-upd")
	if got.ExpiresAt != "2020-01-01T00:00:00Z" {
		t.Fatalf("Update 未生效: %+v", got)
	}
	if err := s.Update("nope", func(*Share) error { return nil }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Update 不存在应 ErrNotFound，得到 %v", err)
	}
}

// TestStoreListSince 覆盖 GET /api/share 的 90 天窗口语义（按 UpdatedAt 优先）。
func TestStoreListSince(t *testing.T) {
	s, _ := newStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	mk := func(token, created, updated string) {
		t.Helper()
		if err := s.Create(&Share{Token: token, CreatedAt: created, UpdatedAt: updated}); err != nil {
			t.Fatalf("create %s: %v", token, err)
		}
	}
	mk("old-created", ts(-100*24*time.Hour), ts(-100*24*time.Hour))
	mk("recent-created", ts(-40*24*time.Hour), ts(-40*24*time.Hour))
	mk("old-but-updated", ts(-100*24*time.Hour), ts(-1*24*time.Hour))

	list := s.ListSince(now.Add(-90 * 24 * time.Hour))
	got := map[string]bool{}
	for _, sh := range list {
		got[sh.Token] = true
	}
	if got["old-created"] {
		t.Fatalf("100 天前创建且未更新不应出现在列表: %v", got)
	}
	if !got["recent-created"] || !got["old-but-updated"] {
		t.Fatalf("最近创建/最近更新应出现: %v", got)
	}
}

// TestStorePrune 覆盖 30 天清理：撤销/过期且超期才删，其余保留。
func TestStorePrune(t *testing.T) {
	s, dir := newStore(t)
	now := time.Now().UTC().Truncate(time.Second)
	ts := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	mk := func(token string, revoked bool, created, updated, expires string) {
		t.Helper()
		if err := s.Create(&Share{Token: token, CreatedAt: created, UpdatedAt: updated, ExpiresAt: expires, Revoked: revoked}); err != nil {
			t.Fatalf("create %s: %v", token, err)
		}
	}
	mk("revoked-old", true, ts(-40*24*time.Hour), ts(-40*24*time.Hour), "")
	mk("expired-old", false, ts(-40*24*time.Hour), ts(-40*24*time.Hour), ts(-35*24*time.Hour))
	mk("revoked-recent", true, ts(-10*24*time.Hour), ts(-10*24*time.Hour), "")
	mk("expired-recent", false, ts(-10*24*time.Hour), ts(-10*24*time.Hour), ts(-2*24*time.Hour))
	mk("active-old", false, ts(-40*24*time.Hour), ts(-40*24*time.Hour), "")
	mk("permanent", false, ts(-400*24*time.Hour), ts(-400*24*time.Hour), "")

	if removed := s.Prune(now, 30*24*time.Hour); removed != 2 {
		t.Fatalf("Prune removed=%d want=2", removed)
	}
	for _, tok := range []string{"revoked-old", "expired-old"} {
		if _, ok := s.Get(tok); ok {
			t.Fatalf("%s 应被清理", tok)
		}
	}
	for _, tok := range []string{"revoked-recent", "expired-recent", "active-old", "permanent"} {
		if _, ok := s.Get(tok); !ok {
			t.Fatalf("%s 不应被清理", tok)
		}
	}
	// 落盘：重开后仍只有 4 条
	s2, err := Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(s2.List()) != 4 {
		t.Fatalf("重开后记录数=%d want=4", len(s2.List()))
	}
	// 幂等：再跑一次不删任何东西
	if removed := s.Prune(now, 30*24*time.Hour); removed != 0 {
		t.Fatalf("第二次 Prune removed=%d want=0", removed)
	}
}
