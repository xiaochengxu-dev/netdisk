# 本机缓存加速器（`xdrive-locald`）· 契约 v0

> 定位：**纯本地只读缓存**，不联网、不持有任何凭据、不碰服务器。
> 由 XShell v0.4 的 `svc.*` 托管（动态端口 + `https://svc.localhost/<id>/`），页面通过它做「读穿缓存」：
> 命中就本地出（快、可离线），未命中回源，回源成功后把字节写进本地缓存。

## 1. 为什么是这样（而不是"本地同步引擎"）

| 方案 | 需要什么 | 结论 |
|---|---|---|
| 本地同步引擎（双向） | 长期凭据、冲突解决、常驻监听 | 复杂且危险，不做 |
| 本地反向代理（带会话） | 页面拿不到 HttpOnly Cookie | 不可行 |
| **纯本地只读缓存（本方案）** | **无**（不联网、无凭据） | 安全、可渐进集成 |

价值：打开过的**文本/小文件**第二次秒开；断网时还能看已缓存内容；大视频不缓存（浏览器流式更好）。

## 2. 启动方式（由壳拉起，参数由用户确认）

```text
xdrive-locald -p {port} -data <缓存目录> [-max-bytes 2147483648] [-max-file 268435456]
```

- `{port}` 由壳动态分配（`bind 127.0.0.1:0`），应用只写占位符，端口不出现在任何配置里；`-p 0` 会被拒绝。
- `-data` **必填**：目录由调用方（XShell 的 `args`，用户在原生确认框里看到）传入，locald 不猜 `%LOCALAPPDATA%`；
  支持 `%NAME%`（Windows）与 `$NAME` / `${NAME}`（类 Unix）环境变量展开——这样 `-data "%LOCALAPPDATA%\XDrive\cache"`
  在用户机器上就是绝对路径，壳不需要做展开。
- 只绑 `127.0.0.1`；**无鉴权**——安全边界是「只有本 App 的窗口能通过 `svc.localhost/<id>` 拿到它」
  （壳按 `(app_id, service_id)` 反查实例；别的应用/别的网站拿不到）。
- 不做任何出网请求（没有 `net` 依赖），因此不需要令牌、不需要密码。

## 3. HTTP 契约

```text
GET  /health                    → { "ok":true, "version":"0.1.0", "entries":12, "bytes":1048576,
                                    "maxBytes":2147483648, "maxFileBytes":268435456 }
GET  /file?path=/docs/a.txt     → 200 命中：文件字节 + `X-Cache: hit` + `Content-Type` + `Content-Length` + `ETag: "<sha256>"` + `Last-Modified`
                                  404 未命中：{"error":{"code":"ENOTFOUND"}}
PUT  /file?path=/docs/a.txt&mtime=<RFC3339>   （body = 原始字节）
                                → 200 { "ok":true, "bytes":1234, "entries":13, "evicted":0 }
                                  超过 maxFileBytes → 413 {"error":{"code":"ELIMIT"}}（不写）
DELETE /file?path=/docs/a.txt   → 200 { "ok":true }（不存在也算成功）
GET  /status                    → { "entries":12, "bytes":1048576, "maxBytes":…, "dir":"<绝对路径>" }
POST /purge                     → 200 { "ok":true }（清空缓存，不影响服务器文件）
```

规则：
- `path` 必须是**以 `/` 开头的网盘路径**；只用于算缓存键（`sha256(path)`），不拼进本地路径（防穿越）。
- 缓存文件落 `<data>/<sha256>.bin`，元数据 `<data>/<sha256>.json`（`path/size/mtime/etag/createdAt/lastUsed`，0600）。
- **LRU**：写入后若总字节超过 `maxBytes`，按 `lastUsed` 升序淘汰，直到不超；返回 `evicted` 条数。
- 并发：进程内 `sync.Mutex`；`PUT` 先写 `.tmp` 再 rename（原子），半截文件不会命中。
- 损坏/缺失：`.json` 解析失败 → 删除该条（不影响其它）；`.bin` 缺失 → 视作未命中。
- 一律 `Cache-Control: no-store`（页面自己决定怎么用），不需要 CORS（同源由壳的协议代理保证）。

## 4. 页面侧怎么用（渐进增强）

1. `host.has("svc.install") && host.has("svc.start")` 为假 → **完全不显示**本机缓存功能，一切走远程。
2. 用户在「设置 → 本地缓存」点「安装」（`svc.install` 选 exe）→「启动」（`svc.start`）→ 拿到 `baseUrl`；
   之后：
   - 读穿：`GET <baseUrl>/file?path=` 命中直接用；404/网络错 → 回源 `GET /api/download?path=`；
   - 回填：回源成功后，**仅当** `size ≤ 32 MiB` 且 `kind ∈ {text, markdown, image, pdf}` 时，异步 `PUT <baseUrl>/file?...`（失败静默）；
   - 「清空本地缓存」→ `POST <baseUrl>/purge`；
   - 状态栏/设置里显示「本地缓存 N 项 / M」。
3. 应用关闭 / 壳退出：壳 `stop_app` 收掉进程；缓存目录保留（下次启动继续用）。
4. 老壳/浏览器：无 `svc.*` → 该块不出现，行为与现在完全一致。

## 5. 验收

| # | 场景 | 期望 |
|---|---|---|
| L1 | 未安装/未启动扩展 | 页面无「本地缓存」入口，预览/下载同现在 |
| L2 | 启动后首次打开文本预览 | 回源 + 回填；`/health` 的 entries +1 |
| L3 | 第二次打开同一文件 | `X-Cache: hit`，不再回源（断网也能看） |
| L4 | 超过 `maxFileBytes` 的文件 | PUT 被拒（413），不产生半截缓存 |
| L5 | 总容量超 `maxBytes` | 老条目被 LRU 淘汰，`evicted>0` |
| L6 | `path=../../etc/passwd` 或 `foo.txt`（无前导 `/`） | **400 EINVAL**（键不合法，不触碰文件系统）；GET/PUT/DELETE 一致 |
| L6b | `mtime` 不是 RFC3339 | 400 EINVAL（缺省则用服务器当前时间） |
| L7 | 缓存目录里 .json 损坏 | 该条被丢弃，其余照常 |
| L8 | 关应用窗口 | 进程消失（壳 Job 兜底），缓存文件仍在 |
