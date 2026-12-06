// Package config 加载/校验 xdrive 的 JSON 配置，并支持 XDRIVE_* 环境变量覆盖。
//
// 字段名与 deploy/xiaozhai/install-mf01.sh 生成的 config.json 逐字对齐：
// 部署线按这份结构写文件，服务端按这份结构读，任何字段名改动都是破坏性变更。
// 凭据只出现在这里（600 权限的 config.json 或 systemd EnvironmentFile），
// 永远不进日志、不进仓库、不进响应。
package config

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultAddr 仅监听回环，对外由 mf01 的 nginx 反代（AGENTS.md §1）。
const DefaultAddr = "127.0.0.1:13002"

// DefaultChunkBytes 分片大小 8 MiB（契约）。
const DefaultChunkBytes int64 = 8 << 20

// DefaultMaxFileBytes 单文件上限 32 GiB（契约 ELIMIT）。
const DefaultMaxFileBytes int64 = 32 << 30

// DefaultZipMaxEntries ZIP 递归条目上限（契约 20000）。
const DefaultZipMaxEntries = 20000

// DefaultSessionTTLHours 会话 30 天（契约 Max-Age=2592000）。
const DefaultSessionTTLHours = 720

// LocalConfig 是本地磁盘驱动配置。
type LocalConfig struct {
	Root string `json:"root"`
}

