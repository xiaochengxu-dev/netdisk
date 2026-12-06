# 云匣 XDrive · 架构与决策

> 最后核对：2026-12-03。来源：`xshell/docs/插件开发指南.md`（词汇）、`xshell/docs/xshell-v0.5-本机服务直连.md`、本仓 `docs/API.md` v1.2。
> 先读这一页：只有「为什么这么定」和「东西落在哪」，接口见 [API.md](./API.md)。

线上：**https://netdisk.xiaochengxu.dev**（纯静态站）。后端是 **XShell 托管的专有插件**；
浏览器里没有 `/api` 是设计——要存取文件，必须装进 XShell 并启用插件。

---

## 0. 一句话

**网盘 =「存储 + 服务端 + 类资源管理器前端」三层。** 前端是纯静态 PWA；服务端是用户本机的一个插件进程，
由 XShell 按 manifest 声明下载/校验/启动/停止；页面经 `https://svc.localhost/xdrive/api` 直连（壳流式转发）。
三种存储（本地磁盘 / SeaweedFS / 腾讯云 COS）在插件里用同一个 `Driver` 接口抹平。

```
浏览器 / XShell(WebView2)
   │  https://netdisk.xiaochengxu.dev      香港静态站：HTML/CSS/JS，没有后端
   │  https://svc.localhost/xdrive/api/…   XShell 内：壳把请求流式转发到插件 loopback 端口
   ▼
xdrive-server.exe（用户本机；端口由壳分配，只绑 127.0.0.1）
   └─ Driver: local | s3(SeaweedFS) | s3(COS)
```

- **静态站**：webhook 流水线 rsync 到香港 `/srv/sites/xiaochengxu/netdisk/current`，push 即发布；
  插件二进制随站点一起发布（同 origin，manifest 里给 sha256）。
- **插件**：`x_shell.svc` 声明（bridge 0.5）；生命周期归壳，应用窗口关 → 进程收；端口不进页面/日志。
- **站点不反代 `/api`、不跑常驻后端**——依据见私有仓 `ops/decisions/0004-static-apps-shell-managed-plugins.md`。

## 1. 为什么不是「页面内插件」

| 诉求 | 页面插件能吗 | 网盘实际做法 |
|---|---|---|
| 拖进来一个 3 GB 文件夹 | 不能（浏览器内存） | 插件按 8 MiB 分片接收，落存储驱动 |
| COS / SeaweedFS 凭据 | 绝不能进页面 | 插件本机：`config.json`（0600）内联，或只写 `s3.cred_target` 让插件用 `CredReadW` 从 Windows 凭据管理器取 |
| 删除要进回收站、可恢复 | 不能持久 | 插件 `.trash/<ts>/` 软删 + sidecar |
| 批量下载 100 个文件 | 不能（100 次弹窗） | 插件流式 ZIP，一次请求 |
| 别人访问不到我的盘 | 页面里无鉴权模型 | 插件会话（Bearer / Cookie），`/api/*` 全鉴权 |
| 本机磁盘 / 私有存储 | 不能 | 插件 `Driver`：`local` / `s3` |

所以它是「**壳托管的专有插件（带本机进程）**」，不是页面里跑的一段 JS；壳负责的只有传输（`svc.localhost`）与生命周期（`svc.*`）。

## 2. 存储：一个接口，三种后端

```go
type Driver interface {
    Name() string
    List(ctx, path string) ([]Entry, error)     // 单层，靠 delimiter 语义
    Stat(ctx, path string) (*Entry, error)
    Mkdir(ctx, path string) error
    Open(ctx, path string, off, n int64) (io.ReadCloser, error) // 支持 Range
    Create(ctx, path string, r io.Reader, size int64) error
    Move(ctx, from, to string) error            // rename / 剪切
    Copy(ctx, from, to string) error
    Delete(ctx, path string) error
    Trash(ctx, path string) (string, error)     // 软删，返回回收站路径
    Restore(ctx, trashPath, to string) error
    Walk(ctx, path string, fn func(Entry) error) error // 搜索 / 打包用
}
```

| 驱动 | 实现 | 用在哪 |
|---|---|---|
| `local` | `os` + `filepath`，数据根默认 `{appdata}/xdrive` | 本机存储、开发、验收 |
| `s3` | 自研 SigV4（纯 stdlib），path-style / virtual-host 两种寻址 | **SeaweedFS** 与 **腾讯云 COS**（S3 兼容口） |

