# AGENTS.md · 云匣 XDrive

> 打开本仓先读这一页。定位与决策见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)，接口契约见 [docs/API.md](docs/API.md)。
> 本仓是**公开仓库**，`git push` main = 发布到 <https://netdisk.xiaochengxu.dev>（webhook 流水线）。任何提交都等于公开发布。

## 0. 红线

1. **凭据不进仓库**：COS / SeaweedFS 的 SecretId/SecretKey、登录密码哈希、会话密钥，只在 mf01 的
   `~/.config/xdrive/config.json`（600）或 systemd EnvironmentFile 里。仓库只有 `deploy/xdrive/config.example.json` 占位。
2. **不读 `D:\xiaochengxu.dev\qcloud\cred\`**：那是 Windows 凭据管理器的唯一入口，agent 不读取、不复制、不打印。
3. **路径安全**：所有出入参路径必须 `path.Clean` + 校验仍在根内；ZIP 条目、`Content-Disposition` 都要防注入。
4. **前端零外链**：不 CDN、不 google fonts、不 telemetry。XUI 与图标全部本地。
5. **`/api/*` 全鉴权**（除 `login` / `healthz`）；写请求必须带 `X-XD-Request: 1`。

## 1. 形态

```text
server/            Go 单二进制（纯 stdlib，无第三方依赖），mf01 上 systemd 跑在 127.0.0.1:13002
web/               纯静态 PWA（零构建），发布到 ~/zhai-demo/nginx/html/netdisk/
  vendor/xui/      从 github.com/xiaochengxu-dev/ui 复制来的设计系统（带 VENDOR.json 记录版本）
deploy/xiaozhai/   mf01 nginx vhost、systemd unit、config 模板
tools/             本地开发脚本、门禁、mock API
docs/              架构、API、XShell 本地应用协议
```

## 2. 命令

| 动作 | 命令 |
|---|---|
| 后端跑起来（本地，local 驱动） | `go -C server run ./cmd/xdrive -config ../deploy/xdrive/config.dev.json` |
| 后端测试 | `go -C server test ./...` |
| 后端静态检查 | `go -C server vet ./...` |
| 静态站 | `pwsh tools/serve.ps1`（默认 <http://127.0.0.1:8787/>，自动把 `/api` 反代到 8791） |
| 前端语法门 | `node tools/check-web.js`（`node --check` 全部 js + manifest JSON + 引用文件存在） |
| 静态预压缩 | `node tools/precompress-web.js`（文本资源生成 `.gz`；`--check` 只检查不写盘；发布流水线自动跑） |
| 一键本地联调 | `pwsh tools/dev.ps1`（seed 数据 + 起后端 8791 + 起静态 8787） |
| 打包 Linux 二进制 | `go -C server build -o ../build/xdrive ./cmd/xdrive`（`GOOS=linux GOARCH=amd64 CGO_ENABLED=0`） |

## 3. 最容易踩的坑

- **S3 兼容差异**：SeaweedFS 的 S3 网关默认 path-style，且 `ListObjectsV2` 的 `Delimiter` 行为与 COS 一致；
  SigV4 的 `x-amz-content-sha256` 用 `UNSIGNED-PAYLOAD`（两者都接受），别写成 `STREAMING-...`。
- **COS 的 S3 兼容口**域名是 `cos.<region>.myqcloud.com`，虚拟主机风格 `bucket.cos.<region>.myqcloud.com`；
  它要求 `Content-Length` 精确、且不支持 chunked 上传。
- **大文件不要进内存**：上传分片 8 MiB 落盘、下载流式、ZIP 边读边写。
- **拖拽上传的目录结构**：`webkitGetAsEntry()` 在 Chromium 里只有 `DataTransferItem` 能拿；`dataTransfer.files` 里目录是空的。
- **虚拟列表**：万级条目不要一次渲染；用 `.xui-vlist` 的行高固定 + 窗口化。
- **预压缩顺序**：`tools/precompress-web.js` 必须在 `inject_build_id` **之后**跑，否则 `index.html` / `sw.js` 的
  `.gz` 是上一版内容；`web/**/*.gz` 不进 git（流水线现场生成），`nginx` 用 `gzip_static` 直接吐。
- **XShell 里页面下载会被拦截**：检测到 `window.XSHELL` 时批量下载走 `net.download`，否则走 `fetch` 流。
- **nginx 上传**：`client_max_body_size 0` + `proxy_request_buffering off`，否则大文件先落 nginx 临时盘。

## 4. 发布

`git push` main → webhook（mf01 `~/webhook`）→ `projects/netdisk.sh`：

1. `node tools/check-web.js` + `go vet` + `go test`；
2. `GOOS=linux go build`（mf01 上 Go 在 `~/.local/go/bin`）；
3. 静态站 `rsync -a --delete web/ → ~/zhai-demo/nginx/html/netdisk/`（排除 `vendor/` 的 `.map`、`node_modules`；
   `web/` 先经 `inject_build_id` 注入 build-id，再跑 `node tools/precompress-web.js` 生成 `.gz`）；
4. vhost `rsync deploy/xiaozhai/90-netdisk.conf → conf.d/` + `nginx -t` + reload；
5. `systemctl --user restart xdrive`（unit 在 `deploy/xiaozhai/xdrive.service`）；
6. 线上自校验：`/api/healthz`、`/`、`/sw.js` 的 build-id 一致。

手工兜底：`pwsh tools/deploy.ps1`（本机交叉编译 + scp + 重启 + 核对）。
