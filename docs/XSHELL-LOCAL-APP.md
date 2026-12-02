# XShell 本机应用协议（`local.app`）· 能力契约 v0 草案

> 解决的问题：**本机跑的服务不该让用户去记 `localhost:8080`，也不该跟别的软件抢端口。**
> 相关：`docs/xshell-v0-设计与实施计划.md` §桥（不开端口）、`docs/xshell-v0.2-能力契约.md` §自定义协议、
> `docs/xshell-v0.3-网络出口与文件下载能力设计.md` §4.2（禁 `localhost` / IP 直连）。
> 本文件是 **v0.4 的实现契约草案**，落地后回填「实现偏差」。

---

## 1. 现状与三个真实痛点

| 痛点 | 具体表现 |
|---|---|
| **端口冲突** | 音源引擎 `music-dl.exe web` 默认 `localhost:8080/music`；别人的软件、上一次没退干净的进程、`scs` 之类随时会占。换端口就得改页面配置，页面配置又硬编码在文档里。 |
| **名字不稳定** | `localhost` 与 `127.0.0.1` 在 WebView2 里是**不同 origin**（Cookie、localStorage、CSP 全不通）；用户手敲错了就白屏。 |
| **壳明明禁止它** | v0.3 的 `net.fetch` 明确把 `localhost`、`*.localhost`、IP 直连列为 SSRF 红线 —— 页面**本来也不该**去连本地 HTTP。 |

结论：**不要「开个端口让页面来连」，要「壳给页面一个协议入口」。**

## 2. 壳已有的机制：自定义协议 = 无端口的安全上下文

`media.open` 已经在用：

```
host.media.open({path}) → { url: "https://music.localhost/m/<id>" }
                            ↑ wry 把自定义协议 `music://` 重写为 `https://<scheme>.localhost/`
                              必须 `WebViewBuilderExtWindows::with_https_scheme(true)`
```

| 维度 | 本地 HTTP 端口（现状） | 自定义协议（本方案） |
|---|---|---|
| 端口 | 用户/文档里硬编码 8080，随时冲突 | **不存在**（WebView2 内部路由到壳的处理器） |
| 冲突 | 有 | 无 |
| origin | `http://localhost:8080`（明文、非安全上下文） | `https://<scheme>.localhost`（安全上下文，SW/PWA/混合内容都成立） |
| SSRF | 页面可扫本机所有端口 | 只有壳注册过的那一个名字可达 |
| 谁控制 | 用户手配 | 壳 |

所以 `local.app` 做的事情只有一件：**把「本机进程」接到这个协议入口上**，端口退化成壳内部的实现细节。

## 3. 安全模型（先定这条，否则会变成「远程网页执行本地 exe」）

**远程 manifest 绝对不能指定本地可执行文件。** 那等于任何站点都能让壳跑任意程序。

三层约束：

1. **用户绑定，不是站点声明**：本机可执行文件由用户在壳面板里手动选（`安装本机应用` → 选 exe），
   壳记 `(app_id, exe_path, sha256, args, scheme)` 到 `shell.db` 的 `local_apps` 表。
   文件指纹（sha256）一变 → 回到 `need-confirm`，与插件同款口径。
2. **manifest 只声明「我要一个本机加速器」**：
   ```json
   "x_shell": {
     "permissions": ["net.download", "fs.dir.request", "notify", "local.app"],
     "local": { "scheme": "netdisk" }
   }
   ```
   壳只把它当「期望」；没有对应绑定就回 `unbound`，页面自行降级到远程后端。
3. **最小暴露面**：
   - 子进程只绑 `127.0.0.1`（IPv4）+ 内核分配端口；
   - 每次启动生成一次性 `XSHELL_LOCAL_TOKEN`（32B），壳↔进程全链路带 `Authorization: Bearer`；
   - 进程环境里只注入 `XSHELL_LOCAL_TOKEN`、`XSHELL_APP_DATA`（= `<DataRoot>/apps/<app_id>/data`）、`XSHELL_PORT=0`，
     **不注入 shell token、不注入其它 app 的任何东西**；
   - 跨源访问用白名单：代理层只对「该 app 注册的 origin」回 CORS，其它 origin 一律 403。

## 4. 生命周期

```
页面调 host.local.connect({scheme:"netdisk"})
   ├─ 未绑定 → { ok:false, reason:"unbound" }（面板里给「绑定本机应用」入口）
   ├─ 已绑定  → Spawn(exe, ["--local","--port","0","--data",dataRoot], env{token})
   │            读子进程 stdout 首行握手 {"port":N,"ready":true}（≤10s，超时=启动失败）
   │            记录 (pid, port, token, startedAt)，审计 local.start
   ├─ 启动失败 → { ok:false, reason:"spawn-failed", detail }（含 stderr 末 20 行，脱敏）
   └─ 成功    → { ok:true, url:"https://netdisk.localhost/", expiresAt }
```

- **空闲回收**：默认 10 分钟无请求 → `CTRL_BREAK`（Windows）→ 5s 不退 → kill；审计 `local.stop`。
- **窗口关闭 / 卸载 app / 壳退出**：立即回收；壳退出前等 3s 后强杀（避免僵尸）。
- **单实例**：同一 app 只允许一个子进程；`host.local.connect` 幂等返回同一 `url`。
- **崩溃**：进程退出码非 0 → 审计 `local.crash`，下一次 `connect` 重启，连续 3 次崩溃进入 `failed`（不再自动拉起，面板提示）。

