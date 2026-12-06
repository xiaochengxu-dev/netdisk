# 云匣 XDrive · HTTP API 契约 v1.2

> 冻结版。前后端各自实现，**只认这一页**。改契约要同时改两处 `docs/API.md` 与实现，并在 PR 里说明。
> **v1.2（2026-12-03）**：后端只以「XShell 托管的本机插件」形态运行；新增 `POST /api/setup`、
> Bearer 会话、短签名下载链接、CORS 白名单。见 §0.1。

## 0. 通用

- Base：插件形态 `https://svc.localhost/<service_id>/api`（壳内，`service_id = xdrive`，
  由 `svc.start` 返回的 `baseUrl` 决定）；本机开发用 `http://127.0.0.1:8791/api`。
  站点本身（`https://netdisk.xiaochengxu.dev`）**不提供 `/api`**——浏览器里没有后端是设计，不是故障。
- **API 基址规则**（`js/config.js`，设置页「后端服务…」也改这里）：
  1. 地址栏 `?api=http://127.0.0.1:13002` —— 优先级最高，调试用；
  2. 本机保存的地址（localStorage `xdrive:api-base`，插件形态用）；
  3. 都没有 → 同源 `/api`。
  值可以只写 `host:port`（按 `http` 处理），也可以带 `/api`；前端统一规范成 `<base>/api`。
- 插件形态（推荐）：`xdrive-server -web <前端目录>` 让同一个进程既发前端又发 API，
  直接打开 `http://127.0.0.1:13002/` 即可，**同源**、不需要 CORS，也不受「https 页面不能访问本机 http」限制。
- CORS（可选）：本机来源（`127.0.0.1` / `localhost` / `[::1]`，任意端口）默认放行；
  其它源需要写进 `config.json` 的 `http.cors_origins`。CORS 只决定浏览器能不能读响应，**不放宽鉴权**。
  跨源时前端会自动用 `credentials: "include"` 带 Cookie（会话 Cookie 是 `SameSite=Strict`，跨站仍会被浏览器拦，属预期）。
- 所有请求/响应 `Content-Type: application/json; charset=utf-8`，**上传/下载/ZIP 除外**。
- 路径：**一律以 `/` 开头、以 `/` 结尾表示目录**（文件不带尾斜杠）。
  - 根目录 = `/`；子目录 `/docs/`；文件 `/docs/a.txt`。
  - 服务端负责 `path.Clean` + 拒绝 `..` 逃逸、NUL、控制字符、超过 1024 字节的路径。
  - URL 里用 `?path=%2Fdocs%2Fa.txt` 形式（query 参数，不做路径段编码）。
- 时间：`mtime` 为 RFC3339（UTC，秒精度）。
- 错误：HTTP 4xx/5xx + `{"error":{"code":"EAUTH","message":"未登录"}}`。

| code | HTTP | 含义 |
|---|---|---|
| `EAUTH` | 401 | 未登录/会话过期 |
| `EFORBIDDEN` | 403 | 越权/路径逃逸/CSRF 头缺失 |
| `ENOTFOUND` | 404 | 路径不存在 |
| `EEXIST` | 409 | 目标已存在（且未 `overwrite`） |
| `EINVAL` | 400 | 参数非法 |
| `ELIMIT` | 413 | 超出限制（单文件 32 GiB、单请求体 8 MiB 分片、ZIP 单次 2000 项） |
| `ERATE` | 429 | 登录限速 |
| `EIO` | 500 | 存储/IO 错误 |

- 写操作（POST/PUT/DELETE）必须带 `X-XD-Request: 1`（防 CSRF 的简单校验；非浏览器客户端同样要带）。
  不带 → `403 EFORBIDDEN`。
- `healthz` 与 `setup` 不需要会话；其余 `/api/*` 全部需要会话。

### 0.1 插件形态（v1.2）

后端不在站点上跑，只在 XShell 里由 `svc.*` 拉起（`service_id = xdrive`）。因此：