- SeaweedFS 与 COS 共用同一个 `s3` 驱动：差别只在 `endpoint / region / path_style / bucket`。
- 凭据**永远不进仓库、不进前端、不进日志**：本仓只有 `deploy/xdrive/config.example.json` 占位；
  真值由用户在插件本机填写（或 `XDRIVE_*` 环境变量），或只给 `s3.cred_target` 让插件从
  Windows 凭据管理器取（`CredReadW`，密钥不落文件）。
  `D:\xiaozhai.dev\qcloud\cred\*` 里的凭据包装器**本仓一律不读取、不复制**。
- 回收站软删：S3 无重命名，`Trash` 退化为「拷到 `.trash/<ts>/…` + 删源」，同驱动内完成。
- 大文件：8 MiB 分片顺序上传，落 `.uploads/<id>.part`，`finish` 时原子 rename/put；
  断线可 `GET /api/upload/status` 续传。

## 3. 鉴权

单用户（个人网盘）起步：

- **首启**：没有 `config.json` 也能启动——自举会话密钥到 `<data>/state/`，`/api/healthz` 报 `setupRequired: true`；
  `POST /api/setup {password}` 只在未设密码时可调用一次（之后 403），成功后直接返回 token。
- **登录**：`POST /api/login {password}` → 返回 `token`（HMAC 签名，`v1.<exp>.<nonce>.<mac>`），
  同时按同源设置 `xd_sid` Cookie（`HttpOnly; Secure; SameSite=Strict; Max-Age=2592000`）。
- **跨站**（`netdisk… → svc.localhost`）用 `Authorization: Bearer <token>`；同源可继续用 Cookie。
- `/api/*` 除 `login` / `setup` / `healthz` 外**全部**要会话；错误统一 `401 {"error":{"code":"EAUTH"}}`。
- 登录/设置失败限速：同 IP 5 次/5 分钟 → 429。
- 媒体预览用 `GET /api/link` 换短签名 URL（`<video>` 带不了 header）。
- 会话密钥、密码哈希只在本机插件目录；轮换 = 改 state + 重启插件。
- ZIP 里没有路径穿越（条目名 `Clean` 后必须仍在目标子树内）。

### 3.1 分享链接（只读）

分享是给某个路径发一张**只读门票**：记录在 `state/shares.json`（0600、原子写、进程内 mutex），
公开端点在 `/s/<token>/…`，与 `/api/*` 分离（不读会话、无写操作、路径必须落在分享根内），
可选密码与有效期，撤销/过期立刻失效。

> **本机后端模式下分享没有对外意义**：`/s/…` 只存在于壳内的 `svc.localhost`。
> 前端在插件模式隐藏分享入口；代码保留，等哪天需要对外分享再按决策 0004 的推翻条件另立后端。

## 4. 端口与地址

| 现象 | 真相 |
|---|---|
| 「本地运行要开端口」 | 只有开发时才关心（静态站 8787 / API 8791）；线上不经过这两个口 |
| 插件端口要不要用户记 | **不要**。壳 `bind 127.0.0.1:0` 分配，页面只见 `https://svc.localhost/xdrive` |
| 端口冲突 | 不存在：壳每次分配新端口，端口不进配置/日志/截图 |
| 旧方案 `<app>.localhost` / `app.local` | 未采用；实际落地是 `svc.localhost/<id>`（见 v0.4/v0.5 契约） |

## 5. 验收口径

| 编号 | 断言 | 怎么验 |
|---|---|---|
| A1 | 静态站 200；manifest 声明 `svc.local`；浏览器里显示「需要在 XShell 中使用」 | 线上 curl + 浏览器 |
| A2 | 壳内：安装插件 → 启动 → 设密码 → 登录 → 列出目录 → 进文件夹/回退 | 真壳实测 |
| A3 | 拖入「文件 + 文件夹（含子目录）」→ 目录结构完整落插件存储 | 真壳 + 本机 `find` |
| A4 | 拖拽移动 / Ctrl+C Ctrl+V 复制到当前目录 | 真壳实测 |
| A5 | 框选 + Ctrl/Shift 多选，右键菜单：打开/重命名/删除/下载/复制/剪切/粘贴/属性 | 真壳实测 |
| A6 | 图片/视频/音频/PDF/文本/Markdown 预览；视频拖进度（Range 206） | 真壳实测 |
| A7 | 选中 N 个文件 → 单个 ZIP 流，中断可续 | 真壳 + `curl -I` |
| A8 | 删除进回收站，可恢复/彻底删除 | 真壳实测 |
| A9 | 三种驱动切换只改插件 config：local / seaweedfs / cos | `/api/healthz` 看 driver |
| A10 | 批量下载走 `net.download` 落盘，不触发页面下载拦截 | 真壳实测 |