// S3Config 是 S3 兼容存储配置；SeaweedFS 与 COS 共用这一份结构，
// 差别只在 endpoint / region / path_style / bucket。
type S3Config struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	PathStyle bool   `json:"path_style"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
	// CredTarget = Windows 凭据管理器里的「通用凭据」目标名（插件形态推荐）。
	// 两种存法都认：
	//   - 成对存：用户名 = SecretId，密码 = SecretKey（或密码是 {"SecretId":…,"SecretKey":…}）；
	//   - 分开存：CredTarget 是 SecretId 那条、CredSecretTarget 是 SecretKey 那条（本机既有存法）。
	CredTarget string `json:"cred_target"`
	// CredSecretTarget：SecretKey 单独一条凭据时的目标名（与 CredTarget 成对使用）。
	CredSecretTarget string `json:"cred_secret_target"`
}

// AuthConfig 是鉴权配置。
type AuthConfig struct {
	PasswordSHA256  string `json:"password_sha256"`
	SessionSecret   string `json:"session_secret"`
	SessionTTLHours int    `json:"session_ttl_hours"`
	// 壳会话（XShell v0.7）：壳每次启动生成临时 Ed25519 密钥对，用环境变量
	// XSHELL_SVC_PUBKEY / XSHELL_SVC_ID 交给本进程。两者都在 = 认壳转发的 X-Shell-Session 票据，
	// 用户不必再设访问密码（见 xshell docs/xshell-v0.7-插件会话.md）。
	ShellPubKey string `json:"shell_pubkey"`
	ShellSvcID  string `json:"shell_svc_id"`
}

// LimitsConfig 是限额配置。
type LimitsConfig struct {
	MaxFileBytes  int64 `json:"max_file_bytes"`
	ChunkBytes    int64 `json:"chunk_bytes"`
	ZipMaxEntries int   `json:"zip_max_entries"`
}

// LogConfig 是日志配置（level 目前只用于过滤启动/访问日志）。
type LogConfig struct {
	Level string `json:"level"`
}

// StateConfig 是运行时元数据目录（分享记录 shares.json）。
// 缺省为 <local.root 的父目录>/state：prod = /home/boyce/xdrive/state，
// dev（root=../.devdata）= 仓库根 state/。目录由服务端 0700 创建。
type StateConfig struct {
	Dir string `json:"dir"`
}

// Config 是完整配置。
type Config struct {
	// SourcePath：这份配置是从哪个文件读出来的（插件形态 = <data>/config.json）。
	// 只用于「保存存储设置」时原子回写；空 = 还没落过盘。
	SourcePath string `json:"-"`
	Addr       string `json:"addr"`
	Driver string       `json:"driver"`
	Local  LocalConfig  `json:"local"`
	S3     S3Config     `json:"s3"`
	Auth   AuthConfig   `json:"auth"`
	Limits LimitsConfig `json:"limits"`
	Log    LogConfig    `json:"log"`
	State  StateConfig  `json:"state"`
	HTTP   HTTPConfig   `json:"http"`
}

// HTTPConfig 是 HTTP 层行为（目前只有 CORS 白名单）。
// 本机来源（127.0.0.1 / localhost / [::1]，任意端口）永远放行，不用配；
// 需要让别的源（例如局域网里的调试页）访问时再列在这里。
type HTTPConfig struct {
	CORSOrigins []string `json:"cors_origins"`
}

// Default 返回带默认值的配置（供 Load 与测试复用）。
func Default() Config {
	return Config{
		Addr:   DefaultAddr,
		Driver: "local",
		Local:  LocalConfig{},
		S3:     S3Config{Region: "us-east-1", PathStyle: true},
		Auth:   AuthConfig{SessionTTLHours: DefaultSessionTTLHours},
		Limits: LimitsConfig{
			MaxFileBytes:  DefaultMaxFileBytes,
			ChunkBytes:    DefaultChunkBytes,
			ZipMaxEntries: DefaultZipMaxEntries,
		},
		Log: LogConfig{Level: "info"},
	}
}

// Load 读取 path 指向的 JSON（path 为空时只用默认值 + 环境变量），
// 应用 XDRIVE_* 覆盖并校验。
func Load(path string) (*Config, error) {
	cfg, err := loadRaw(path)
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// LoadOrBootstrap 是插件形态的入口：没有 config.json 也能启动。
//
//   - 缺 session_secret → 生成到 `<state>/session_secret`（0600），下次复用；
//   - 缺 password_sha256 → 先看 `<state>/auth.json`（setup 时写的）；还没有就空着，
//     服务进入 setup 模式（`/api/healthz` 报 `setupRequired: true`）。
func LoadOrBootstrap(path, dataDir, stateDir string) (*Config, error) {
	// 插件形态：壳只传 -data / -state。允许把 config.json 放进数据目录，
	// 这样切 COS/S3 不用改 manifest（公开的 manifest args 里永远不该出现凭据）。
	if strings.TrimSpace(path) == "" {
		if d := strings.TrimSpace(dataDir); d != "" {
			candidate := filepath.Join(d, "config.json")
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				path = candidate
			}
		}
	}
	cfg, err := loadRaw(path)
	if err != nil {
		return nil, err
	}
	if d := strings.TrimSpace(dataDir); d != "" {
		cfg.Local.Root = d
		// `-data` 换了数据根，但 loadRaw 里的 normalize 已把 State.Dir 定成 Default() 推导出的
		// `<home>/xdrive/state`。这里清空让它跟着新数据根重算——否则所有 App、所有实例
		// 会共用一份状态（会话密钥 / 密码哈希 / shares.json）。2026-12-06 实测踩到：
		// 插件把 session_secret 写到了 `C:\Users\<user>\xdrive\state`。
		if strings.TrimSpace(stateDir) == "" {
			cfg.State.Dir = ""
		}
	}
	if s := strings.TrimSpace(stateDir); s != "" {
		cfg.State.Dir = s
	}
	// Local.Root / State.Dir 变了，重新推导一次默认值。
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(cfg.State.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("config: 创建 state 目录失败: %v", err)
	}
	// 兼容 0.3.6 及更早：状态曾落在 `<home>/xdrive/state`（Default() 的推导结果）。
	// 新目录里缺哪个就搬哪个，已有不覆盖；失败不阻断启动（大不了重新设一次密码）。
	if legacy := legacyDefaultStateDir(); legacy != "" && legacy != cfg.State.Dir {
		migrateStateFiles(legacy, cfg.State.Dir)
	}
	if strings.TrimSpace(cfg.Auth.SessionSecret) == "" {
		secret, err := loadOrCreateSecret(cfg.State.Dir)
		if err != nil {
			return nil, err
		}
		cfg.Auth.SessionSecret = secret
	}
	if strings.TrimSpace(cfg.Auth.PasswordSHA256) == "" {
		if hash, ok := loadPasswordHash(cfg.State.Dir); ok {
			cfg.Auth.PasswordSHA256 = hash
		}
	}
	// 凭据：AK/SK 没填但给了 s3.cred_target → 从系统凭据库取（不落文件、不打印）。
	// XShell v0.8：声明了 secrets 的插件由壳经 stdin 注入值（fail-closed 在壳侧）。
	if err := ApplyXShellSecrets(cfg); err != nil {
		return nil, err
	}
	cfg.SourcePath = path
	if err := cfg.resolveS3Credentials(); err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// readCredential 读取系统凭据；单测里替换成桩，生产走 Windows 凭据管理器。
var readCredential = readGenericCredential

// 旧版（≤0.3.6）插件的状态落点：Default() 推导出的 `<home>/xdrive/state`。
func legacyDefaultStateDir() string {
	c := Default()
	if err := c.normalize(); err != nil {
		return ""
	}
	return c.State.Dir
}

// migrateStateFiles 把旧状态目录里的三个文件搬到新目录（缺哪个搬哪个，不覆盖已有）。
// 只读旧目录、只写新目录，权限 0600；任何失败都静默（启动优先）。
func migrateStateFiles(from, to string) {
	for _, name := range []string{sessionSecretFile, passwordStateFile, sharesStateFile} {
		src := filepath.Join(from, name)
		dst := filepath.Join(to, name)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		b, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		if err := os.MkdirAll(to, 0o700); err != nil {
			return
		}
		_ = os.WriteFile(dst, b, 0o600)
	}
}

// resolveS3Credentials 用 `s3.cred_target` 把 AK/SK 从 Windows 凭据管理器补进内存配置。
//
// 规则：
//   - 只对 s3 系（s3 / seaweedfs / cos）生效；
//   - AK/SK 已经写全 → 原样用，不看凭据库；
//   - 只给了一半 + 又给了 cred_target → 视为配置打架，直接报错（不猜哪一半算数）；
//   - 给了 cred_target 又读不到 → 明确报错，**不静默回落成空密钥**。
func (c *Config) resolveS3Credentials() error {
	if c.Tree() != "s3" {
		return nil
	}
	if c.S3.AccessKey != "" && c.S3.SecretKey != "" {
		return nil
	}
	target := strings.TrimSpace(c.S3.CredTarget)
	secretTarget := strings.TrimSpace(c.S3.CredSecretTarget)
	if target == "" {
		return nil // 交给 Validate 报「access_key / secret_key 必填」
	}
	if c.S3.AccessKey != "" || c.S3.SecretKey != "" {
		return errors.New("config: s3.cred_target 不能和 s3.access_key / s3.secret_key 混用")
	}

	// 分开存（本机既有存法）：两条凭据各存一个值。
	if secretTarget != "" {
		ak, err := readSingleValueCredential(target)
		if err != nil {
			return fmt.Errorf("config: 读取 SecretId 凭据 %q 失败：%w", target, err)
		}
		sk, err := readSingleValueCredential(secretTarget)
		if err != nil {
			return fmt.Errorf("config: 读取 SecretKey 凭据 %q 失败：%w", secretTarget, err)
		}
		if ak == "" || sk == "" {
			return fmt.Errorf("config: 凭据 %q / %q 里有一个是空的", target, secretTarget)
		}
		c.S3.AccessKey = ak
		c.S3.SecretKey = sk
		return nil
	}

	// 成对存：用户名 = SecretId、密码 = SecretKey（或密码是 JSON）。
	user, pass, err := readCredential(target)
	if err != nil {
		return fmt.Errorf("config: 读取系统凭据 %q 失败（Windows 凭据管理器 → 通用凭据）：%w", target, err)
	}
	ak, sk := splitCredential(user, pass)
	if ak == "" || sk == "" {
		return fmt.Errorf("config: 系统凭据 %q 里没有可用的 SecretId/SecretKey", target)
	}
	c.S3.AccessKey = ak
	c.S3.SecretKey = sk
	return nil
}

// readSingleValueCredential 读「一个值」的凭据：密码位优先，空则退回用户名位
// （不同工具写单值时放的位置不一样，两个位置都看过再判空）。
func readSingleValueCredential(target string) (string, error) {
	user, pass, err := readCredential(target)
	if err != nil {
		return "", err
	}
	if v := strings.TrimSpace(pass); v != "" {
		return v, nil
	}
	return strings.TrimSpace(user), nil
}

// splitCredential 容忍两种存法：
//  1. 用户名 = SecretId、密码 = SecretKey（最常见）；
//  2. 用户名随意、密码是 JSON（`{"SecretId":…,"SecretKey":…}` 或 snake_case）。
func splitCredential(user, pass string) (string, string) {
	trimmed := strings.TrimSpace(pass)
	if strings.HasPrefix(trimmed, "{") {
		var m map[string]any
		if json.Unmarshal([]byte(trimmed), &m) == nil {
			pick := func(keys ...string) string {
				for _, want := range keys {
					for k, v := range m {
						if strings.EqualFold(k, want) {
							if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
								return strings.TrimSpace(s)
							}
						}
					}
				}
				return ""
			}
			ak := pick("SecretId", "secret_id", "AccessKey", "access_key", "ak")
			sk := pick("SecretKey", "secret_key", "sk")
			if ak != "" && sk != "" {
				return ak, sk
			}
		}
	}
	return strings.TrimSpace(user), trimmed
}

func loadRaw(path string) (*Config, error) {
	cfg := Default()
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("config: 读取 %s 失败: %w", path, err)
		}
		if err := json.Unmarshal(data, &cfg); err != nil {
			return nil, fmt.Errorf("config: 解析 %s 失败: %v", path, err)
		}
	}
	applyEnv(&cfg)
	if err := cfg.normalize(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

const (
	sessionSecretFile = "session_secret"
	passwordStateFile = "auth.json"
	// sharesStateFile 是分享记录（share.Store 的落点），迁移旧状态时一并搬。
	sharesStateFile = "shares.json"
)

func loadOrCreateSecret(stateDir string) (string, error) {
	p := filepath.Join(stateDir, sessionSecretFile)
	if b, err := os.ReadFile(p); err == nil {
		if s := strings.TrimSpace(string(b)); len(s) >= 16 {
			return s, nil
		}
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("config: 生成会话密钥失败: %v", err)
	}
	secret := hex.EncodeToString(buf)
	if err := os.WriteFile(p, []byte(secret+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("config: 写会话密钥失败: %v", err)
	}
	return secret, nil
}

func loadPasswordHash(stateDir string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(stateDir, passwordStateFile))
	if err != nil {
		return "", false
	}
	var v struct {
		PasswordSHA256 string `json:"password_sha256"`
	}
	if json.Unmarshal(b, &v) != nil {
		return "", false
	}
	h := strings.TrimSpace(v.PasswordSHA256)
	if len(h) != 64 {
		return "", false
	}
	return h, true
}

// PersistPasswordHash 把（setup 时设置的）密码哈希写到 `<state>/auth.json`（0600，原子替换）。
func PersistPasswordHash(stateDir, hash string) error {
	data, _ := json.MarshalIndent(map[string]string{"password_sha256": hash}, "", "  ")
	p := filepath.Join(stateDir, passwordStateFile)
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("config: 写密码状态失败: %v", err)
	}
	return os.Rename(tmp, p)
}

func applyEnv(cfg *Config) {
	setStr := func(env string, dst *string) {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			*dst = v
		}
	}
	setStr("XDRIVE_ADDR", &cfg.Addr)
	setStr("XDRIVE_DRIVER", &cfg.Driver)
	setStr("XDRIVE_LOCAL_ROOT", &cfg.Local.Root)
	setStr("XDRIVE_S3_ENDPOINT", &cfg.S3.Endpoint)
	setStr("XDRIVE_S3_REGION", &cfg.S3.Region)
	setStr("XDRIVE_S3_BUCKET", &cfg.S3.Bucket)
	setStr("XDRIVE_S3_ACCESS_KEY", &cfg.S3.AccessKey)
	setStr("XDRIVE_S3_SECRET_KEY", &cfg.S3.SecretKey)
	setStr("XDRIVE_S3_CRED_TARGET", &cfg.S3.CredTarget)
	setStr("XDRIVE_S3_CRED_SECRET_TARGET", &cfg.S3.CredSecretTarget)
	setStr("XDRIVE_PASSWORD_SHA256", &cfg.Auth.PasswordSHA256)
	setStr("XDRIVE_SESSION_SECRET", &cfg.Auth.SessionSecret)
	// 壳会话（XShell v0.7）：由壳在启动子进程时注入，公钥不是秘密（私钥只在壳内存）。
	setStr("XSHELL_SVC_PUBKEY", &cfg.Auth.ShellPubKey)
	setStr("XSHELL_SVC_ID", &cfg.Auth.ShellSvcID)
	setStr("XDRIVE_LOG_LEVEL", &cfg.Log.Level)
	setStr("XDRIVE_STATE_DIR", &cfg.State.Dir)

	if v := strings.TrimSpace(os.Getenv("XDRIVE_S3_PATH_STYLE")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.S3.PathStyle = b
		}
	}
	if v := strings.TrimSpace(os.Getenv("XDRIVE_SESSION_TTL_HOURS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.Auth.SessionTTLHours = n
		}
	}
	// XDRIVE_PASSWORD 只用于首次配置：把明文换算成 sha256 写入内存配置，
	// 不打印、不落盘、不进日志。
	if pw := os.Getenv("XDRIVE_PASSWORD"); pw != "" && cfg.Auth.PasswordSHA256 == "" {
		sum := sha256.Sum256([]byte(pw))
		cfg.Auth.PasswordSHA256 = hex.EncodeToString(sum[:])
	}
}

func (c *Config) normalize() error {
	c.Addr = strings.TrimSpace(c.Addr)
	if c.Addr == "" {
		c.Addr = DefaultAddr
	}
	c.Driver = strings.ToLower(strings.TrimSpace(c.Driver))
	if c.Driver == "" {
		c.Driver = "local"
	}
	if c.Local.Root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("config: 无法确定默认数据目录: %v", err)
		}
		c.Local.Root = filepath.Join(home, "xdrive", "data")
	}
	// 状态目录缺省跟随数据根：<dir(local.root)>/state。
	if c.State.Dir == "" {
		c.State.Dir = filepath.Join(filepath.Dir(c.Local.Root), "state")
	}
	c.S3.Endpoint = strings.TrimRight(strings.TrimSpace(c.S3.Endpoint), "/")
	c.S3.Region = strings.TrimSpace(c.S3.Region)
	if c.S3.Region == "" {
		c.S3.Region = "us-east-1"
	}
	c.S3.Bucket = strings.TrimSpace(c.S3.Bucket)
	c.Auth.PasswordSHA256 = strings.ToLower(strings.TrimSpace(c.Auth.PasswordSHA256))
	if c.Auth.SessionTTLHours == 0 {
		c.Auth.SessionTTLHours = DefaultSessionTTLHours
	}
	if c.Limits.MaxFileBytes == 0 {
		c.Limits.MaxFileBytes = DefaultMaxFileBytes
	}
	if c.Limits.ChunkBytes == 0 {
		c.Limits.ChunkBytes = DefaultChunkBytes
	}
	if c.Limits.ZipMaxEntries == 0 {
		c.Limits.ZipMaxEntries = DefaultZipMaxEntries
	}
	c.Log.Level = strings.ToLower(strings.TrimSpace(c.Log.Level))
	if c.Log.Level == "" {
		c.Log.Level = "info"
	}
	return nil
}

// Validate 校验配置；错误信息直接给人看（部署时 wh_die 会打印）。
func (c *Config) Validate() error {
	switch c.Driver {
	case "local":
	case "s3", "seaweedfs", "cos":
	default:
		return fmt.Errorf("config: 未知 driver %q（支持 local | s3 | seaweedfs | cos）", c.Driver)
	}
	if _, _, err := net.SplitHostPort(c.Addr); err != nil {
		return fmt.Errorf("config: addr 非法: %q", c.Addr)
	}
	if h := strings.TrimSpace(c.Auth.PasswordSHA256); h != "" {
		if len(h) != 64 {
			return errors.New("config: auth.password_sha256 必须是 64 位 hex（sha256）")
		}
		if _, err := hex.DecodeString(h); err != nil {
			return errors.New("config: auth.password_sha256 不是合法 hex")
		}
	}
	// 空 = setup 模式：由 `POST /api/setup` 首次设置。
	if s := strings.TrimSpace(c.Auth.SessionSecret); s != "" && len(s) < 16 {
		return errors.New("config: auth.session_secret 至少 16 字节随机串")
	}
	if c.Auth.SessionTTLHours < 1 || c.Auth.SessionTTLHours > 8760 {
		return fmt.Errorf("config: auth.session_ttl_hours 需在 1..8760 之间")
	}
	if c.Limits.ChunkBytes < 4096 || c.Limits.ChunkBytes > DefaultChunkBytes {
		return fmt.Errorf("config: limits.chunk_bytes 需在 4096..%d 之间（契约限制 8 MiB）", DefaultChunkBytes)
	}
	if c.Limits.MaxFileBytes < c.Limits.ChunkBytes || c.Limits.MaxFileBytes > DefaultMaxFileBytes {
		return fmt.Errorf("config: limits.max_file_bytes 需在 %d..%d 之间", c.Limits.ChunkBytes, DefaultMaxFileBytes)
	}
	if c.Limits.ZipMaxEntries < 1 || c.Limits.ZipMaxEntries > DefaultZipMaxEntries {
		return fmt.Errorf("config: limits.zip_max_entries 需在 1..%d 之间", DefaultZipMaxEntries)
	}
	if c.Tree() == "s3" {
		if c.S3.Endpoint == "" {
			return errors.New("config: driver=s3 时 s3.endpoint 必填（如 http://127.0.0.1:18333）")
		}
		if c.S3.Bucket == "" {
			return errors.New("config: driver=s3 时 s3.bucket 必填")
		}
		if c.S3.AccessKey == "" || c.S3.SecretKey == "" {
			return errors.New("config: driver=s3 时 s3.access_key / s3.secret_key 必填（真值放 ~/.config/xdrive 或 EnvironmentFile）")
		}
	}
	return nil
}

// Tree 返回规范化后的驱动类型：local 或 s3（seaweedfs/cos 都是 s3 的别名）。
func (c *Config) Tree() string {
	switch c.Driver {
	case "seaweedfs", "cos", "s3":
		return "s3"
	}
	return "local"
}

// SessionTTL 返回会话有效期。
func (c *Config) SessionTTL() time.Duration {
	return time.Duration(c.Auth.SessionTTLHours) * time.Hour
}