| 项 | 约定 |
|---|---|
| 地址 | `svc.start` 返回 `baseUrl = https://svc.localhost/xdrive`；API 基址 = `<baseUrl>/api` |
| 首启 | 没有 `config.json` 也能启动：自举会话密钥到 `<data>/state/`，`GET /api/healthz` 返回 `setupRequired: true` |
| 设密码 | `POST /api/setup {password}`，**只在未设置密码时可调用一次**，之后返回 `403 EFORBIDDEN`；同 IP 5 次/5 分钟 |
| 会话 | 跨站（`netdisk.xiaochengxu.dev → svc.localhost`）不依赖 Cookie，用 **Bearer**；同源（本地 dev / 插件自带前端）仍发 `xd_sid` Cookie |
| 壳会话 | XShell ≥ 0.7 且 manifest 声明 `auth:"shell"` 时，壳给本进程环境变量 `XSHELL_SVC_PUBKEY` / `XSHELL_SVC_ID`，并在转发时注入 `X-Shell-Session`（Ed25519 票据，TTL 60s）。验签通过即视为该 App 的已认证请求，**用户不必设访问密码**；`/api/healthz` 返回 `trusted:true` 且 `setupRequired:false`。老壳/未声明时这两个字段不存在，一切照旧 |
| CORS | 只放行启动参数 `-app-origin` 指定的源；`Access-Control-Allow-Headers: Authorization, Content-Type, X-XD-Request`；暴露 `Content-Range` / `Content-Disposition` / `ETag` / `Accept-Ranges`；预检 `OPTIONS` 一律放行到路由 |
| 媒体 | `<video>` / `<img>` / `<iframe>` 带不了 `Authorization`，用 `GET /api/link` 换短签名 URL（§5.1） |
| 凭据 | 密码哈希、会话密钥、存储 AK/SK 只在本机；日志不打印 query、body、token |


### 存储设置（v0.4.0）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/storage` | 当前存储设置：`{driver, endpoint, region, bucket, pathStyle, credMode, configPath, configWritable}`。`credMode` ∈ `shell`/`config`/`cred_target`/`none`；**任何情况下都不返回密钥** |
| PUT | `/api/storage` | 只改"存哪儿"：`{driver, endpoint?, region?, bucket?, pathStyle?}` → 原子写 `<data>/config.json`（旧版备份 `config.json.bak`，保留其它字段）→ `{ok, restartRequired:true}`；`driver=local` 时不需要桶/地域 |
| GET | `/api/storage/buckets` | 用当前凭据列桶：`{buckets:[{name, location}]}`；无 ListBuckets 权限时返回 502 + 可读原因，页面回退手填 |

密钥来源优先级：XShell 注入（`XSHELL_SECRET_PURPOSES` + stdin 一行 JSON）> `config.json` 内联 >
`cred_target`（Windows 凭据管理器）。插件启动时若声明了 `secrets` 但读不到值，**不启动**（fail-closed）。
### Entry 结构

```json
{
  "name": "报告.pdf",
  "path": "/docs/报告.pdf",
  "isDir": false,
  "size": 1283402,
  "mtime": "2026-12-02T06:12:33Z",
  "ext": "pdf",
  "mime": "application/pdf",
  "kind": "image|video|audio|pdf|text|markdown|archive|office|other|folder"
}
```

`kind` 由服务端按扩展名给（前端据此选预览器/图标）；目录 `size:0, kind:"folder"`。

`mtime` 是 RFC3339（UTC、秒精度）。**空串 = 不知道修改时间**：S3/COS 的虚拟目录没有
Last-Modified，返回 `""` 而不是 `1970-01-01T00:00:00Z`；前端见到空串显示「—」。

---

## 1. 会话

