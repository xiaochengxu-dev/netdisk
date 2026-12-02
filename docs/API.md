# 云匣 XDrive · HTTP API 契约 v1

> 冻结版。前后端各自实现，**只认这一页**。改契约要同时改两处 `docs/API.md` 与实现，并在 PR 里说明。

## 0. 通用

- Base：同源 `/api`。线上 `https://netdisk.xiaozhai.dev/api`；本地开发 `http://127.0.0.1:8791/api`
  （前端 `js/config.js` 里 `API_BASE` 可被 `?api=` 覆盖，默认同源）。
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
- `healthz` 不需要会话；其余 `/api/*` 全部需要会话 Cookie。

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

---

## 1. 会话

### `POST /api/login`
```json
{ "password": "……" }
→ 200 { "ok": true, "user": "owner", "expires": 1790000000 }
    Set-Cookie: xd_sid=v1.<exp>.<nonce>.<mac>; Path=/; HttpOnly; Secure; SameSite=Strict; Max-Age=2592000
```
- 错误：`EINVAL`（空密码）、`EAUTH`（密码错）、`ERATE`（5 次/5 分钟/IP）。
- 本地 http 调试（`127.0.0.1`）时服务端不加 `Secure`，方便 `tools/serve.ps1`。

### `POST /api/logout` → `{ "ok": true }`（清 Cookie）
### `GET /api/me` → `{ "user":"owner", "driver":"local|s3", "root":"/", "shell":false }`
### `GET /api/healthz` → `{ "ok":true, "driver":"local", "version":"0.1.0", "buildId":"dev", "uptimeS":123 }`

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

---

## 6. 前端约定

- 所有写请求带 `X-XD-Request: 1`；`fetch` 一律 `credentials: "same-origin"`。
- 401 → 清状态、跳登录页（`/?login=1`）。
- 错误统一 `XUI.ui.toast(code + '：' + message)`，`EEXIST` 走「替换/跳过」对话框而不是 toast。
- 拖拽上传用 `webkitGetAsEntry()` 递归目录，保持相对路径（`/dest/<dir>/<sub>/<file>`）。
- 复制粘贴：应用内剪贴板 = `application/x-xdrive+json` + `text/plain` 兜底（`{"op":"copy|cut","paths":[…]}`），
  粘贴到当前目录调 `/api/copy` 或 `/api/move`。
