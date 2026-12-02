# 插件形态（XDrive Server 自带前端）

> 一句话：**同一个二进制既发 `/api` 又发前端**，打开 `http://127.0.0.1:13002/` 就是完整网盘。
> 云端静态站（`https://netdisk.xiaochengxu.dev`）只发前端、没有 `/api` 代理——用它时需要本机插件。

## 为什么不是「云端静态页 + 本机 API」

| 做法 | 问题 |
|---|---|
| 云端 https 页面 fetch `http://127.0.0.1:13002` | **混合内容**：浏览器直接拦掉，不是 CORS 能解决的 |
| 云端页面 + 本机插件但要跨源 | 需要 CORS + 跨源 Cookie；会话 Cookie 是 `SameSite=Strict`，跨站依旧不发 |
| **插件把前端一起发出来（本方案）** | 同源，不需要 CORS、Cookie 正常、share 链接也在同一源下 |

## 怎么跑

```bash
# 下载 plugins.xiaochengxu.dev 上的 xdrive-server（或自己 go build）
xdrive-server -config config.json -web <前端目录> -addr 127.0.0.1:13002
# 浏览器打开 http://127.0.0.1:13002/
```

`-web` 也可以走环境变量 `XDRIVE_WEB`；启动时会校验目录里有 `index.html`，指错直接报错退出。
不传 `-web` 时行为与以前完全一致（只发 `/api` 与 `/s/`）。

## 静态站规则（`server/internal/api/static.go`）

- 存在的文件原样返回；
- 不存在的**无扩展名**路径 → 回退 `index.html`（给将来的前端路由留路）；
- 不存在的 `.js` / `.css` 等 → 404（不把 HTML 当脚本回，否则报错更难查）；
- `index.html` / `sw.js` / `build.json` / `manifest.webmanifest` → `Cache-Control: no-cache`；
  `icons/`、`vendor/` → 1 小时；
- 路径 `path.Clean` 后限定在 `-web` 目录内，目录穿越 404；非 GET/HEAD → 405。

## 云端静态页怎么接本机服务

设置路径：登录页底部「后端服务地址…」或右上角「⋯ → 后端服务…」。

- 填 `127.0.0.1:13002`（可省略 `http`），保存后前端就用 `<地址>/api`，地址存在 localStorage；
- 「测试连接」会打 `<地址>/api/healthz`，直接显示版本与存储类型；
- 「恢复默认（同源）」清掉保存值；
- 地址栏 `?api=127.0.0.1:13002` 优先级最高（调试用，不落盘）。

限制（浏览器强制的，不是实现问题）：**https 页面不能访问本机 http**。所以在
`https://netdisk.xiaochengxu.dev` 上配 `127.0.0.1:13002` 一定失败；要么直接用插件自带地址打开，
要么把前端和 API 放在同一个 http(s) 源下。

## 安全

- 服务只绑 `127.0.0.1`；会话 Cookie `HttpOnly; SameSite=Strict`；写请求要 `X-XD-Request: 1`。
- CORS 白名单默认只放行本机来源；`http.cors_origins` 里可以加别的源，但**不放宽鉴权**（照样要密码/会话）。
- 前端零外链：本页提到的 `plugins.xiaochengxu.dev` 是文字说明，不加载任何外部资源。

## 截图

| 云端静态页（无后端） | 后端服务设置 | 连上本机插件 |
|---|---|---|
| ![无后端提示](.screenshots/67-no-backend-login.png) | ![设置](.screenshots/68-backend-dialog.png) | ![连上](.screenshots/70-backend-ok.png) |

| 保存后重连 | 插件自带前端（同源，登录后） |
|---|---|
| ![保存](.screenshots/77-save-confirm.png) | ![列表](.screenshots/72-plugin-e2e-login2.png) |
