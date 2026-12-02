// xdrive-locald 是云匣 XDrive 的本机缓存加速器：纯本地只读缓存，由 XShell 的
// svc.* 托管（动态端口 + https://svc.localhost/<id>/）。它不联网、不持有任何
// 凭据，只把页面回源过的字节缓存在本机，命中就直接从本地吐。
//
//	用法: xdrive-locald -p {port} -data <缓存目录> [-max-bytes 2147483648] [-max-file 268435456] [-version]
//
// -p 必填且不允许 0：壳用 bind 127.0.0.1:0 拿到端口后通过 {port} 占位符传进来，
// 进程自己只绑 127.0.0.1。 -data 必填：缓存目录由壳/应用决定（壳不保存），locald
// 不自己猜 %LOCALAPPDATA%，避免不同壳版本落到不同目录。契约见 docs/LOCALCACHE.md。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"xdrive/internal/build"
	"xdrive/internal/localcache"
)

const (
	// defaultMaxBytes 是缓存总容量默认值（2 GiB，契约 §2）。
	defaultMaxBytes int64 = 2147483648
	// defaultMaxFileBytes 是单文件默认上限（256 MiB，契约 §2）。
	defaultMaxFileBytes int64 = 268435456
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "xdrive-locald: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("xdrive-locald", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	port := fs.Int("p", 0, "监听端口（必填；只绑 127.0.0.1，0 不允许）")
	dataDir := fs.String("data", "", "缓存目录（必填，由壳/应用传入）")
	maxBytes := fs.Int64("max-bytes", defaultMaxBytes, "缓存总字节上限，超了按 LRU 淘汰")
	maxFileBytes := fs.Int64("max-file", defaultMaxFileBytes, "单文件字节上限，超了 PUT 返回 413")
	showVersion := fs.Bool("version", false, "打印版本后退出")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}

	if *showVersion {
		fmt.Printf("xdrive-locald %s\n", build.Version)
		return nil
	}
	if *port < 1 || *port > 65535 {
		return fmt.Errorf("端口非法（-p 必填，取值 1-65535，0 不允许）: %d", *port)
	}
	if strings.TrimSpace(*dataDir) == "" {
		return errors.New("-data 必填：缓存目录由调用方（XShell/应用）传入，locald 不猜 %LOCALAPPDATA%")
	}
	if *maxBytes <= 0 {
		return fmt.Errorf("-max-bytes 必须为正数: %d", *maxBytes)
	}
	if *maxFileBytes <= 0 {
		return fmt.Errorf("-max-file 必须为正数: %d", *maxFileBytes)
	}

	// 壳把 args 原样传进来（用户在确认框里看到的就是这一行），所以这里自己展开环境变量：
	//   Windows: %LOCALAPPDATA%\XDrive\cache   Unix: $HOME/.cache/xdrive
	// 展开后必须是绝对路径——相对路径的 CWD 由壳决定，不可预测，直接拒绝。
	dataPath, err := localcache.ExpandPath(*dataDir)
	if err != nil {
		return err
	}
	if !filepath.IsAbs(dataPath) {
		return fmt.Errorf("-data 必须是绝对路径（可用 %%LOCALAPPDATA%% 等环境变量）: %s", *dataDir)
	}

	logger := log.New(os.Stdout, "", 0)

	store, err := localcache.Open(dataPath, *maxBytes, *maxFileBytes, logger.Printf)
	if err != nil {
		return err
	}
	handler := localcache.NewHandler(store, build.Version, logger)

	// 明确只绑回环：不解析 0.0.0.0 / ::，不做任何出网请求。
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(*port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", addr, err)
	}

	// 启动日志：版本 / 端口 / 缓存目录 / 上限 / 当前占用（不含任何路径以外的用户数据）。
	st := store.Stats()
	logger.Printf("xdrive-locald %s addr=http://%s data=%s maxBytes=%d maxFileBytes=%d entries=%d bytes=%d",
		build.Version, addr, st.Dir, st.MaxBytes, store.MaxFileBytes(), st.Entries, st.Bytes)

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	serveErr := make(chan error, 1)
	go func() {
		// Serve 在 Shutdown 后返回 ErrServerClosed，不算故障。
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	select {
	case err := <-serveErr:
		return fmt.Errorf("HTTP 服务异常: %w", err)
	case sig := <-sigCh:
		// Windows 下 Ctrl+C 走 os.Interrupt；壳 stop_app 走 SIGTERM（Job 兜底）。
		logger.Printf("shutdown signal=%s", sig)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Printf("shutdown error=%v", err)
			return nil
		}
		logger.Printf("shutdown done")
		return nil
	}
}
