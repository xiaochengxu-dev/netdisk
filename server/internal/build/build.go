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
	Version = "0.1.0"
	// BuildID 构建号，发布流水线注入；本地默认 dev。
	BuildID = "dev"
	// Commit 提交短哈希，发布流水线注入。
	Commit = "unknown"
)

// String 返回 -version 与启动日志共用的版本行。
func String() string {
	return "xdrive " + Version + " (" + Commit + ") build=" + BuildID
}
