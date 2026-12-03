package config

import (
	"path/filepath"
	"strings"
	"testing"
)

// 插件形态：没有 config.json 也能起；密钥自动生成并复用，密码由 setup 落盘。
func TestLoadOrBootstrapCreatesSecretAndLoadsPassword(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	state := filepath.Join(dir, "state")

	cfg, err := LoadOrBootstrap("", data, state)
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if len(cfg.Auth.SessionSecret) < 16 {
		t.Fatalf("应生成 session_secret，得到 %q", cfg.Auth.SessionSecret)
	}
	if cfg.Auth.PasswordSHA256 != "" {
		t.Fatal("首启不应有密码（应进入 setup 模式）")
	}
	if cfg.Local.Root != data {
		t.Fatalf("Local.Root=%q want=%q", cfg.Local.Root, data)
	}
	if cfg.State.Dir != state {
		t.Fatalf("State.Dir=%q want=%q", cfg.State.Dir, state)
	}

	// 第二次启动复用同一个密钥（否则会话全部失效、token 无法跨重启）
	cfg2, err := LoadOrBootstrap("", data, state)
	if err != nil {
		t.Fatalf("bootstrap 2: %v", err)
	}
	if cfg2.Auth.SessionSecret != cfg.Auth.SessionSecret {
		t.Fatal("session_secret 应复用 <state>/session_secret")
	}

	hash := strings.Repeat("ab", 32)
	if err := PersistPasswordHash(state, hash); err != nil {
		t.Fatalf("persist password: %v", err)
	}
	cfg3, err := LoadOrBootstrap("", data, state)
	if err != nil {
		t.Fatalf("bootstrap 3: %v", err)
	}
	if cfg3.Auth.PasswordSHA256 != hash {
		t.Fatalf("应从 auth.json 读回密码哈希，得到 %q", cfg3.Auth.PasswordSHA256)
	}
}

func TestValidateAllowsEmptyPasswordButChecksShapes(t *testing.T) {
	cfg := Default()
	cfg.Auth.SessionSecret = "short"
	if err := cfg.Validate(); err == nil {
		t.Fatal("短 session_secret 应被拒")
	}
	cfg.Auth.SessionSecret = ""
	if err := cfg.Validate(); err != nil {
		t.Fatalf("空 secret 应在 bootstrap 阶段补，不在 Validate 拒绝：%v", err)
	}
	cfg.Auth.SessionSecret = "0123456789abcdef"
	cfg.Auth.PasswordSHA256 = "xyz"
	if err := cfg.Validate(); err == nil {
		t.Fatal("非法密码哈希应被拒")
	}
}
