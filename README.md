# 云匣 XDrive

> 个人网盘：**类 Windows 资源管理器的网页端** + 可接 **本地磁盘 / SeaweedFS / 腾讯云 COS** 的服务端。
> 零构建纯静态前端 + 纯 stdlib Go 后端；能装进 [XShell](../XShell) 托盘当远程 PWA 用。
>
> **2026-12-02 起**：静态前端发布到香港 `https://netdisk.xiaochengxu.dev`；Go 后端改为**可选插件**，
> 下载与说明在 <https://plugins.xiaochengxu.dev/plugins/xdrive-server/>。不启动插件时前端只能浏览静态界面。

线上：**<https://netdisk.xiaochengxu.dev>**（需要登录；密码在 mf01 的 `~/xdrive/INITIAL-PASSWORD.txt`，改完请删掉）
生产存储：**mf01 上的专用 SeaweedFS**（`xdrive-seaweedfs` 容器，S3 网关只绑 `127.0.0.1:18333`，数据在 `~/xdrive/seaweedfs-data`）。

![线上：详情列表](.screenshots/43-live-list-final.png)

| | |
|---|---|
| ![预览 Markdown](.screenshots/24-markdown-real.png) | ![删除确认](.screenshots/26-delete-real.png) |
| ![回收站](.screenshots/28-trash-real.png) | ![自检台](.screenshots/00-selftest.png) |
| ![分享页（文件夹）](.screenshots/55-share-page.png) | ![加密分享](.screenshots/57-share-locked-private.png) |

---

## 它解决什么

| 需求 | 落地方式 |
|---|---|
| 用起来像 Windows 资源管理器 | 详情列表（名称/修改时间/类型/大小）+ 缩略图网格、面包屑、前进后退、状态栏、右键菜单、F2 重命名、Delete 删到回收站 |
| 拖进来就上传 | 从资源管理器拖**文件或文件夹**进页面，目录结构原样保留（`webkitGetAsEntry` 递归），8 MiB 分片、断点续传、并发 3 |
| 拖一下就移动 | 拖选中项到文件夹行 / 面包屑 / 侧栏「我的云盘」→ 服务端 `move`（同驱动零拷贝，S3 用 copy+delete） |
| 复制粘贴 | Ctrl+C/X → Ctrl+V；也支持把资源管理器里的文件 Ctrl+V 到页面直接上传 |
| 批量下载 | 选中 N 项 → 一次请求拿到**流式 ZIP**（可取消、有进度）；XShell 里改走 `net.download` 直接落盘 |
| 部分类型预览 | 图片（缩放/旋转）、视频/音频（Range 拖动）、PDF、文本/代码、Markdown |
| 断网也能看目录 | 最近浏览过的目录列表落 localStorage，离线/连不上服务器时**只读**打开并显示缓存时间；恢复网络自动刷新（写操作提示需要联网） |
| 账户与本机 | 右上角「⋯」：退出登录（吊销会话 + 清本机数据）、清空本机缓存、关于（版本/存储后端/构建号/缓存条数） |
| 分享链接（只读） | 文件/文件夹右键 →「创建分享链接…」：可选有效期（1 小时/1 天/7 天/永久）+ 访问密码；公开页 `https://…/s/<token>` 服务端渲染、零外链、目录可逐层浏览；随时可改期/改密码/撤销（立刻生效） |
| 本机缓存（可选） | XShell v0.4+ 里可绑定 `xdrive-locald`：看过的文本/图片/PDF 在**本机**留一份只读缓存，第二次秒开、断网也能看；单文件 ≤32 MiB、LRU 上限 2 GiB，可一键清空（见 [docs/LOCALCACHE.md](docs/LOCALCACHE.md)） |
| 三后端一个接口 | `Driver`：`local`（磁盘）/ `s3`（SeaweedFS、COS 同一实现，差别只在 endpoint/region/path_style） |
| 安全 | 会话签名 Cookie、`/api/*` 全鉴权、CSRF 头、路径逃逸拦截、ZIP 条目名防穿越、凭据只在服务器上 |

## 形态

```
浏览器 / XShell(WebView2)
   │ https://netdisk.xiaochengxu.dev      （香港 nginx → frps → mf01 zhai-demo-router）
   ├─ /       静态站（纯 HTML/CSS/JS，零构建，发布到 ~/zhai-demo/nginx/html/netdisk/）
   └─ /api/   → 127.0.0.1:13002（xdrive.service，Go 单二进制）
                     └─ Driver: local | s3(SeaweedFS) | s3(COS)
```

- **发布**：`git push` main → webhook 流水线（`xiaochengxu-dev/webhook: projects/netdisk.sh`）→ 门禁（check-web + go vet + go test）→ 交叉编译 → 注入 build-id → rsync + systemctl restart → 公网自校验。
- **手工兜底**：`powershell -NoProfile -ExecutionPolicy Bypass -File tools/deploy.ps1`。
- 详细决策见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)，接口契约见 [docs/API.md](docs/API.md)。

## 快速开始（本机）

**插件形态（一条命令，推荐）**：服务器顺带把前端也发出来，打开一个地址就是完整网盘。

```powershell
go -C server run ./cmd/xdrive -config ../deploy/xdrive/config.dev.json -web ../web -seed
# 浏览器打开 http://127.0.0.1:13002/  —— 同源，不需要 CORS，也不用另起静态站
```

打包好的插件二进制用法相同：`xdrive-server -config config.json -web <前端目录> -addr 127.0.0.1:13002`。

**前后端分开跑（调试用）**：