### `POST /api/setup`（v1.2）
```json
{ "password": "……" }
→ 200 { "ok": true, "token": "v1.<exp>.<nonce>.<mac>", "expires": 1790000000 }
```
- 只在「还没有设置过密码」时可调用一次；之后 → `403 EFORBIDDEN`。
- 密码长度 8–128；同 IP 5 次/5 分钟 → `429 ERATE`。
- 成功后可直接用返回的 token（等价于登录）。

### `POST /api/login`
```json
{ "password": "……" }
→ 200 { "ok": true, "user": "owner", "expires": 1790000000,
        "token": "v1.<exp>.<nonce>.<mac>" }
    Set-Cookie: xd_sid=<同一个值>; Path=/; HttpOnly; Secure; SameSite=Strict; Max-Age=2592000
```
- 错误：`EINVAL`（空密码）、`EAUTH`（密码错）、`ERATE`（5 次/5 分钟/IP）。
- **跨站用 `Authorization: Bearer <token>`**；同源可以直接用 Cookie。两种都认。
- 本地 http 调试（`127.0.0.1`）时服务端不加 `Secure`，方便本地起静态站。

### `POST /api/logout` → `{ "ok": true }`（吊销 token + 清 Cookie）
### `GET /api/me` → `{ "user":"owner", "driver":"local|s3", "root":"/", "shell":false }`
### `GET /api/healthz` → `{ "ok":true, "driver":"local", "version":"0.3.0", "buildId":"dev",
                           "uptimeS":123, "setupRequired":false, "trusted":false }`
- 唯一无需鉴权的端点，壳用它做启动健康检查；`setupRequired` 告诉前端是否先走 setup。
- `trusted`（v0.3.0 起）：本次请求是否带着有效的 `X-Shell-Session` 壳票据。`trusted:true` 时
  `setupRequired` 恒为 `false`，前端据此**直接进主界面**、不弹登录/设密码页。

---

## 2. 浏览

### `GET /api/list?path=/docs/`
```json
{ "path": "/docs/", "entries": [ …Entry… ], "truncated": false }
```
- 只返回**单层**。目录在前/文件在后由前端排序，服务端不保证顺序。
- 超过 10000 项：`truncated:true`（本地驱动）；S3 单页 1000 项自动翻页。
- `path` 缺省 = `/`。

### `GET /api/stat?path=/docs/a.txt` → `{ "entry": {…} }`
### `GET /api/search?q=report&path=/&limit=200&maxDepth=8`
```json
{ "entries": [ …Entry… ], "truncated": true }
```
- 大小写不敏感子串匹配文件名；`q` 最短 1 字符，最长 128；`limit` 默认 200（上限 1000）。
- 本地驱动 `Walk` 带 `maxDepth`；S3 用 list-prefix 后过滤（成本高，前端要提示）。

### `GET /api/text?path=/docs/readme.md&max=1048576`
```json
{ "path":"/docs/readme.md", "text":"……", "encoding":"utf-8", "truncated":false, "bytes":1234 }
```
- 仅 `kind ∈ {text, markdown, other}` 且前 8 KiB 通过二进制嗅探；否则 `EINVAL`。
- 非 UTF-8 尝试 GB18030（按无效序列判定后整体转码，失败则 `EINVAL`）。

---

## 3. 变更

### `POST /api/mkdir` — `{ "path": "/docs/新建文件夹" }` → `{ "ok":true, "entry":{…} }`
同名已存在 → `EEXIST`；父目录不存在 → `ENOTFOUND`。

### `POST /api/rename` — `{ "path":"/docs/a.txt", "name":"b.txt" }` → `{ "ok":true, "entry":{…} }`
`name` 不能含 `/`、不能空、`.`/`..`、长度 ≤ 255；目标存在 → `EEXIST`。

### `POST /api/move` — `{ "paths":["/a.txt","/dir/"], "dest":"/docs/", "overwrite":false }`
```json
{ "ok": true, "moved": [ {"from":"/a.txt","to":"/docs/a.txt"} ], "failed": [ {"path":"/dir/","code":"EEXIST","message":"…"} ] }
```
- 语义：把 `paths` 的每一项放进 `dest`（保留各自 basename）。
- 把目录移进自己的子目录 → `EINVAL`。
- 部分成功是可能的：HTTP 200，`ok` 仅当 `failed` 为空。
- 同驱动内 `Move` 必须零拷贝（S3 用 copy+delete）。

### `POST /api/copy` — 同 `move`，返回 `{ "ok", "copied":[…], "failed":[…] }`
- 目录深拷贝；目标已存在且 `overwrite:false` → 该项 `EEXIST`。
- 单次 ≤ 2000 项，否则 `ELIMIT`。

### `POST /api/delete` — `{ "paths":["/a.txt"], "permanent": false }`
```json
{ "ok": true, "trashed": [ {"path":"/a.txt","trashPath":"/.trash/20261202T061233Z/a.txt"} ], "failed":[] }
```
- `permanent:true` 直接删（回收站里也是这个接口）。
- 目录软删同样整棵进 `.trash/<UTC 时间戳>/`。

### 回收站
- `GET /api/trash` → `{ "items":[ {"trashPath":"/.trash/20261202T061233Z/a.txt","name":"a.txt","size":1,"mtime":"…","isDir":false,"original":"/a.txt"} ] }`
  （`original` 从 `<ts>/…` 的 sidecar `.meta.json` 里读；没有则等于 basename）
- `POST /api/trash/restore` — `{ "trashPaths":["…"] }` → `{ "ok", "restored":[…], "failed":[] }`
  （原路径被占则落到 `原名 (恢复 1)`）
- `POST /api/trash/purge` — `{ "trashPaths":["…"] }` 或 `{ "all": true }`

---

## 4. 上传（分片，可续）

```
POST /api/upload/begin  { "path":"/docs/", "name":"big.iso", "size":3221225472, "mtime":"2026-12-02T06:12:33Z" }
   → { "uploadId":"u_7f3a…", "chunkSize":8388608, "received":0 }

