package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 插件形态（-data 给数据根、不给 -state）：状态目录必须跟着数据根走，
// 不能再落到 Default() 推导出的 `<home>/xdrive/state`（那样所有 App/实例共用一份状态）。
func TestPluginStateDirFollowsDataDir(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "apps", "app1", "data", "xdrive")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadOrBootstrap("", data, "")
	if err != nil {
		t.Fatalf("LoadOrBootstrap 失败：%v", err)
	}
	want := filepath.Join(filepath.Dir(data), "state")
	if cfg.State.Dir != want {
		t.Fatalf("状态目录 = %q，期望 %q（必须跟着 -data 走）", cfg.State.Dir, want)
	}
	if !strings.HasPrefix(cfg.State.Dir, root) {
		t.Fatalf("状态目录跑出了临时根：%q", cfg.State.Dir)
	}
	if _, err := os.Stat(filepath.Join(want, "session_secret")); err != nil {
		t.Fatalf("会话密钥应落在新状态目录：%v", err)
	}
}

// 显式给 -state 时以它为准。
func TestExplicitStateDirWins(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	state := filepath.Join(root, "explicit-state")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadOrBootstrap("", data, state)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.State.Dir != state {
		t.Fatalf("显式 -state 被覆盖了：%q", cfg.State.Dir)
	}
}

// 迁移：旧目录里的文件搬到新目录；新目录已有的不覆盖。
func TestMigrateStateFiles(t *testing.T) {
	from := filepath.Join(t.TempDir(), "old")
	to := filepath.Join(t.TempDir(), "new")
	if err := os.MkdirAll(from, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(to, 0o700); err != nil {
		t.Fatal(err)
	}
	// 旧目录：三个文件都在
	for _, n := range []string{sessionSecretFile, passwordStateFile, sharesStateFile} {
		if err := os.WriteFile(filepath.Join(from, n), []byte("old-"+n), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// 新目录：auth.json 已存在（不应被旧值覆盖）
	if err := os.WriteFile(filepath.Join(to, passwordStateFile), []byte("keep-me"), 0o600); err != nil {
		t.Fatal(err)
	}

	migrateStateFiles(from, to)

	if b, _ := os.ReadFile(filepath.Join(to, sessionSecretFile)); string(b) != "old-"+sessionSecretFile {
		t.Fatalf("session_secret 没搬过来：%q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(to, passwordStateFile)); string(b) != "keep-me" {
		t.Fatalf("已有的 auth.json 被覆盖了：%q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(to, sharesStateFile)); string(b) != "old-"+sharesStateFile {
		t.Fatalf("shares.json 没搬过来：%q", b)
	}
}

// 旧目录不存在 → 静默跳过，不报错。
func TestMigrateStateFilesMissingSourceIsQuiet(t *testing.T) {
	to := filepath.Join(t.TempDir(), "new")
	migrateStateFiles(filepath.Join(t.TempDir(), "nope"), to)
	if _, err := os.Stat(to); !os.IsNotExist(err) {
		t.Fatalf("源不存在时不该创建目标目录：%v", err)
	}
}
