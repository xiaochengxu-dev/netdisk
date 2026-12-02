// 驱动注册表：按配置选择 local 或 s3，并完成启动自举（建 bucket）。
//
// config 里的 driver 支持 local / s3 / seaweedfs / cos；后三个都是 s3，
// 差别只在 s3.* 段。切换存储只改 config，不动代码（验收 A9）。
package driver

import (
	"context"
	"fmt"

	"xdrive/internal/config"
)

// Options 是构造驱动所需的全部参数。
type Options struct {
	// Kind 是 local 或 s3。
	Kind      string
	LocalRoot string
	S3        S3Options
	// Debug 仅在 log.level=debug 时由 main 注入；nil 表示关闭。
	Debug func(format string, args ...any)
}

// Open 构造驱动；s3 会在返回前确保 bucket 存在（失败即拒绝启动）。
func Open(ctx context.Context, opts Options) (Driver, error) {
	switch opts.Kind {
	case "", "local":
		return NewLocal(opts.LocalRoot)
	case "s3":
		s3opts := opts.S3
		s3opts.Debug = opts.Debug
		s, err := NewS3(s3opts)
		if err != nil {
			return nil, err
		}
		if err := s.EnsureBucket(ctx); err != nil {
			s.Close()
			return nil, err
		}
		return s, nil
	default:
		return nil, fmt.Errorf("driver: 未知驱动 %q（支持 local | s3）", opts.Kind)
	}
}

// FromConfig 是 main 的入口：把 config 映射成驱动。
// debugf 为 nil 时不打印 S3 请求（生产默认）。
func FromConfig(ctx context.Context, cfg *config.Config, debugf func(format string, args ...any)) (Driver, error) {
	return Open(ctx, Options{
		Kind:      cfg.Tree(),
		LocalRoot: cfg.Local.Root,
		Debug:     debugf,
		S3: S3Options{
			Endpoint:  cfg.S3.Endpoint,
			Region:    cfg.S3.Region,
			Bucket:    cfg.S3.Bucket,
			PathStyle: cfg.S3.PathStyle,
			AccessKey: cfg.S3.AccessKey,
			SecretKey: cfg.S3.SecretKey,
		},
	})
}
