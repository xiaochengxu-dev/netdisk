# 云匣 XDrive · 架构与决策

> 先读这一页。这里只有「为什么这么定」和「东西落在哪」，具体接口见 [API.md](./API.md)。

线上地址：**https://netdisk.xiaochengxu.dev**（静态站 + `/api/` 反代到 mf01 上的 Go 服务）。

---

## 0. 一句话

**网盘不是一个页面，而是「存储 + 服务端 + 类资源管理器前端」三层。** 所以它不做成 music-player 那种页面内插件，
而是做成 **远程 PWA（可装进 XShell 托盘）+ mf01 上的哑服务端**；前端所有操作都落在 HTTP API 上，
三种存储（本地磁盘 / SeaweedFS / 腾讯云 COS）在服务端用同一个 `Driver` 接口抹平。

```
浏览器 / XShell(WebView2)
   │  https://netdisk.xiaochengxu.dev
   ▼
香港 nginx(泛域证书) ──1080p──► frps 20072 ──tcp──► mf01 zhai-frpc ──► zhai-demo-router :8088（按 Host 分发）
                                                                     ├─ /            → ~/zhai-demo/nginx/html/netdisk/（静态）
                                                                     └─ /api/        → 127.0.0.1:13002（xdrive.service）
                                                                                             └─ Driver: local | s3(seaweedfs) | s3(cos)
```

- **静态站**由 webhook 流水线 `rsync` 到 `~/zhai-demo/nginx/html/netdisk/`，push 即发布，和 music-player 同规格。
- **服务端**是 mf01 上的 `xdrive.service`（Go 单二进制，用户 `boyce`，只绑 `127.0.0.1:13002`，不对外开端口）。
- **新子域不改 DNS / 不改香港 / 不改 frp**：`*.xiaochengxu.dev` 泛域已经指向香港，只改 mf01 的 router 配置（本仓 `deploy/xiaozhai/90-netdisk.conf`）。

## 1. 为什么不是「插件」

music-player 的插件（`web/plugins/<id>/`）解决的是**取流适配**：页面里跑一段 JS，把「搜索/解析/playable URL」
映射到不同音源。它不需要服务端权限、不需要持久化、不碰文件系统。

网盘要的东西插件给不了：

| 诉求 | 插件能吗 | 网盘实际做法 |
|---|---|---|
| 拖进来一个 3 GB 文件夹 | 不能（浏览器内存） | 分片直传服务端，落存储驱动 |
| COS / SeaweedFS 凭据 | 绝不能进页面 | 只在 mf01 的 `~/.config/xdrive/config.json`(600) / systemd EnvironmentFile |
| 删除要进回收站、可恢复 | 不能持久 | 服务端 `.trash/<ts>/` 软删 |
| 批量下载 100 个文件 | 不能（100 次弹窗） | 服务端流式 ZIP，一次请求 |
| 别人访问不到我的盘 | 页面里无鉴权模型 | 服务端会话签名 Cookie，`/api/*` 全鉴权 |

所以：**前端是 XShell 的「远程 PWA」，后端是 mf01 的服务。** 插件位留给「存储后端适配器」这种真正需要热插拔的东西
（`Driver` 接口已经按这个粒度切好，将来加 WebDAV/S3-兼容第三方只加一个 driver 文件）。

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
| `local` | `os` + `filepath`，数据根默认 `~/xdrive/data` | 本机开发、mf01 兜底、验收 |
| `s3` | 自研 SigV4（纯 stdlib），path-style / virtual-host 两种寻址 | **SeaweedFS**（`http://127.0.0.1:8333`）与 **腾讯云 COS**（`https://cos.<region>.myqcloud.com` 的 S3 兼容口） |

- SeaweedFS 与 COS 共用同一个 `s3` 驱动：差别只在 `endpoint / region / path_style / bucket`，**不是两套代码**。
- 凭据**永远不进仓库、不进前端、不进日志**：本仓只写 `deploy/xdrive/config.example.json` 占位；
  真值由你在 mf01 上手填（或 systemd `EnvironmentFile=~/.config/xdrive/env`，600）。
  `D:\xiaochengxu.dev\qcloud\cred\*` 里的凭据包装器**本仓一律不读取、不复制**（那是 Windows 凭据管理器的唯一入口）。
- 回收站软删：S3 无重命名，`Trash` 退化为「拷到 `.trash/<ts>/…` + 删源」，同驱动内完成，不经过 mf01 中转。
- 大文件：客户端 8 MiB 分片顺序上传，服务端 `.uploads/<id>.part` 落临时文件、`finish` 时原子 rename/put，
  断线可 `GET /api/upload/status` 续传。

## 3. 鉴权

单用户（个人网盘）起步，但会话模型按多用户可扩展设计：

- `POST /api/login {password}` → 校验 `password_sha256`（config，600）→ `Set-Cookie: xd_sid=<HMAC 签名>`：
  `HttpOnly; Secure; SameSite=Strict; Path=/; Max-Age=2592000`。签名内容 `v1.<exp>.<nonce>`，HMAC-SHA256(`session_secret`)。
- `/api/*` 除 `login` / `healthz` 外**全部**要会话；错误统一 `401 {"error":{"code":"EAUTH"}}`。
- 登录失败限速：同 IP 5 次/5 分钟 → 429（内存计数，重启清零，够用）。
- 会话密钥、密码哈希只存在于 mf01 的 config；轮换=改 config + `systemctl restart xdrive`。
- 上传/下载/打包都走同一会话；ZIP 里没有路径穿越（条目名按 `Clean` 后必须仍在目标子树内）。

