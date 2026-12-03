// xdrive 是云匣网盘的服务端：单二进制、纯 stdlib、只监听本机回环。
//
//	用法: xdrive -config /path/config.json [-addr 127.0.0.1:13002] [-web ../web] [-seed] [-version]
//
// addr 优先级：-addr flag > XDRIVE_ADDR > config.addr > 默认 127.0.0.1:13002。
// web 优先级：-web flag > XDRIVE_WEB；给了就同时把前端静态站发在 /（插件形态，同源）。
// 启动时做三件事：自举存储（S3 建 bucket）、清理 24h 孤儿分片、起 HTTP。
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"xdrive/internal/api"
	"xdrive/internal/auth"
	"xdrive/internal/build"
	"xdrive/internal/config"
	"xdrive/internal/driver"
	"xdrive/internal/pathutil"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "xdrive: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	fs := flag.NewFlagSet("xdrive", flag.ExitOnError)
	configPath := fs.String("config", "", "配置文件路径（JSON；可省略，插件形态会自举）")
	addrFlag := fs.String("addr", "", "监听地址，覆盖 config 与环境变量，例如 127.0.0.1:8791")
	dataFlag := fs.String("data", "", "数据目录（local 驱动根；插件形态传 {appdata}/xdrive）")
	stateFlag := fs.String("state", "", "状态目录（会话密钥/密码状态/分享记录；缺省取 data 的父目录下 state/）")
	appOrigin := fs.String("app-origin", "", "允许跨源访问的应用源（例如 https://netdisk.xiaochengxu.dev）")
	webFlag := fs.String("web", "", "同时把前端静态站发在 /（开发/旧形态用；插件形态不需要）")
	seed := fs.Bool("seed", false, "写入演示数据（幂等，已存在则跳过）")
	showVersion := fs.Bool("version", false, "打印版本信息后退出")
	_ = fs.Parse(os.Args[1:])

	if *showVersion {
		fmt.Println(build.String())
		return nil
	}

	logger := log.New(os.Stdout, "", 0)
	cfg, err := config.LoadOrBootstrap(*configPath, *dataFlag, *stateFlag)
	if err != nil {
		return err
	}
	if *addrFlag != "" {
		cfg.Addr = strings.TrimSpace(*addrFlag)
	}
	// 插件形态：页面在 https://netdisk.xiaochengxu.dev，插件在 svc.localhost —— 必须显式放行这个源。
	if v := strings.TrimSpace(*appOrigin); v != "" {
		v = strings.TrimRight(v, "/")
		valid := strings.HasPrefix(v, "https://") || strings.HasPrefix(v, "http://127.0.0.1") || strings.HasPrefix(v, "http://localhost")
		if !valid {
			return fmt.Errorf("-app-origin 只接受 https:// 或本机 http（收到 %q）", v)
		}
		cfg.HTTP.CORSOrigins = appendUnique(cfg.HTTP.CORSOrigins, v)
	}
	// 插件形态：同一个二进制顺带发前端（同源就没有 CORS / 混合内容问题）。
	webDir := strings.TrimSpace(*webFlag)
	if webDir == "" {
		webDir = strings.TrimSpace(os.Getenv("XDRIVE_WEB"))
	}
	if webDir != "" {
		abs, aerr := filepath.Abs(webDir)
		if aerr != nil {
			return fmt.Errorf("-web 路径无效: %w", aerr)
		}
		if st, serr := os.Stat(filepath.Join(abs, "index.html")); serr != nil || st.IsDir() {
			return fmt.Errorf("-web %s 下没有 index.html（要指到 web/ 目录）", abs)
		}
		webDir = abs
	}
	if err := cfg.Validate(); err != nil {
		return err
	}

	ctx := context.Background()
	// log.level=debug 时把每个 S3 请求（方法/URL/状态码/响应体前 2 KiB）打一行，
	// 生产默认 info，不输出请求内容。
	debugEnabled := strings.EqualFold(cfg.Log.Level, "debug")
	debugf := func(format string, args ...any) {
		if debugEnabled {
			logger.Printf(format, args...)
		}
	}
	drv, err := driver.FromConfig(ctx, cfg, debugf)
	if err != nil {
		return err
	}
	defer drv.Close()
	if debugEnabled {
		logger.Printf("log-level=debug（S3 请求明细会写入日志）")
	}

	authMgr, err := auth.New(cfg.Auth.PasswordSHA256, cfg.Auth.SessionSecret, cfg.SessionTTL())
	if err != nil {
		return err
	}

	if *seed {
		if err := seedData(ctx, drv, logger); err != nil {
			return fmt.Errorf("seed: %w", err)
		}
	}

	srv, err := api.New(api.Options{
		Config:  cfg,
		Driver:  drv,
		Auth:    authMgr,
		Logger:  logger,
		Version: build.Version,
		BuildID: build.BuildID,
		WebDir:  webDir,
		PersistPassword: func(hash string) error {
			return config.PersistPasswordHash(cfg.State.Dir, hash)
		},
	})
	if err != nil {
		return err
	}

	// 启动时清理 24h 以上的孤儿分片；之后每小时清一次。
	if n, cerr := srv.Uploads().CleanupOlderThan(24 * time.Hour); cerr != nil {
		logger.Printf("upload-cleanup error=%v", cerr)
	} else if n > 0 {
		logger.Printf("upload-cleanup removed=%d", n)
	}

	// 第一行启动日志：版本 + buildId + commit + 监听地址 + 驱动（不打印任何凭据）。
	setupState := "ready"
	if !authMgr.HasPassword() {
		setupState = "required"
	}
	logger.Printf("xdrive %s build=%s commit=%s addr=%s driver=%s root=%s state=%s setup=%s",
		build.Version, build.BuildID, build.Commit, cfg.Addr, drv.Name(), drv.Root(), cfg.State.Dir, setupState)

	// 启动时清理 30 天前的已撤销/已过期分享记录；之后每 24h 一次（见 startCleanupLoop）。
	srv.PruneShares()

	httpSrv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
		// 不设 WriteTimeout：下载与 ZIP 是长流，写超时会把大文件掐断。
	}

	serveErr := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	stopCleanup := startCleanupLoop(ctx, srv, logger)
	defer stopCleanup()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	for {
		select {
		case err := <-serveErr:
			return fmt.Errorf("监听 %s 失败: %w", cfg.Addr, err)
		case sig := <-sigCh:
			if sig == syscall.SIGHUP {
				// systemd 的 ExecReload 会发 HUP；本服务不做配置热重载，
				// 忽略即可（配置改动请 systemctl restart xdrive）。
				logger.Printf("reload signal=SIGHUP ignored（请用 systemctl restart）")
				continue
			}
			logger.Printf("shutdown signal=%s", sig)
			return shutdown(httpSrv, logger)
		}
	}
}

