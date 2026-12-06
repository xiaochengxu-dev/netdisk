# AGENTS.md · 云匣 XDrive

> 打开本仓先读这一页。定位与决策见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)，接口契约见 [docs/API.md](docs/API.md)。
> 本仓是**公开仓库**，`git push` main = 发布到 <https://netdisk.xiaochengxu.dev>（webhook 流水线）。任何提交都等于公开发布。

## 0. 红线

1. **凭据不进仓库**：COS / SeaweedFS 的 SecretId/SecretKey、密码哈希、会话密钥，只在该插件的本机
   state 目录（`{appdata}` / `<state>/auth.json`，0600）或用户自己的 `config.json` 里。
   仓库只有 `deploy/xdrive/config.example.json` 占位。
2. **不读 `D:\xiaozhai.dev\qcloud\cred\`**：那是 Windows 凭据管理器的唯一入口，agent 不读取、不复制、不打印。
3. **路径安全**：所有出入参路径必须 `path.Clean` + 校验仍在根内；ZIP 条目、`Content-Disposition` 都要防注入。
4. **前端零外链**：不 CDN、不 google fonts、不 telemetry。XUI 与图标全部本地。
5. **`/api/*` 全鉴权**（除 `login` / `setup` / `healthz`）；写请求必须带 `X-XD-Request: 1`。

## 1. 形态

```text
server/            Go 单二进制（纯 stdlib，无第三方依赖）：只发 /api，由 XShell 按 manifest 托管
web/               纯静态 PWA（零构建）：发布到香港静态站；plugin/ 里放随站发布的 xdrive-server.exe
deploy/            本地开发配置 + mf01 旧形态参考（systemd/nginx 已不参与线上）
tools/             本地开发脚本、门禁、mock API
docs/              架构、API、插件形态、XShell 本地应用协议
```

站点是**纯静态**的：没有 `/api` 反代，也不跑常驻后端；后端生命周期归 XShell（bridge 0.5）。

## 2. 命令

| 动作 | 命令 |
|---|---|
| 后端跑起来（本地 dev，local 驱动 + 自带前端） | `go -C server run ./cmd/xdrive -config ../deploy/xdrive/config.dev.json -web ../web -seed` |
| 无配置自举（模拟插件首启） | `go -C server run ./cmd/xdrive -addr 127.0.0.1:8791 -data ../.devdata/data -state ../.devdata/state` |
| 后端测试 / 静态检查 | `go -C server test ./...` / `go -C server vet ./...` |
| 打 Windows 插件（发布用） | `$env:GOOS='windows'; $env:CGO_ENABLED='0'; go -C server build -trimpath -buildvcs=false -ldflags "-s -w" -o ..\web\plugin\xdrive-server.exe ./cmd/xdrive` |
| 打包 Linux 二进制（旧形态参考） | `go -C server build -o ../build/xdrive ./cmd/xdrive`（`GOOS=linux GOARCH=amd64 CGO_ENABLED=0`） |
| 静态站 | `powershell -NoProfile -ExecutionPolicy Bypass -File tools/serve.ps1`（8787，`/api` 反代 8791，仅开发） |
| 前端门禁 | `node tools/check-web.js`（语法 + manifest + 引用 + 零外链 + sw VERSION） |
| 静态预压缩 | `node tools/precompress-web.js`（发布流水线在 inject 之后跑） |
| 一键本地联调 | `powershell -NoProfile -ExecutionPolicy Bypass -File tools/dev.ps1` |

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
- **XShell 里页面下载会被拦截**：检测到 `window.XSHELL` 时批量下载走 `net.download` + 短签名 URL，否则走 `fetch` 流。
- **跨站不能用 Cookie**：`netdisk… → svc.localhost` 用 Bearer token；`<video>/<img>/<iframe>` 带不了 header，
  必须走 `GET /api/link` 的短签名 URL。
- **插件模式的配置/凭据**：插件由壳启动、只传 `-data`/`-state`，所以 `config.json` 放
  `apps/<app_id>/data/xdrive/config.json`（插件会读）。切 COS 时 `config.json` 里**只写
  `s3.cred_target`**（Windows 凭据管理器的通用凭据目标名），密钥由插件用 `CredReadW` 取，
  不落文件、不进 argv/环境变量/日志；读不到就启动失败，不静默回落。
  **`D:\xiaozhai.dev\qcloud\cred\` 一律不读**（见 §0 红线 2）。
- **状态目录别落到 home**：`-data` 给了数据根却没给 `-state` 时，state 必须是
  `<dir(data)>/state`（0.3.7 起）；≤0.3.6 会甩到 `<home>/xdrive/state`，重启后所有 App
  共用一份 `session_secret`/`auth.json`/`shares.json`（2026-12-06 实测踩到）。
- **应用图标只有一份源**：`web/icons/favicon.svg`（32 网格 / 圆角 7 / 实色 `#FF7A45` / 墨 `#14161A`），
  `tools/gen-icons.ps1` 从同一套几何出 `icon-192` / `icon-512` / `icon-maskable-512`——**别手改 PNG**，
  重跑一次就覆盖。图形用深墨不用白：白在品牌橙上只有 2.0:1，墨色是 6.4:1（2026-12-04 从白描边改的，
  四个应用里只有云匣这么画过）。门户卡片 `www/assets/icons/netdisk.png` 是 `web/icons/icon-512.png` 的
  同一字节拷贝，改图标要一起换（跨仓清单见根仓 `AGENTS.md` §3）。口径、居中阈值与反例见
  `.github/docs/icon-spec.md`；改完在根仓跑 `node tools/icon-check.mjs`。

## 4. 发布

`git push` main → webhook（mf01 `~/webhook`）→ `projects/netdisk-static.sh`：

1. `node tools/check-web.js` 前端门禁；
2. 交叉编译 Windows 插件（`GOOS=windows`，Go 在 mf01 的 `~/.local/go/bin`）→ `web/plugin/xdrive-server.exe`，
   把 sha256 写回 `web/manifest.webmanifest` 的 `x_shell.svc` 声明；
3. **合并同源 CSS**（部署期，源文件不动）→ `inject_build_id`（同时给 manifest 图标加 `?v=`）→ 预压缩
   → 香港 `/srv/sites/xiaochengxu/netdisk/current`；
4. 公网自校验 `/`、`/manifest.webmanifest`、`build.json`、插件文件 200。

> 看到线上只有一个 `<link rel=stylesheet>` 不是样式丢了：8 个 CSS 会被合成
> `bundle/css-assets-*.css`。改 `web/css/*` 照旧，合并发生在发布时（`bundle_same_origin_css`）。

站点是**纯静态**的：线上没有 `/api`，后端只由 XShell 按 manifest 声明下载并托管（bridge 0.5）。

