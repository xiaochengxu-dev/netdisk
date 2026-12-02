# 本地扩展与端口治理（网盘视角）· 现状订正版

> **本文订正 2026-12-02 早先的一版草案。** 早先我以为壳只有「自定义协议」这一条路，于是设计了
> `<app>.localhost` 每应用一协议。实际读代码后发现 **XShell v0.4 已经落地了更简单的一套**：
> `svc.localhost/<service_id>` + `svc.*` 能力（`src/service.rs`，工作区已实现、**尚未发版**）。
> 完整生命周期见 [XSHELL-APP-LIFECYCLE.md](./XSHELL-APP-LIFECYCLE.md)。这里只留「网盘该怎么办」。

---

## 1. 壳已实现的事实（v0.4，工作区）

| 项 | 事实 |
|---|---|
| 权限 | `svc.local`（可申请，必须在 manifest 声明、用户批准） |
| 能力 | `svc.install` / `svc.start` / `svc.stop` / `svc.status` / `svc.forget` |
| 端口 | 壳 `bind 127.0.0.1:0` 动态分配；应用只写 `{port}` 占位；**端口不进配置/日志/截图** |
| 地址 | `https://svc.localhost/<service_id>`；`net.fetch` 内部改写为 `127.0.0.1:<port>` |
| 安全 | 页面不能传 exe 路径（只能用户在系统文件框里选）；壳只存 `hash(exe+args+health)`；参数一变必须重新确认 |
| 进程 | Windows Job 对象 `KILL_ON_JOB_CLOSE`（壳崩了进程也不会残留）；关应用 → `stop_app` |
| 未做 | `svc` 自定义协议反代（`<audio src>` 这类走不通，目前只经 `net.fetch`）；按需启动/空闲停 |

所以「本地引擎默认 8080 / 监听 0.0.0.0 / 端口冲突」这套问题，**在壳里已经被解决了**：
用户不再记端口，引擎由壳挑端口拉起，地址是逻辑名。剩下的暴露面问题（引擎自己绑 `0.0.0.0`）壳无法替它改，
只能靠上游 `--host` 或防火墙兜底（见 XShell 的 `docs/本地引擎托管与端口治理方案.md` §5/§7）。

## 2. 网盘要不要用它？

**现在不要。** 网盘的每个功能在浏览器里都能完成：

| 功能 | 靠什么 | 需要本地扩展吗 |
|---|---|---|
| 拖入上传 / 分片续传 | `fetch` + `POST /api/upload/*` | 否 |
| 批量下载 | `POST /api/zip`（浏览器）/ `net.download`（壳） | 否 |
| 预览 | `GET /api/download` + Range | 否 |
| 本地文件夹双向同步 | 需要常驻读本地盘 + 监听变更 | **是**（这才是 `svc.local` 的用途） |
| 端侧转码 / 离线缓存 | 需要本地 CPU/磁盘 | **是** |

## 3. 真要做「本地加速器」时的最小接法

**已落地的具体例子**：[docs/LOCALCACHE.md](./LOCALCACHE.md)（`xdrive-locald` 只读缓存）：

1. 仓库里加 `cmd/xdrive-locald`（纯本地只读缓存，零出网、零凭据、不碰服务器）；
   启动约定：`xdrive-locald -p {port} -data <缓存目录>`，`GET /health` 返回 200。
2. 页面 manifest 加 `"svc.local"`（会触发用户重新审批 → **提前一个版本在页内告知**）。
3. 设置页按 music-player 的范式实现「安装 / 启动 / 停止 / 卸载登记」（`svc.install` / `svc.start` / …）；
   页面只写 `https://svc.localhost/localcache/file?...`，端口由壳分配、永不出现。
4. 降级：`host.has("svc.install")` 为假（老壳/浏览器）→ 隐藏该块，全部走远程 mf01。

> 注意：`svc.local` 是"在本机运行程序"的权限，安装时会单独列一行红字说明；
> 只有真需要本地进程（例如本缓存、将来的本地同步/转码）才加，不加就用不上。

## 4. 结论

- 端口治理这件事**壳已经做完了**，网盘不需要再设计一套；
- 网盘的存储后端属于**服务端能力**（D 层），继续留在 mf01 的 config 里，不进壳；
- 只有当网盘真的需要"本机常驻进程"时，才引入 `svc.local`，并按 §3 的范式接——不要为了统一而统一。