PUT  /api/upload/part?uploadId=u_7f3a…&offset=0        （body = 原始字节，Content-Length ≤ 8 MiB）
   → { "uploadId":"…", "received":8388608 }

GET  /api/upload/status?uploadId=u_7f3a…
   → { "uploadId":"…", "received":16777216, "size":3221225472 }

POST /api/upload/finish  { "uploadId":"u_7f3a…" }
   → { "ok":true, "entry":{…} }

DELETE /api/upload?uploadId=u_7f3a…     （取消，清临时文件）
```
- `offset` 必须等于当前 `received`，否则 `409 EEXIST`（客户端据此从 `status.received` 续传）。
- 名字冲突：`begin` 带 `"overwrite":true` 才覆盖，否则 `EEXIST`（前端弹「替换/跳过/重命名」）。
- 临时目录 `<data>/.uploads/`，`received` 落 `<id>.part`；超过 24h 的孤儿分片在启动时清理。
- 小文件（≤ 8 MiB）也走同一接口（begin → 1 个 part → finish），前端不分支。

## 5. 下载

### `GET /api/download?path=/docs/a.txt`
- `200` 或 `206`（`Range` 支持，`Accept-Ranges: bytes`，`Content-Range`）。
- `Content-Disposition: attachment; filename*=UTF-8''%E6%8A%A5%E5%91%8A.pdf`（非 ASCII 一律 `filename*`）。
- `ETag`（size-mtime 派生）+ `Last-Modified`；`If-Range` 不匹配就回 200 全量。
- 流式，不整文件进内存；客户端断开即回收。

### `POST /api/zip` — `{ "paths":["/a.txt","/dir/"], "name":"xdrive-20261202" }`
- 返回 `application/zip` 流（`Content-Disposition` 同上）。
- 目录递归；条目名 = 相对 `paths` 根的名字（如 `dir/sub/x.txt`、`a.txt`）。
- 压缩策略：`kind ∈ {text,markdown,office,other,archive}` 用 deflate，`image,video,audio,pdf` 用 store。
- 单次 ≤ 2000 个顶层项，递归后 ≤ 20000 条，否则 `ELIMIT`。
- 无 `Content-Length`（流式）；前端用 `fetch` + `ReadableStream` 显示进度。

### 5.1 短签名下载链接（v1.2）

`<video>` / `<audio>` / `<img>` / `<iframe>` 无法带 `Authorization`，用一次性短链接代替：

```text
GET /api/link?path=/docs/a.mp4&ttl=600      （需要会话；ttl 1..3600，缺省 300）
→ 200 { "url": "/api/download?path=%2Fdocs%2Fa.mp4&exp=1790000123&st=<签名>", "expires": 1790000123 }
```

- 签名 = `base64url(HMAC-SHA256(session_secret, "resource.v1." + exp + "." + path))`，绑定 path 与过期时间；
- `GET /api/download` 在**没有会话**时接受 `st`；过期/路径不符 → `401 EAUTH`；
- 只给单文件下载；ZIP（POST）和写操作不接受 `st`。

---

## 6. 分享链接（v1：只读）

> 服务端能力，**不经过壳**。分享链接是公开地址，所以它有一套独立的「公开端点」，和 `/api/*`（全鉴权）分开。

### 6.1 创建 / 管理（需要登录会话，写请求要 `X-XD-Request: 1`）

```text
POST /api/share
{ "path": "/docs/季度报告.pdf", "expiresInHours": 168, "password": "" }
→ 201 { "share": {
        "token": "s3q8…（24 字节随机，URL 安全字符）",
        "url": "https://netdisk.xiaochengxu.dev/s/s3q8…",
        "path": "/docs/季度报告.pdf",
        "name": "季度报告.pdf",
        "isDir": false,
        "size": 1283402,
        "hasPassword": false,
        "expiresAt": "2026-12-09T10:00:00Z" | null,
        "createdAt": "2026-12-02T10:00:00Z"
      } }

GET  /api/share                 → { "shares": [ …同上（不含 token 以外的敏感字段）… ] }
PATCH /api/share                → body { "token":"…", "expiresInHours": 24, "password": "" } → { "share": {…} }
DELETE /api/share?token=…       → { "ok": true }
```

- `expiresInHours`：缺省 `168`；`0` = 永久；上限 `8760`。**过期条目仍保留**（列表里能看到），但公开访问返回 `410`。
- `password`：可选，4–64 字符；只存 `sha256(salt + password)`，哨兵值不外泄；`hasPassword:true` 时公开页需先解锁。
- 同一路径允许创建多个分享（不同有效期/密码），互不影响；单账号分享上限 `500`，超过 → `ELIMIT`。
- 分享只读：公开端点**没有任何写操作**，且所有相对路径必须落在分享根内（`path.Clean` + 前缀校验，逃逸 → `403 EFORBIDDEN`）。

### 6.1.1 修改已有分享（v2）

```text
PATCH /api/share
{ "token": "…", "expiresInHours": 24, "password": "" }
```

- 三个字段都是「传了才改」：`expiresInHours` 省略 = 不改；`password` 为空串 = **清除密码**，省略 = 不改，非空则必须是 4–64 字符。
- 改密码会同时让该分享**已发出的解锁 Cookie 全部生效？不会**——实现上解锁 Cookie 绑定 token 而非密码，所以**改密码后旧解锁会话仍有效到过期**；
  需要立刻踢掉全部人时请「撤销 + 重建」（或先改密码再等 1 小时）。这是已知取舍，UI 文案会提示。
- 已撤销的分享不能改（`404`）；过期但未撤销的可以改（续期后立刻生效）。
- 记录保留策略：**撤销或过期超过 30 天**的记录在服务启动/每日清理时删除；`GET /api/share` 默认返回最近 90 天内的记录（分页省略）。

### 6.1.2 分享内浏览（v2）

```text
GET /s/<token>/list?path=<相对路径>   → 200 { "path":"sub/", "entries":[ {"name":"a.pdf","isDir":false,"size":123,
                                          "mtime":"2026-12-02T07:13:43Z","kind":"pdf"} ], "truncated":false,
                                          "crumbs":[ {"name":"文档","path":""}, {"name":"sub","path":"sub/"} ] }
                                        → 与分享同规则：越界 403、过期 410、锁定 401、未解锁不可列
```

- 相对路径为空 = 分享根；目录分享在页面上以「面包屑 + 列表」呈现，点目录继续浏览，点文件下载。
- 条目里的 `path` 一律是**相对分享根**的路径（不暴露服务器绝对路径）。

### 6.2 公开端点（无需登录；nginx 已把 `/s/` 反代到后端）

```text
GET  /s/<token>/            → HTML 分享页（服务端渲染，自带样式，无外链）
GET  /s/<token>/meta        → 200 { "name":"…", "isDir":false, "size":123, "expiresAt":"…"|null,
                                    "hasPassword":true, "locked":true, "maxZipBytes":… }
                              过期 → 410 {"error":{"code":"ESHARE_EXPIRED"}}
                              不存在/已撤销 → 404 {"error":{"code":"ENOTFOUND"}}
GET  /s/<token>/download    → 单文件流（支持 Range/206、Content-Disposition）
GET  /s/<token>/zip         → 目录流式 ZIP（单文件分享也可以直接下）
POST /s/<token>/unlock      → body { "password": "…" } → 200 { "ok":true }
                              + Set-Cookie: xs_u_<token 前 8 位>=<HMAC>; Path=/s/<token>/; HttpOnly; SameSite=Lax; Max-Age=3600
                              密码错 → 401 {"error":{"code":"EAUTH"}}；5 次/5 分钟/IP → 429 {"error":{"code":"ERATE"}}
```

- 有密码的分享：未解锁时 `download`/`zip` → `401 EFORBIDDEN`（页面会显示密码框）。
- 下载/打包按 `path` 的 basename 命名；目录 ZIP 里保留目录结构（与 `/api/zip` 同规则，顶层 2000 / 递归 20000）。
- 公开端点一律 `Cache-Control: no-store`；访问审计记 `share.access`（token 前 8 位 + 是否解锁，**不记完整 token 与密码**）。
- 防枚举：token 24 字节随机，错 token 也走同样的 `404` 文案；无需登录的端点做 60 次/分钟/IP 的粗限速。

---

## 7. 前端约定

- 所有写请求带 `X-XD-Request: 1`；跨站请求带 `Authorization: Bearer <token>`（token 存 `localStorage`，
  退出登录即删），同源可以继续用 Cookie。
- 401 → 清 token/状态、跳登录页（`/?login=1`）。
- 预览（图片/视频/音频/PDF）：先 `GET /api/link` 换签名 URL，再喂给 `<img>` / `<video>` / `<iframe>`；
  纯文本/Markdown 用 `fetch` + Bearer（服务端已转码成 UTF-8）。
- 壳内批量下载：`net.download`，URL 用签名链接或带 `Authorization` 头（壳只允许把 `Authorization`
  发往自身 origin 或已批准主机，`svc.localhost` 在批准后属于后者）。
- 浏览器里没有壳：不显示「存储服务出错」，显示「需要在 XShell 中使用」。
- 错误统一 `XUI.ui.toast(code + '：' + message)`，`EEXIST` 走「替换/跳过」对话框而不是 toast。
- 拖拽上传用 `webkitGetAsEntry()` 递归目录，保持相对路径（`/dest/<dir>/<sub>/<file>`）。
- 复制粘贴：应用内剪贴板 = `application/x-xdrive+json` + `text/plain` 兜底（`{"op":"copy|cut","paths":[…]}`），
  粘贴到当前目录调 `/api/copy` 或 `/api/move`。