## 5. 请求路径（这是「端口不进页面」的关键）

```
页面 (origin: https://netdisk.xiaozhai.dev)
  fetch("https://netdisk.localhost/api/list?path=/")   ← 页面只知道协议名
        │
        ▼  WebView2 自定义协议处理器（wry custom protocol，https scheme）
  壳的 LocalProxy
        ├─ CORS：origin 命中注册表 → 回 Access-Control-Allow-Origin: <origin> + Vary: Origin
        │        （OPTIONS 预检壳自己答，不下发）
        ├─ 鉴权：注入 Authorization: Bearer <本次 token>（页面永远拿不到 token）
        └─ 转发到 http://127.0.0.1:<内核分配端口>/api/list?path=/
                │
                ▼
         xdrive-locald（128MB 内存、流式读写、Range/ZIP 同样支持）
```

- 端口号只出现在壳的进程表与 `local_apps` 的运行时字段里；**不进 manifest、不进页面、不进审计日志**（审计只记 `port_alloc=ephemeral`）。
- 页面 fetch 失败（未绑定/崩溃/被拒绝）→ 页面按自己的策略降级（本项目：直接用 `https://netdisk.xiaozhai.dev/api`，功能不缺，只是慢）。
- 上传/下载同样走这个入口；大文件仍由壳的 `net.download` 负责落盘（v0.3 已有），不重复实现。

## 6. 消息契约（壳 ↔ 页面）

| 方法 | 入参 | 回包 |
|---|---|---|
| `host.local.status` | `{scheme}` | `{bound, running, url?, since?, reason?}` |
| `host.local.connect` | `{scheme}` | `{ok:true, url} \| {ok:false, reason}` |
| `host.local.disconnect` | `{scheme}` | `{ok:true}`（停止子进程） |
| `host.local.binding` | `{}` | `{apps:[{app_id, scheme, exe, sha256, state}]}`（只回当前 app 自己的，面板另有全量） |

权限：全部要 `local.app`；未声明 → `EPERM` + `data.reason="permission-not-declared"`。
错误码：`EPERM` / `EBOUND`（已运行冲突）/ `EIO`（启动失败）/ `ETIMEOUT` / `ECRASH`。

## 7. 验收矩阵

| # | 场景 | 期望 |
|---|---|---|
| L1 | 未声明 `local.app` 的 app 调 `host.local.connect` | `EPERM`，审计 `local.deny` |
| L2 | 声明了但用户没绑定 | `{ok:false, reason:"unbound"}`，面板出现「绑定本机应用」 |
| L3 | 绑定后首次 connect | 子进程起，页面拿到 `https://netdisk.localhost/`，**页面里 `location.href`/网络面板看不到任何端口** |
| L4 | 端口被占（用户先手动起了一个 18333 的服务） | 仍然成功：内核分配别的端口，页面无感 |
| L5 | 子进程崩溃 | `connect` 重启；3 次后 `failed`；审计 3 条 `local.crash` |
| L6 | 空闲 10 分钟 | 进程退出（`local.stop`），下次 connect 重新起 |
| L7 | 其它 origin 直接请求 `https://netdisk.localhost/` | 403（不进代理） |
| L8 | exe 被替换（sha256 变） | 回到 `need-confirm`，必须用户重新确认才启动 |
| L9 | 同一 app 并发 5 次 connect | 只有一个子进程，返回同一 url |
| L10 | 壳退出 | 子进程 3s 内消失（任务管理器无残留） |
| L11 | 无 `local.app` 能力的老壳 | 页面自动走远程 API，不报错、不白屏 |

## 8. 落地顺序（v0.4）

1. **P0 壳侧**：`local_apps` 表（迁移 v4）、面板「安装本机应用/绑定」、spawn + stdout 握手 + 单实例 + 回收、
   自定义协议 `local://<scheme>` 的处理器（复用 `with_https_scheme(true)`）、CORS 白名单、审计四事件。
2. **P0 验证**：`test-pwa/local-app.html`（用一个 20 行的假 locald 脚本：打印握手、回 `/ping`），跑 L1–L11。
3. **P1 网盘**：`xdrive -local` 模式（同二进制：无鉴权、只读绑 dataRoot、支持 Range/ZIP），
   页面 `host.js` 探测 `local.status` → 命中则 API 走 `https://netdisk.localhost/`。
4. **P1 音乐**：`music` 引擎（`music-dl web` 或自研 locald）按同协议接入，
   页面里把 `http://localhost:8080/music` 换成 `https://music.localhost/`；文档里的 8080 全部标注「仅历史，勿再使用」。

## 9. 与 v0.3 网络红线的关系

- `net.fetch` / `net.download` 对 `localhost` / IP 直连的禁令**保持不变**：本方案不经过 `net.*`，
  走的是壳自己注册的协议，且目标由用户在壳里绑定。
- `https://<scheme>.localhost` 只有「壳注册过的 scheme」可达；未注册的 scheme 在 WebView2 里直接 `ERR_UNKNOWN_URL_SCHEME`，
  不会退化成真实网络请求。
- 新增的 `local.app` 权限在安装审批页里要**单独一行红字**说明风险：「允许此应用在您的电脑上运行您指定的本机程序」。
