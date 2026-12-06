# 插件形态（专有插件 · 带本机进程）

> 最后核对：2026-12-03。来源：`xshell/docs/插件开发指南.md`（词汇）、`xshell/docs/xshell-v0.5-本机服务直连.md`、本仓 `docs/API.md` v1.2。
> 一句话：**站点是纯静态的；后端是 XShell 按 manifest 声明下载、校验、启动的专有插件（带本机进程）**，
> 页面经 `https://svc.localhost/xdrive/api` 直连（壳流式转发，不缓冲大文件）。

## 为什么不是「云端页面 + 本机 API」

| 做法 | 问题 |
|---|---|
| https 页面 `fetch("http://127.0.0.1:13002")` | 混合内容 / 私有网络策略拦截；不是 CORS 能解决的 |
| 云端页面 + 本机插件跨源 | 会话 Cookie 是 `SameSite=Strict`，跨站不带；放宽＝放大 CSRF 面 |
| 浏览器直接打开插件地址 | 用户要记端口、手动启动，不是「应用」 |
| **壳托管的 `svc.localhost`（本方案）** | 页面只认逻辑地址；端口由壳分配；启动/停止/校验都归壳 |

## 安装与使用（真实路径）

1. 在 XShell 里装 `https://netdisk.xiaochengxu.dev/`（manifest 声明 `net.download`、`fs.dir.request`、`svc.local`）。
2. 登录页显示「启用插件」→ 壳按 manifest 的 `x_shell.svc` 声明下载插件
   （`/plugin/xdrive-server.exe`，sha256 在 manifest 里）、显示完整命令行让你确认、然后启动。
3. 页面自动切到 `https://svc.localhost/xdrive/api`；manifest 声明了 `auth:"shell"` 时，XShell ≥ 0.7
   会给插件 `XSHELL_SVC_PUBKEY` 并注入 `X-Shell-Session` 票据，**首启不需要设密码**（`healthz.trusted:true`
   直接进主界面）；老壳/未声明时回落 `POST /api/setup` 设一次访问密码，之后用 Bearer token。
4. 关掉应用窗口 → 壳收掉插件进程（Windows Job 兜底）；下次打开自动拉起（`startOnOpen`）。

## 发布

插件随**静态站**一起发：`webhook` 的 `projects/netdisk-static.sh` 交叉编译 Windows 版
`xdrive-server.exe` 放进 `web/plugin/`，并把 sha256 写回 `web/manifest.webmanifest` 的
`x_shell.svc` 声明；rsync 到香港后与前端同源（不需要额外主机、不需要 CORS 白名单）。

## 首启与数据

- **无 config 也能启动**：`<state>/session_secret` 自动生成（0600），密码由 setup 落 `<state>/auth.json`；
  **状态目录跟着数据根走**：插件形态 `-data <…>/data/xdrive` → `<state>` = `<…>/data/state`
  （旧版 ≤0.3.6 会落到 `<home>/xdrive/state`，所有 App 共用一份会话密钥/密码哈希；
  0.3.7 起自动迁移到新位置，旧目当次启动即可删除）；
- 数据在 `{appdata}/xdrive`（壳给每个 App 的私有目录）；插件落点和端口也由壳决定；
- **要切 S3 / COS**：把 `config.json` 放进数据目录（`apps/<app_id>/data/xdrive/config.json`），
  插件在没有 `-config` 时会读它——**不用改 manifest**（公开的 manifest args 里永远不该出现凭据）。
- **密钥推荐放 Windows 凭据管理器**：`config.json` 里只写 `s3.cred_target`（通用凭据的目标名）。
  两种存法都认：
  - **成对**：用户名 = SecretId、密码 = SecretKey（密码是 `{"SecretId":…,"SecretKey":…}` 的 JSON 也认）；
  - **分开**：`cred_target` 是 SecretId 那条、`cred_secret_target` 是 SecretKey 那条
    （单值条目取密码位，空则退回用户名位——本机就是这种存法）。

  插件启动时用 `CredReadW` 取；密钥不落文件、不进 argv/环境变量、不进日志；
  读不到就报错启动失败，**不静默回落成空密钥**。本仓从不读 `D:\xiaozhai.dev\qcloud\cred\`。
  环境变量等价写法：`XDRIVE_S3_CRED_TARGET` / `XDRIVE_S3_CRED_SECRET_TARGET`。

## 安全边界

- 页面不能传 exe 路径或下载 URL：一切来自 manifest，安装/更新时用户确认过；
- 只接受与 manifest 同 origin 的 artifact，sha256 必须匹配，超过 64 MiB 拒绝；
- 壳只存「确认过的 spec hash」（含 artifact sha256）：换插件版本必须重新确认；
- 端口/端口变化不进页面、配置、日志、截图；日志不打印 query/body/token。

## 本机开发（不用壳）

```powershell
go -C server run ./cmd/xdrive -config ../deploy/xdrive/config.dev.json -web ../web -seed
# 浏览器打开 http://127.0.0.1:13002/  （-web 只给开发用；线上插件不发前端）
```

或前后端分开：`tools/dev.ps1`（静态 8787 + API 8791）。
浏览器里没有 `window.XSHELL`：页面会明说「请在 XShell 中使用」，这**不是**故障。

## 分享链接

只读分享（`/s/<token>`）是**公网语义**；本机后端模式下链接只存在于壳内，页面隐藏分享入口。
要对外分享，需要按工作区决策 0004 的推翻条件另立公网后端。
