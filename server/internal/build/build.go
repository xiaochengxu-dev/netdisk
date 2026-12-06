// Package build carries version metadata injected at link time.
//
// 发布流水线这样注入（见 deploy/xiaozhai/projects/netdisk.sh）：
//
//	go build -ldflags "-X xdrive/internal/build.Version=0.1.0 \
//	                   -X xdrive/internal/build.BuildID=$WH_BUILD_ID \
//	                   -X xdrive/internal/build.Commit=$WH_COMMIT" ./cmd/xdrive
//
// 公网自校验会断言 /api/healthz 里的 buildId 等于本次构建号，所以这几个变量
// 必须保持可被 -X 覆盖（字符串、包级、非 const）。
package build

var (
	// Version 语义版本号。
	// 0.3.0：支持 XShell v0.7 的壳会话（读 XSHELL_SVC_PUBKEY 验 X-Shell-Session 票据，
	// /api/healthz 增加 trusted，壳内不再需要访问密码）。
	// 0.3.1：公钥与 service id 必须成对；只有公钥时拒绝开启壳会话（不猜）。
	// 0.3.2：/api/download 的会话判定也认壳票据（此前壳会话下下载必 401）。
	// 0.3.3：插件模式读 `<data>/config.json`；S3/COS 凭据可只给 s3.cred_target，
	// 由插件用 CredReadW 从 Windows 凭据管理器取（密钥不落文件、不进日志）。
	// 0.3.4：凭据支持「分成两条」的存法（cred_secret_target）。
	// 0.3.5：凭据体按裸 UTF-8 解（本机就是 36/32 字节明文）；此前误按 UTF-16 解 →
	// COS 回 InvalidAccessKeyId。
	// 0.3.6：`mtime` 空串 = 不知道（S3/COS 虚拟目录），不再回 1970-01-01。
	// 0.3.7：状态目录跟着 `-data` 走（此前落到 `<home>/xdrive/state`，所有 App 共用）；
	// 启动时把旧位置的状态文件迁到新位置。
	Version = "0.4.0"
	// BuildID 构建号，发布流水线注入；本地默认 dev。
	BuildID = "dev"
	// Commit 提交短哈希，发布流水线注入。
	Commit = "unknown"
)

// String 返回 -version 与启动日志共用的版本行。
func String() string {
	return "xdrive " + Version + " (" + Commit + ") build=" + BuildID
}
