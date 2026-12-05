# 本地扩展与端口治理（网盘视角）

> 最后核对：2026-12-03。来源：`xshell/docs/xshell-v0.4-应用扩展能力.md`、`xshell/docs/xshell-v0.5-本机服务直连.md`、
> 本仓 `docs/API.md` v1.2。目标形态见工作区私有仓 `ops/decisions/0004-static-apps-shell-managed-plugins.md`。

**一句话**：网盘的存储后端是 **XShell 托管的本机插件**（`service_id = xdrive`），站点只发静态前端，
浏览器里没有后端是设计而不是故障。

---

## 1. 壳提供了什么

| 项 | 事实 |
|---|---|
| 权限 | `svc.local`（manifest 声明 + 用户批准） |
| 生命周期 | `svc.install`（声明式：下载/校验/确认）→ `svc.start`（壳分配端口）→ `stop` / `status` / `forget` |
| 地址 | `https://svc.localhost/xdrive/…`；v0.5 起**页面可直连**（fetch / XHR / `<video>` / `<img>` 都行），壳流式转发 |
| 端口 | 壳 `bind 127.0.0.1:0`；端口不进页面/配置/日志/截图 |
| 安全 | 页面不能传 exe 路径或 URL，一切来自 manifest + 用户确认；只存 spec hash；参数变了必须重确认 |
| 进程 | Windows Job `KILL_ON_JOB_CLOSE`；应用窗口关 → 插件一起收 |

## 2. 网盘侧约定

1. **manifest**（`web/manifest.webmanifest`）：`permissions` 加 `svc.local`，并用 `x_shell.svc` 声明
   `xdrive`（artifact 与站点同源、sha256、args 含 `{port}`/`{appdata}`、health `/api/healthz`）。
2. **前端**：
   - 壳内且 `host.has("svc.list")` → 读状态 → `svc.install` / `svc.start` → API 基址取自 `baseUrl`；
   - 首启走 `POST /api/setup` 设访问密码，然后 `POST /api/login` 拿 Bearer token（跨站不靠 Cookie）；
  若 manifest 声明了 `auth:"shell"` 且壳 ≥ 0.7，壳会代应用认证（`X-Shell-Session` 票据），这一页不会出现。
   - 预览用 `GET /api/link` 换短签名 URL；批量下载走 `net.download`（带 `Authorization`）；
   - 浏览器内（无 `window.XSHELL`）→ 明示「需要在 XShell 中使用」；
   - 旧壳（无 `svc.list`）→ 提示升级，不做降级。
3. **插件**：API-only（不随产物发前端），无 `config.json` 也能首启；数据在 `{appdata}/xdrive`；
   CORS 只放行 `-app-origin`；`-web` 只留给本地开发。

## 3. 不做什么

- 不在站点上反代 `/api`、不在 mf01 跑常驻后端（决策 0004）。
- 分享链接与跨设备访问在「本机后端」模式下不成立：插件模式隐藏分享入口，代码保留。
- `xdrive-locald`（只读缓存加速器）继续留在 `cmd/xdrive-locald`，但**暂不接入**：
  它当时按「页面 `fetch` 能直连 `svc.localhost`」设计，在 v0.5 之前走不通；等网盘主链路稳定后再评估。

## 4. 验收

- 壳：`xshell/docs/verification.md` §16（svc 直连、Range、上传、未启动错误、跨 App 隔离、安装/校验）。
- 网盘：`netdisk/AGENTS.md` 的前端门禁 + `go -C server test ./...`；真壳端到端按 `docs/PLUGIN.md` 走。