func shutdown(httpSrv *http.Server, logger *log.Logger) error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		logger.Printf("shutdown error=%v", err)
		return nil
	}
	logger.Printf("shutdown done")
	return nil
}

func startCleanupLoop(ctx context.Context, srv *api.Server, logger *log.Logger) func() {
	loopCtx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		lastSharePrune := time.Now()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticker.C:
				if n, err := srv.Uploads().CleanupOlderThan(24 * time.Hour); err != nil {
					logger.Printf("upload-cleanup error=%v", err)
				} else if n > 0 {
					logger.Printf("upload-cleanup removed=%d", n)
				}
				// 分享记录每 24h 清理一次（已撤销/已过期且超过 30 天）。
				if time.Since(lastSharePrune) >= 24*time.Hour {
					srv.PruneShares()
					lastSharePrune = time.Now()
				}
			}
		}
	}()
	return cancel
}

// appendUnique 追加去重（CORS 白名单）。
func appendUnique(list []string, v string) []string {
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), v) {
			return list
		}
	}
	return append(list, v)
}

// seedData 造一份可验收的演示数据：中文名、嵌套目录、图片/视频/大文件/文本。
func seedData(ctx context.Context, d driver.Driver, logger *log.Logger) error {
	dirs := []string{"/项目资料/", "/项目资料/会议记录/", "/图片/", "/视频/", "/大文件/", "/文档/"}
	for _, dir := range dirs {
		if err := ensureDir(ctx, d, dir); err != nil {
			return err
		}
	}
	readme := "# 云匣 XDrive\n\n这是 seed 生成的说明文件。\n\n- 中文文件名可用\n- 目录可嵌套\n- 大文件 > 8 MiB，用于验证分片上传\n"
	notes := "# 2026 年 Q4 规划\n\n## 目标\n\n1. 网盘可上传可下载\n2. ZIP 批量下载\n\n## 备注\n\n所有接口都在 `/api` 下。\n"
	meeting := "2026-12-01 周会\n\n出席：老板、我\n\n结论：先把上传/下载跑通，再做预览。\n"
	bigData := bytes.Repeat([]byte("xdrive-seed-pattern-0123456789"), (8<<20)/28+2)
	if len(bigData) <= 8<<20 {
		bigData = append(bigData, make([]byte, (8<<20)+1-len(bigData))...)
	} else {
		bigData = bigData[:(8<<20)+1]
	}
	mp4 := []byte{
		0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2',
		0x00, 0x00, 0x00, 0x00, 'm', 'p', '4', '2', 'i', 's', 'o', 'm',
		0x00, 0x00, 0x00, 0x08, 'f', 'r', 'e', 'e',
	}
	for len(mp4) < 4096 {
		mp4 = append(mp4, 0)
	}

	files := []struct {
		path string
		data []byte
	}{
		{"/说明.txt", []byte(readme)},
		{"/文档/笔记.md", []byte(notes)},
		{"/项目资料/2026Q4规划.md", []byte(notes)},
		{"/项目资料/会议记录/2026-12-01-周会.txt", []byte(meeting)},
		{"/图片/示例图片.png", seedPNG()},
		{"/视频/演示占位.mp4", mp4},
		{"/大文件/测试数据.bin", bigData},
	}
	created := 0
	for _, f := range files {
		if _, err := d.Stat(ctx, f.path); err == nil {
			continue
		}
		if err := d.Create(ctx, f.path, bytes.NewReader(f.data), int64(len(f.data))); err != nil {
			return fmt.Errorf("写入 %s 失败: %w", f.path, err)
		}
		created++
	}
	logger.Printf("seed done files=%d skipped=%d", created, len(files)-created)
	return nil
}

// ensureDir 递归创建目录（驱动的 Mkdir 只建一层）。
func ensureDir(ctx context.Context, d driver.Driver, dir string) error {
	clean, err := pathutil.CleanDir(dir)
	if err != nil {
		return err
	}
	if clean == "/" {
		return nil
	}
	cur := "/"
	for _, seg := range strings.Split(strings.Trim(clean, "/"), "/") {
		next, err := pathutil.Join(cur, seg)
		if err != nil {
			return err
		}
		cur = next
		if _, serr := d.Stat(ctx, cur+"/"); serr == nil {
			continue
		}
		if err := d.Mkdir(ctx, cur+"/"); err != nil && !errors.Is(err, driver.ErrExist) {
			return err
		}
	}
	return nil
}

// seedPNG 返回最小的 1x1 RGBA PNG（可被浏览器 <img> 正常预览）。
func seedPNG() []byte {
	return []byte{
		0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89,
		0x00, 0x00, 0x00, 0x0a, 'I', 'D', 'A', 'T',
		0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00, 0x05, 0x00, 0x01,
		0x0d, 0x0a, 0x2d, 0xb4,
		0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82,
	}
}