### 3.1 分享链接（只读，公开地址）

分享不是「另一个网盘」，只是给某个路径发一张**只读门票**：

- 记录落在 `state.dir/shares.json`（0600、原子写、进程内 mutex），token 是 24 字节随机串；
- 公开端点在 `/s/<token>/…`（页面 / meta / download / zip / unlock），和 `/api/*` **完全分离**：
  不读会话、没有任何写操作、路径必须落在分享根内；
- 可选访问密码（只存 `sha256(salt+password)`）与有效期；撤销/过期立刻失效（410/404）；
- nginx 把 `/s/` 和 `/api/` 一起反代到 `127.0.0.1:13002`，公开页 `no-store` + `noindex`；
- 前端只负责「创建/复制/撤销」，公开页由**服务端渲染**（零外链、零 JS 依赖）。

## 4. 端口与本地域名（你问的那个问题）

### 4.1 现状盘点

| 现象 | 真相 |
|---|---|
| `music-player` 文档里出现 `http://localhost:8080/music` | 那是**遗留方案**：外挂 `music-dl.exe web` 引擎的 mf01 时代文档。现在播放器走页面内 `<audio>` + XShell `media.open`（`music://` 协议），**不再需要 8080**。 |
| 「本地运行要开端口」 | 本地开发用 `tools/serve.ps1`（静态站 8787）和 `xdrive`（API 13002）——只用于开发机，**线上不经过这两个口**。 |
| XShell 里加载远程 PWA 要不要本地端口 | **不要**。XShell 的模型是「只认 URL 加载远程 PWA」，WebView2 直连 `https://netdisk.xiaochengxu.dev`，服务端在 mf01。 |

结论：**netdisk 线上形态零本地端口**，`localhost:8080` 这类冲突不会出现在它身上。

### 4.2 但「本地引擎」确实缺一条干净的路

XShell 现有能力里，本机字节流走的是**自定义协议**，不是 HTTP 端口：

```
页面调用 host.media.open({path}) → 壳回 https://music.localhost/m/<media_id>
                                    ↑ wry 的 custom protocol 重写（with_https_scheme(true)）
```

也就是：`<scheme>.localhost` 由 WebView2 内部解析到壳自己注册的处理器，**不监听任何 TCP 端口**，
天然没有「8080 被占」问题，且是 https 安全上下文（PWA / SW / 混合内容都成立）。

所以本地服务的正确形态是把「端口」换成「协议」：

- **v0.4 新增一个通用能力 `app.local`**（建议名）：
  - manifest 声明 `x_shell.local: { "entry": "locald" }`；壳在**启动 App 时**拉起本地可执行文件（同目录/受信任目录），
    由**内核分配**一个临时端口绑 `127.0.0.1:0`（永不冲突），拿到端口后壳把它注册成
    `https://<app_slug>.localhost/` → 反代到该端口；
  - 页面只看到 `https://<app_slug>.localhost/`，**永远不知道端口号，也不需要端口号**；
  - 进程生命周期绑窗口（窗口关 → 进程收），壳审计每次拉起；
  - 端口只是**壳内部实现**，不进 manifest、不进页面、不进日志。
- 这套一旦落地，`music-dl.exe web`、netdisk 的本地 driver、将来的本地转码器都能挂上去：
  从「你自己起个 8080，再去页面里填」变成「装 App 时壳自己起，用协议名访问」。

> 这条已经在 `docs/XSHELL-LOCAL-APP.md` 里写成可实施的能力契约（权限、端口分配、生命周期、审计、验收）；
> 网盘代码侧只依赖 `window.XSHELL` 是否存在，**有没有这个能力都能跑**（远程后端是主路径，本地是加速路径）。

## 5. 验收口径

| 编号 | 断言 | 怎么验 |
|---|---|---|
| A1 | `https://netdisk.xiaochengxu.dev` 200，静态资源 no-cache，`/api/healthz` 200 | 线上 curl + 浏览器 |
| A2 | 登录后能列出目录，双击进文件夹、面包屑可回退 | 浏览器实测 |
| A3 | 从 Windows 资源管理器拖入「文件 + 文件夹（含子目录）」→ 目录结构完整落盘 | 浏览器实测 + 服务端 `find` |
| A4 | 拖拽选中项到文件夹行/面包屑 → 移动成功；Ctrl+C/Ctrl+V → 复制到当前目录 | 浏览器实测 |
| A5 | 框选 + Ctrl/Shift 多选，右键菜单：打开/重命名/删除/下载/复制/剪切/粘贴/属性 | 浏览器实测 |
| A6 | 图片/视频/音频/PDF/文本/Markdown 可预览；视频可拖进度（Range 206） | 浏览器实测 |
| A7 | 选中 N 个文件 → 「下载」→ 单个 ZIP 流，中断可续 | 浏览器 + `curl -I` |
| A8 | 删除进回收站，可在回收站恢复/彻底删除 | 浏览器实测 |
| A9 | 三种驱动切换只改 config：local / seaweedfs / cos | `curl /api/healthz` 看 driver + 线上实测 |
| A10 | XShell 里安装后能下载到本地（`net.download`），不触发页面下载拦截 | XShell 手动验收 |
