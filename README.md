# 云匣 XDrive

> 个人网盘：**类 Windows 资源管理器的网页端** + 由 **XShell 托管的专有插件（带本机进程）** 提供后端（本地磁盘 / SeaweedFS / 腾讯云 COS）。
> 零构建纯静态前端 + 纯 stdlib Go 后端；站点只发静态资源，后端插件由壳按 manifest 声明下载、校验、启动。
>
> **2026-12-03 起**：站点是**纯静态**的（没有 `/api`）；后端是 XShell 按 `x_shell.svc` 声明托管的本机插件。
> 浏览器里打开只会看到界面和「请在 XShell 中使用」；安装/启动/停止/校验全部由壳负责。

线上：**<https://netdisk.xiaochengxu.dev>**（纯静态；插件与前端同源发布在 `/plugin/xdrive-server.exe`）
本机开发：**<http://127.0.0.1:13002/>**（`go run ... -web ../web`，同源、不需要壳）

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
| 批量下载 | 选中 N 项 → 流式 ZIP；XShell 里改走 `net.download` 逐个落盘（短签名 URL） |
| 部分类型预览 | 图片（缩放/旋转）、视频/音频（Range 拖动）、PDF、文本/代码、Markdown |
| 断网也能看目录 | 最近浏览过的目录列表落 localStorage，离线/连不上服务器时**只读**打开并显示缓存时间 |
| 账户与本机 | 右上角「⋯」：退出登录、清空本机缓存、关于（版本/存储后端/构建号/缓存条数） |
| 首启即用 | 没有 `config.json` 也能起：壳启动插件 → 壳内**免密直接进**（XShell ≥ 0.7，manifest 声明 `auth:"shell"`）→ Bearer 会话；老壳回落「设一次访问密码」 |
| 三后端一个接口 | `Driver`：`local`（磁盘）/ `s3`（SeaweedFS、COS 同一实现，差别只在 endpoint/region/path_style） |
| 安全 | 密码哈希/会话密钥/存储凭据只在本机；`/api/*` 全鉴权、Bearer/Cookie 双认、路径逃逸拦截、ZIP 条目防穿越 |

## 形态

```text
https://netdisk.xiaochengxu.dev      香港静态站：HTML/CSS/JS + manifest + /plugin/xdrive-server.exe
        │
        │ 页面请求 https://svc.localhost/xdrive/api/…（壳流式转发，不缓冲大文件）
        ▼
XShell（bridge 0.5）── 下载/校验/确认 → 启动 → 健康检查 → 关窗停止
        │
        ▼
xdrive-server.exe（用户本机；壳分配端口，只绑 127.0.0.1）
   └─ Driver: local | s3(SeaweedFS) | s3(COS)
```

- **站点**由 webhook 流水线 `rsync` 到香港 `/srv/sites/xiaochengxu/netdisk/current`，push 即发布。
- **插件**由壳按 manifest 的 `x_shell.svc` 声明下载（同 origin、sha256 校验）并托管；端口不进页面/日志。
- 契约：[docs/API.md](docs/API.md)（HTTP）、[docs/PLUGIN.md](docs/PLUGIN.md)（插件形态）、
  [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)（决策）。

## 快速开始（本机）

```powershell
# 1) 无配置自举（模拟插件首启；浏览器开 http://127.0.0.1:13002/ 会自动进 setup）
go -C server run ./cmd/xdrive -addr 127.0.0.1:13002 -data ../.devdata/data -state ../.devdata/state

# 2) 或者带 dev 配置 + 同源前端（推荐本地开发）
go -C server run ./cmd/xdrive -config ../deploy/xdrive/config.dev.json -web ../web -seed
```

首次跑没有密码时：`/api/healthz` 报 `setupRequired: true`，页面会让你设一次访问密码，
哈希落在 `<state>/auth.json`（0600）。临时调试也可以设环境变量 `XDRIVE_PASSWORD`（每次启动都要带，不写盘）。
在 XShell 里（插件形态 + manifest 声明 `auth:"shell"`）则不需要密码：壳用 `XSHELL_SVC_PUBKEY` 交付公钥、
转发时注入 `X-Shell-Session` 票据，`healthz.trusted:true` 直接进主界面。

**前后端分开跑（调试用）**：

```powershell
# 后端（local 驱动，示例数据，127.0.0.1:8791）
go -C server run ./cmd/xdrive -config ../deploy/xdrive/config.dev.json -seed

# 前端（另开一个终端，http://127.0.0.1:8787/，/api 反代到 8791）
powershell -NoProfile -ExecutionPolicy Bypass -File tools/serve.ps1
```

或者一条命令：`powershell -NoProfile -ExecutionPolicy Bypass -File tools/dev.ps1`（起后端 + 静态站，自动 seed）。

在**浏览器**里打开线上静态站没有后端：页面会明说「网盘后端由 XShell 托管的本机插件提供」。
要用一个别的后端调试，加 `?api=127.0.0.1:8791` 或到「⋯ → 后端地址…」里改。

## 登录与配置

- **密码**：首启由页面设置；之后在插件 state 目录 `<state>/auth.json`（0600）。轮换 = 删掉该文件后重启插件（会重新进 setup）。
- **会话**：跨站（`netdisk… → svc.localhost`）用 Bearer token；同源开发用 `xd_sid` Cookie；重启插件后旧 token 失效。
- **驱动**：插件默认 `local`（数据在 `{appdata}/xdrive`）。SeaweedFS / COS 需要在插件启动参数里加
  `-config config.json`（凭据只放本机 600 文件）；manifest 目前只声明 local，S3 是后续能力。
- **端口/数据目录**：都由壳分配/传入（`-addr 127.0.0.1:{port}`、`-data {appdata}/xdrive`），用户不用管。

## 目录

```text
server/          Go 服务端（纯 stdlib；cmd/xdrive + internal/{api,auth,config,driver,model,pathutil,share}）
web/             纯静态前端（index.html + js/*.js + css/app.css + vendor/xui + sw.js + manifest）
  plugin/        发布时现场编译的 xdrive-server.exe（不进 git）
docs/            架构 / API / 插件形态 / XShell 应用生命周期 / 本地缓存契约
deploy/          本地开发配置 + mf01 旧形态参考（systemd/nginx 已不参与线上）
tools/           本地服务、门禁、mock API、部署兜底
```

## 在 XShell 里装

1. XShell 面板 → 安装应用 → `https://netdisk.xiaochengxu.dev/` → 批准
   `net.download`、`fs.dir.request`、`svc.local`（最后一项会单独红字说明：允许在本机运行本应用的专有插件）。
2. 登录页点「启用插件」→ 壳下载插件并校验 sha256 → 原生确认框显示完整命令行 → 启动。
3. 设置访问密码 → 进入；之后每次打开应用，壳按 `startOnOpen` 自动拉起插件（关窗即停）。

- **卸载 ≠ 删文件**：壳卸载只清本机（权限、保存目录授权、Cookie/localStorage、WebView2 分区），
  数据在你配的存储上；重装后登录即可看到全部内容。
- 插件更新跟着站点发布（manifest 里的 sha256 变了）→ 壳会要求重新确认一次，不会静默换二进制。
- 分享链接（`/s/<token>`）是公网语义；本机后端模式下只存在于壳内，页面隐藏分享入口。

> 为什么网盘是「纯静态 PWA + 壳托管插件」而不是公网常驻后端：见 [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md)；
> 安装/配置/更新/卸载/插件的完整用户故事：见 [docs/XSHELL-APP-LIFECYCLE.md](docs/XSHELL-APP-LIFECYCLE.md)。

## License

MIT