```powershell
# 后端（local 驱动，示例数据，127.0.0.1:8791）
go -C server run ./cmd/xdrive -config ../deploy/xdrive/config.dev.json -seed

# 前端（另开一个终端，http://127.0.0.1:8787/）
powershell -NoProfile -ExecutionPolicy Bypass -File tools/serve.ps1
```

或者一条命令：`powershell -NoProfile -ExecutionPolicy Bypass -File tools/dev.ps1`（起后端 + 静态站，自动 seed）。

云端只发静态站时（`https://netdisk.xiaochengxu.dev`），页面没有 `/api` 代理：
登录页底部「后端服务地址…」或右上角「⋯ → 后端服务…」可以指向本机插件地址；
也可以在地址后加 `?api=127.0.0.1:13002`。注意 https 页面不能直接访问本机 http 端口，
所以更推荐上面的插件形态（同源）。

首次跑没有配置时，后端会提示生成密码哈希：

```powershell
$p = '你的密码'; ( [BitConverter]::ToString( [Security.Cryptography.SHA256]::Create().ComputeHash(
      [Text.Encoding]::UTF8.GetBytes($p) ) ) -replace '-','' ).ToLower()
# 把结果填进 deploy/xdrive/config.dev.json 的 auth.password_sha256
```

## 登录与配置

生产配置在 mf01：`~/.config/xdrive/config.json`（600）。三个驱动只改这一段：

```jsonc
// 本地磁盘
{ "driver": "local", "local": { "root": "/home/boyce/xdrive/data" } }

// SeaweedFS（path-style S3 网关）
{ "driver": "s3", "s3": { "endpoint": "http://127.0.0.1:18333", "region": "us-east-1",
  "bucket": "xdrive", "path_style": true, "access_key": "…", "secret_key": "…" } }

// 腾讯云 COS（S3 兼容口，virtual-host 风格）
{ "driver": "s3", "s3": { "endpoint": "https://cos.ap-guangzhou.myqcloud.com", "region": "ap-guangzhou",
  "bucket": "<bucket>-<appid>", "path_style": false, "access_key": "…", "secret_key": "…" } }
```

改完 `sudo systemctl restart xdrive`，`curl -s 127.0.0.1:13002/api/healthz` 看 `driver` 字段。
凭据不要进仓库（`deploy/xdrive/config.example.json` 只有占位）。

> 线上当前就是 `driver: "seaweedfs"`（S3 网关 `127.0.0.1:18333`，bucket `xdrive`），已用 `tools/smoke-s3.sh` 跑过 20/20
> （分片上传、sha256 一致、Range 206、ZIP 条目名、目录软删/恢复/彻底删除）。
> 换 COS 只改这一段 + 重启；`tools/smoke-s3.sh <base>` 同样能验收（`XDRIVE_SMOKE_PASSWORD` 传密码）。

## 目录

```text
server/          Go 服务端（纯 stdlib；cmd/xdrive + internal/{api,auth,config,driver,model,pathutil}）
web/             纯静态前端（index.html + js/*.js + css/app.css + vendor/xui + sw.js + manifest）
docs/            架构决策 / API 契约 / XShell 应用生命周期 / 本地扩展与端口治理 / 本机缓存契约
deploy/          mf01 vhost、systemd unit、安装脚本、配置模板
tools/           本地服务、门禁、mock API、部署兜底
```

## 部署形态（2026-12 起）

| 形态 | 谁在跑 | 怎么打开 |
|---|---|---|
| **插件（推荐）** | 本机 `xdrive-server -web <前端目录>`，同一个二进制既发 API 又发前端 | `http://127.0.0.1:13002/`（同源，登录即用） |
| 云端静态页 | 香港只发前端（`https://netdisk.xiaochengxu.dev`） | 需要本机插件：登录页「后端服务地址…」指向本机，或直接用插件地址打开 |
| 服务器托管（旧） | mf01 `xdrive.service` + SeaweedFS | 需要香港把 `/api/`、`/s/` 反代回 mf01（当前没有开） |

> 细节与截图见 [docs/PLUGIN.md](docs/PLUGIN.md)；为什么 https 页面不能直接连本机 http 也写在那里。

## 在 XShell 里装

浏览器打开线上地址 → 地址栏「安装」；或在 XShell 托盘面板「安装应用」填 `https://netdisk.xiaochengxu.dev/`，
批准 `net.download` / `fs.dir.request` 两项权限。壳内批量下载会走 `net.download` 落盘。

- **卸载 ≠ 删文件**：壳卸载只清本机（权限、保存目录授权、Cookie/localStorage、WebView2 分区），
  **数据在你配的存储上，一个都不会少**；重装后登录即可看到全部内容。
- **壳侧更新会自动查**：v0.4.1 起壳在启动 5 分钟后、之后每 24h 拉一次 manifest；
  只有「新增权限/hosts 变化」才会在应用图标上打强调色点，点「检查更新」走重审批。
- 站点自身的更新（build-id + Service Worker）是全自动的。

> 为什么网盘是「远程 PWA + 可选本机插件」而不是壳内嵌应用：见 [docs/ARCHITECTURE.md §1](docs/ARCHITECTURE.md)。
> 安装/配置/更新/卸载/插件/本地扩展的完整用户故事：见 [docs/XSHELL-APP-LIFECYCLE.md](docs/XSHELL-APP-LIFECYCLE.md)；
> 本地扩展（`svc.local` + `svc.localhost`）与端口治理：见 [docs/XSHELL-LOCAL-APP.md](docs/XSHELL-LOCAL-APP.md)。

## License

MIT
