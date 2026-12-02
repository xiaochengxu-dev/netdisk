# XShell 应用与插件 · 全生命周期用户故事（网盘视角）

> 用途：把「安装 / 配置 / 使用 / 更新 / 删除」这几件事在 **壳、应用、插件、本地扩展、服务端** 五层里到底谁负责说清楚，
> 并对齐 music-player 已经跑通的做法，找出网盘（云匣 XDrive）还缺什么。
> 依据：`XShell/src/{core,main,manifest,service,db,model,panel}.rs`、`XShell/docs/{xshell-v0.4-应用扩展能力,本地引擎托管与端口治理方案,verification}.md`、
> `music-player/web/js/{plugins,host,app}.js`、`music-player/docs/插件系统设计方案.md`。读于 2026-12-02。

---

## 0. 先把「装在哪」对齐：不是一层，是五层

用户问「插件不是装到 XShell 侧的吗？放到 mf01 要怎么运行？」——混淆来自**同一个词覆盖了三种完全不同的东西**。
按「谁执行、谁持久化、谁授权」切开：

| 层 | 是什么 | 装在哪 | 谁执行 | 谁管安装/更新/删除 | 生命周期终点 |
|---|---|---|---|---|---|
| **A. 壳应用** | 一个远程 PWA（URL + manifest） | 壳的 SQLite 注册表 + `<DataRoot>/apps/<app_id>/` + `webview/<app_id>/` | WebView2 加载远程页面 | **壳**（安装审批 / 检查更新 / 卸载） | 卸载 = 删记录+删私有目录+删 WebView2 分区 |
| **B. 页面插件** | 页面内的一段 JS（如音源） | L1 随站点 `web/plugins/<id>/`；L2 壳给该应用的私有目录 `apps/<app_id>/data/plugins/<id>/`；L3 远程 URL | **页面**（`eval` 注册 provider） | **应用自己**（扫描/确认/启用/配置/删除） | 应用卸载 → L2 整目录被壳删；L1 随站点更新 |
| **C. 本地扩展** | 用户自己的本地 exe（如音源引擎） | 不进任何仓库；exe 路径由用户选、由**应用**保存（插件配置里） | 壳 spawn 它（`127.0.0.1:<动态端口>`） | 应用负责安装/删除/配置；壳只做「开关 + 转发 + 只记参数 hash」 | 应用关闭 → 壳杀进程；`svc.forget` → 删确认记录 |
| **D. 服务端能力** | 网盘的存储驱动 / 鉴权 / 打包 | **mf01** 的 `~/.config/xdrive/config.json` + systemd | mf01 上的 Go 进程 | 部署流水线 + 你改配置 | `systemctl stop` + 数据保留/迁移 |
| **E. 壳自身** | XShell.exe | 用户机器 | — | 用户重新构建/装新 exe（**壳没有自更新**） | — |

**所以：**

- 「插件装到 XShell 侧」只对 B 的 **L2 文件**成立（文件确实躺在壳的数据目录里），但**启用/配置/删除的决策在页面**；
- C 是唯一「真的要壳执行本机程序」的层，而壳刻意**不保存 exe 路径和参数**，只存一份用户确认过的参数 hash；
- 网盘的「接 COS / SeaweedFS」不属于 A/B/C 任何一层，它是 D：**必须放服务端**，因为
  1. 凭据不能进页面、不能进壳（壳是用户机器，多设备会各存一份，泄露面 ×N）；
  2. 文件要被**所有设备**看到，放壳里就成单机网盘；
  3. 上传/下载要流式落盘、要 ZIP 打包、要 Range —— 这些都要一个 24h 在线的进程。
- 网盘在壳里「安装」的只是 A：那个 PWA 页面（manifest + 三项权限）。

---

## 1. 安装

### 1.1 故事 A1：用 URL 安装一个应用

> 作为用户，我在壳面板点「安装应用」，粘贴 `https://netdisk.xiaochengxu.dev/`，想先看清它要什么权限再决定装不装。

**壳实际做的事**（`install.fetch` → `manifest::fetch_manifest` → 审批页 → `install.commit`）：

1. 规范化输入 URL（必须 http/https，去尾斜杠）；
2. 先按 JSON 当 manifest 解析；失败则把响应当 HTML，找 `<link rel="manifest">`，再拉那个 manifest。
   - 找不到 link → 报「该页面未声明 `<link rel="manifest">`，无法作为 PWA 安装」；
   - manifest 非法 JSON / `start_url` 与 manifest **不同源** → 拒；
   - `x_shell.min_shell_version` 高于当前壳 → 拒（网盘写的是 `0.3`）；
   - `x_shell.net_hosts` 只允许静态域名（可 `*.` 前缀），**IP、中间通配、带端口一律拒**；
   - 权限只保留壳认识的，不认识的进 `unknown_perms`（审批页黄条提示「本版壳不认识，已忽略」，**不阻断安装**）；
   - 顺带下载图标（≤4MB）。
3. 审批页展示：名称 / 来源 / manifest 地址 / 最低壳版本 / 申请权限（**默认全开，可逐项关**）/ 出网白名单；
   若声明了 `fs.dir.request`，还可以当场申请共享目录（slug + 读写模式，目录由壳在 Data Root 下创建）。
4. 点「安装」→ `install.commit`，落库：应用记录（origin/start_url/名称/manifest 快照+**sha256 hash**/declared 权限/hosts）、
   基线权限、用户批准项（**只能在 declared 上限内**）、自有目录授权。
   **任一步失败就回滚**（删库 + 删目录），不留半装中间态。
5. 打开应用时：每次重签 `session_token`；导航守卫只允许停在注册 origin 内；每个应用一个独立 WebView2 UserDataFolder。

**网盘侧现状**：manifest 声明 `min_shell_version: 0.3` + `net.download / fs.dir.request / notify`；
`start_url` 用 `./`、`id: "/"`，与 manifest 同源 ✅。安装这条链**不需要网盘改任何东西**。

**坑**：`notify` 是我们没用的权限（目前没有通知功能）。声明了却不用，会让用户在审批页多勾一项——**建议删掉**，
需要时再加（加权限会触发一次重新审批，别为"以后可能用"预留）。

### 1.2 故事 A2：安装完成后第一次打开

> 作为用户，我装完点开，希望它要么能用，要么清楚告诉我差什么。

壳给页面注入桥（`window.XSHELL` / `__XSHELL_EV__`），页面用 `host.has(cap)` 探测，**不能按版本号猜**。
网盘的 `host.js` 已经是这个口径（`has()` + `CAPS` 表 + `hasPerm()`）。

**缺的一环**：`hasPerm()` 只看权限是否**声明并批准**，但调用失败（`EPERM`、用户后来撤销、下载类型未批准）时，
网盘目前只把错误抛给 `XUI.ui.toast`，没有「去壳面板批准」的引导。→ 见 §9-P1。

### 1.3 故事 B1：装一个页面插件（music-player 的做法）

> 作为用户，我想加一个音源插件，但我得先知道它能干什么、它会不会偷偷联网。

music-player 的实现（`web/js/plugins.js`）：

- **来源三层**：L1 `web/plugins/<id>/{plugin.json,main.js}`（随站点发布，`web/plugins/index.json` 是清单）；
  L2 `<DataRoot>/apps/<app_id>/data/plugins/<id>/`（要 `fs.dir.request` + `fs.dir.external`，用 `fs.list/fs.read` 读）；
  L3 远程 URL（默认关）。
- **扫描**：读 L1 清单 → `fs.list` 私有目录 → 解析 `plugin.json`（id/name/version/hosts/config/capabilities/`unofficial`）+ `main.js` →
  校验（id 合法、capabilities 在允许集、hosts 是静态域名）→ 建表。
- **状态机**：`discovered → disabled | need-confirm | need-config | loading → ready | error | host-denied`。
  - 指纹 = hash(`plugin.json` + `main.js`) 存 localStorage；**文件一变 → `need-confirm`**，必须用户重新确认（不能借"保存配置"绕过）。
- **启用**：确认框（名称/版本/来源/声明的 hosts/`unofficial` 红标）→ 逐个 `net.hosts.request` 申请主机 → 执行 `main.js` → 注册进 `sources`。
- **配置**：`plugin.json.config[]` 生成表单；URL 类字段变化后要重新申请主机；必填缺失 → `need-config`。
- **删除**：`fs.remove(plugins/<id>, recursive)` + 清 state；私有目录随应用卸载被壳整目录删除。
- **冲突**：同 id 以 L1 优先；壳侧按 `(app_id, service_id)` 记录，重复 service id 会互相覆盖 → 应用必须自己拦（music-player 显示「service.id 冲突」并禁用按钮）。

**结论**：插件是**应用自己的事**，壳只给 `fs.*` / `net.*` 授权。网盘**不需要页面插件**：
存储后端是服务端配置（§D），前端没有"换驱动"的热插拔需求。

### 1.4 故事 C1：装一个本地扩展（音源引擎 / 潜在的本机加速器）

> 作为用户，我要用某个本地引擎，但我不想记 8080、不想它对着局域网裸奔。

壳 v0.4（工作区已实现，`src/service.rs` + `docs/xshell-v0.4-应用扩展能力.md`）：

1. 应用 manifest 声明 `permissions: ["svc.local"]`，用户安装/更新时批准一次；
2. 应用设置页点「安装」→ `svc.install {id, args, health}` → **壳**弹系统文件框让你选 exe →
   再弹**原生确认框展示完整命令行**（exe + args）→ 用户确认后，壳只写 `(app_id, service_id, spec_hash)`；
   `spec_hash = FNV(exe + args + health)`，**壳不保存 exe 路径和参数**；
3. 应用把 `exe` 路径存进自己的插件配置（`serviceExe`）；
4. 启动：`svc.start {id, exe, args, health}` → 壳校验 hash 一致（不一致 = `EPERM`，要求重新确认）→
   `bind(127.0.0.1:0)` 取空闲端口 → `{port}` 占位替换 → spawn（`CREATE_NO_WINDOW`）→ 放进 Job 对象（`KILL_ON_JOB_CLOSE`）→
   健康轮询 250ms × 15s（失败换端口重试 3 次）→ 返回 `baseUrl = https://svc.localhost/<id>`；
5. 页面/插件之后只写 `https://svc.localhost/<id>/...`：`net.fetch` 内部改写成 `127.0.0.1:<port>`，
   自动登记该 loopback（不弹框）、审计只记逻辑主机和路径前 40 字符，**任何配置/截图/日志里都没有端口**；
6. 停止/忘记：`svc.stop` / `svc.forget`（停进程 + 删 hash；**不删你的 exe**）；关应用窗口 → `stop_app` 一起收掉。

**和网盘的关系**：网盘现在**不需要** `svc.local`（上传/下载/预览都能在浏览器里完成）。
只有将来做「本地文件夹双向同步 / 离线缓存 / 端侧转码」才需要——那时再加权限（会触发一次重新审批）并让 manifest 声明。

### 1.5 故事 D1：网盘后端的「安装」

> 作为站长，我一次把服务端装好，之后每次 `git push` 就自动更新。

`deploy/xiaozhai/install-mf01.sh`（幂等）：建目录 → 生成生产 config（随机会话密钥 + 随机初始密码，只存 sha256）→
装 systemd unit（`User=boyce`、`ProtectSystem=strict`、只读写 `~/xdrive` 与 `~/.config/xdrive`）→
装 nginx vhost 到 router 容器 → reload。代码与配置分离：**配置不进仓库**，密钥只在 mf01。

---

## 2. 配置

### 2.1 壳侧配置（应用维度）

| 配置 | 在哪改 | 生效 | 注意 |
|---|---|---|---|
| 单项权限开关 | 面板 → 应用详情 → 权限与目录 | **实时**（运行中窗口的处理器共享同一份授权集合） | 只能在 manifest `declared` 上限内打开；基线权限不可关 |
| 目录授权 | 同上：自有目录（安装自动）/ 安装时申请的共享目录 / 外部目录（`fs.dir.pick` 用户选） | 实时 | 撤销 `fs.dir.request` → 申请型目录授权**同步失效**；撤销 `fs.dir.external` → 外部目录 + 媒体句柄 + 下载记录一起失效 |
| 网络主机 | 同上：静态白名单（manifest）+ 运行时批准（`net.hosts.request`，**每个 app 上限 10 条**） | 实时 | 静态只允许 443；其它端口必须逐条运行时批准 |
| 下载类型 | 同上：`net.types.request`（图片/音频/视频/PDF 等） | 实时 | 危险扩展名（exe/js/svg）永远拒 |
| 一键全部撤销 | 同上 | 实时 | 保留基线与自有目录，清 hosts/types/媒体句柄 |
| 扩展确认 | 应用内触发，壳弹框 | 记录 hash | 参数一变必须重新确认 |

**这条设计值得网盘学**：`fs.dir.request` 被撤 → 目录授权自动失效，不用应用自己监听。网盘的 `host.js` 在下载时
`ensureDownloadDir()` 会走 `fs.dir.request`，但**没有处理"用户刚撤销了它"**的老目录句柄失效场景（壳会拒，页面只显示错误）。

### 2.2 应用侧配置

- music-player：插件 `config[]` 表单 + `serviceExe`（本地扩展路径）+ `baseUrl`（逻辑地址，启动后注入）；
  全部存在 localStorage（per-app WebView2 分区里），**卸载即清**。
- 网盘：没有本地配置（会话 Cookie 由服务端管，路径/排序/最近在 localStorage）。**这是对的**：
  网盘的"配置"（驱动、凭据、配额）都在服务端，卸载重装不该丢任何东西。

### 2.3 配置变更的连带影响矩阵（容易漏）

| 变更 | 连带后果 |
|---|---|
| manifest 收缩权限 | 更新时**自动吊销**超出新 declared 的授权（无需审批）；若它带着目录/媒体，一并失效 |
| 撤销 `fs.dir.request` | 申请型目录授权删除；应用再 `fs.read` 会 `EPERM` |
| 撤销 `fs.dir.external` | 外部目录授权删除 + 该 app 的媒体句柄全删（正在播的会 404） |
| 改扩展 `args` | hash 变 → `svc.start` 拒 → 必须重新 `svc.install` |
| 插件文件变化（指纹变） | 回到 `need-confirm`，运行中的旧行为**不会**继续被当作可信（需用户确认后才重新加载） |
| 应用 origin 变化 | 更新被拒：「需卸载后重新安装」 |

---

## 3. 日常使用（网盘主路径）

- **拖进来上传**：OS → 页面，`webkitGetAsEntry()` 递归目录，保持相对路径；8 MiB 分片 + 续传。
- **批量下载**：壳内 → `host.net.download`（壳负责落盘、类型审批、进度、去重）；
  浏览器 → `POST /api/zip` 流式拿一个 ZIP。**同一份 UI，两条传输路径，靠 `host.has()` 分流**。
- **预览**：图片/视频/音频/PDF/文本/Markdown 全走 `GET /api/download`（Range 206），不需要壳能力。
- **降级**：壳版本太旧（没有 `net.download`）→ `host.download()` 明确 reject「需要 v0.3」，前端回退浏览器下载；
  不在壳里 → 浏览器路径。

---

## 4. 更新

### 4.1 站点自更新（应用自己的更新）

music-player 的口径（网盘已照抄）：发布流水线注入 build-id 到三处 → 页面 `<meta name="build-id">` →
`pwa.js` 每 60s 拉 `build.json`（`no-store`、SW 不拦）→ 与 meta 不一致 → 后台标签直接刷，前台 3 秒倒计时可取消 →
刷新先让新 SW 接管，避免"旧页面 + 新缓存"白屏；用 `sessionStorage` 记尝试次数防死循环。
**这条不需要壳参与**，网盘已经在跑（今天四次发布都验证过）。

### 4.2 壳侧应用更新（manifest 变了）

`apps.check_update`（面板菜单，**手动触发，没有定时检查**）→ 后台拉 manifest → `apply_update`：

| 情况 | 行为 |
|---|---|
| manifest hash 相同 | `onUpdateNone()`「已是最新」 |
| origin 变了 | 报错，要求卸载重装（安全：不让同一"应用"悄悄换站点） |
| 只有内容变化 / 权限收缩 / hosts 收缩 | **静默** `update_manifest`（自动吊销超出项）+ 运行中应用同步权限 |
| **新增权限 或 hosts 变化** | 弹**重新审批页**（显示新增/移除），确认后按新清单覆盖授权 |

**网盘要注意**：如果哪天 manifest 加权限（比如 `svc.local` 或 `fs.dir.external`），用户必须手动点「检查更新」才会看到 ——
应用自己**无法**发起更新检查。所以「加权限」这件事在产品上要提前一个版本放风（例如页内提示"新版本需要新的本地能力，请在壳面板检查更新"）。

### 4.3 插件更新

L1 随站点发布（指纹变 → `need-confirm`）；L2 用户自己放文件（同上）；两者都不会静默换代码。

### 4.4 本地扩展更新

`args`/`exe`/`health` 任一变化 → hash 变 → 重新确认；旧实例先停再起。

### 4.5 壳自身升级

- `min_shell_version` 在安装时挡；老壳遇到新权限记为 `unknown`（黄条提示、不阻断）；
- 应用用 `has(cap)` 降级，不按版本号猜；
- **壳没有自更新**：用户必须重新构建/安装 exe —— 这也是为什么"给壳加新能力"必须先在应用侧做好降级。

### 4.6 网盘后端更新

`git push` → webhook → 双门禁（check-web + go vet/test）→ 交叉编译 → **原子替换二进制**（`mv`）→
systemctl restart → 本机 healthz + 公网自校验（healthz buildId / sw.js VERSION / 首页 / manifest）→
失败不动线上；回滚 = 备份目录里的 `netdisk-bin-*` / `netdisk-web-*.tar.gz`。

---

## 5. 删除 / 卸载

### 5.1 卸载应用（壳的三步，`main::uninstall`）

1. **关窗**（同时吊销会话、收浮层/热键/下载/扩展进程、删媒体句柄、保存窗口位置）；
2. `core.uninstall`：删注册表（**级联**删权限、目录授权、`svc_approvals`）+ 删 `apps/<app_id>/` 私有目录；
3. 删 WebView2 存储分区 `webview/<app_id>/`（重试 5 次，因为 WebView2 可能还没完全释放句柄）。
   面板确认文案：「将删除其权限、目录数据与本地存储分区，且不可恢复」。

**对网盘意味着**：卸载只清**本机**（Cookie、localStorage 的"最近/路径/剪贴板"、SW 缓存）——
**mf01 上的文件一个都不会少**。用户容易误会成"删应用=删文件"，这是 P0 要补的文案（§9）。

### 5.2 删插件

应用内 → `fs.remove` 递归删 L2 目录 + 清 state + 从 sources 注册表摘掉；L1 只能等站点更新。
若插件带 service：先 `svc.stop`，再 `svc.forget`（否则壳里留着一条已确认的 hash）。

### 5.3 移除本地扩展

`svc.forget` = 停进程 + 删确认记录；**不删 exe**（exe 是用户自己的东西）。应用侧同时清 `serviceExe`/`baseUrl`。

### 5.4 网盘后端下线 / 迁移

`sudo systemctl disable --now xdrive` + 撤 vhost（router reload）+ 数据按驱动处理：
local → 直接搬 `~/xdrive/data`；SeaweedFS → 保留 `~/xdrive/seaweedfs-data` 或导出 bucket；
COS → 数据本来在云上。**迁移 = 改 config 的 driver 段，不需要重装**。

---

## 6. 异常与回滚矩阵

| 场景 | 谁兜 | 现在的结果 |
|---|---|---|
| 安装第 3 步失败 | 壳 | 回滚删库 + 删目录，不留半装 |
| 审批页点取消 | 壳 | 不写任何记录 |
| 页面偷偷换 exe | 壳 | `svc.start` 的 hash 与确认记录不符 → `EPERM` |
| 扩展端口被抢 | 壳 | 健康检查失败 → 换端口重试 3 次 |
| 扩展崩了 | 壳 | `status` 用 `try_wait` 回收，不假装 running；下次 start 重起 |
| 壳崩了 | OS | Job 对象 `KILL_ON_JOB_CLOSE` 兜底杀子进程 |
| 插件文件被改 | 应用 | 指纹变 → `need-confirm`，不能自动跑 |
| 插件声明的 host 未批准 | 应用 | `host-denied`，插件不加载 |
| 站点发版 | 流水线 | 门禁不过就不发布；线上自校验不过 = 作业失败（不动线上） |
| 发坏了要回滚 | 人 | 备份 tar + 旧二进制，rsync/`install` 回去 |
| 令牌过期/被篡改 | 壳 | `EAUTH`（每次开窗重签，进程重启全部重认证） |
| 跨源跳转 | 壳 | 导航守卫拦截 |

---

## 7. 多设备 / 多人 / 离线

| 维度 | 今天的行为 | 要小心 |
|---|---|---|
| 多设备 | 应用记录、权限、目录授权、扩展确认都是**每台机器各自一份**（壳是本地 SQLite） | 换机器要重装、重审批、重选 exe；网盘文件在服务端，所以**数据是共享的**，壳侧状态不是 |
| 多人 | 壳无多用户；网盘是单用户密码 | 网盘要在多设备同时登录 → 会话是签名 Cookie，天然支持 |
| 离线 | 壳缓存应用壳（SW），页面可离线打开；**网盘已做只读缓存**：最近浏览过的目录落 localStorage，离线/连不上服务器时列表照常显示（横幅带缓存时间），写操作统一提示需要联网 | 别把网盘做成"离线可编辑再同步"，那是本地优先应用的复杂度 |

---

## 8. 现状对照

| 能力 | XShell | music-player | 云匣 XDrive |
|---|---|---|---|
| URL 安装 + manifest 审批 | ✅ | ✅（manifest 完整） | ✅（`min_shell_version 0.3`） |
| 权限实时开关 / 目录授权 / hosts | ✅ | ✅（L2 目录、net.hosts.request） | ⚠️ 只声明了权限，UI 未做"被拒后引导" |
| 检查更新（manifest diff） | ✅（手动） | ✅ | ⚠️ 没有入口/提示，靠用户自己点 |
| 站点自更新（build-id） | — | ✅ | ✅（流水线注入 + 前台提示） |
| 卸载零残留 | ✅（三步 + 重试） | ✅ | ⚠️ 文案没解释"文件不删" |
| 页面插件体系 | 提供 fs/net 原语 | ✅ L1/L2/L3 + 指纹 + 状态机 | ❌ 不需要 |
| 本地扩展（svc.local） | ✅ v0.4（工作区，未发版） | ✅ 已接（serviceExe/baseUrl/冲突检测/自动拉起） | ❌ 不需要（暂无本地引擎） |
| 服务端存储驱动 | — | — | ✅ local / SeaweedFS / COS |
| 审计 | ✅ JSONL | 插件状态 | 服务端访问日志 |

---

## 9. 网盘要补的（按优先级）

**P0（不改壳，只改网盘）——已完成 2026-12-02**
1. ✅ **删掉 `notify`**：manifest 现在只声明 `net.download`、`fs.dir.request`；`check-web` 加了权限白名单（多声明一个就红）。
2. ✅ **卸载文案**：README + 关于对话框写清「卸载应用/清缓存只动本机，文件在服务器上」。
3. ✅ **权限被拒的引导**：`host.download()` / `fs.dir.request` 失败统一提示「XShell 面板 → 云匣 → 权限与目录」。
4. ✅ **更新提示**：README 写明「壳侧更新要手点『检查更新』；站点自身更新是自动的」。

**P1 —— 已完成 2026-12-02**
5. ✅ **离线状态**：`js/cache.js` 缓存最近 40 个目录；离线/连不上服务器时只读打开并显示缓存时间；恢复网络自动刷新；
   写操作由 `api.js` 统一挡下并提示需要联网；启动时 `me()` 失败不再拦在登录页。
6. ✅ **下载降级**：壳无 `net.download` → 直接走浏览器保存；壳拒绝（EPERM/类型审批/启动失败）→ 有 File System Access API 时降级保存并说明原因。
7. ⬜ **可选的本地加速器**：真要做「本机文件夹↔网盘同步」再引入 `svc.local` + 一个 `xdrive-locald`（`--port {port}` + `/health`），
   manifest 加 `svc.local` —— 注意这会触发用户重新审批，要提前一个版本说明。

**已补（不在原清单）**
- ✅ **退出登录 / 清空本机缓存 / 关于**：右上角「⋯」。之前根本没有退出入口。

**P2（产品决定）**
8. ✅ **分享链接（只读）** 已落地：服务端能力（D 层），创建/撤销在页面，公开页由服务端渲染，不经壳。WebDAV 仍未做（同样只需在 config 加开关）。

---

## 10. 给壳 / 给应用的建议（读代码发现的问题）

| 编号 | 问题 | 影响 | 建议 |
|---|---|---|---|
| G1 | 壳**没有定时检查更新**，只有手点 | 站点发了新权限，用户永远看不到 | 启动后 5 分钟 + 每 24h 静默拉一次 manifest，只在"权限变化"时提示（[实现计划](./XSHELL-G1-G2-PLAN.md)） |
| G2 | 面板**没有 svc 管理页**（grep 无命中） | 用户想单独停掉某个扩展只能开应用 | 应用详情加「应用扩展」一节 + 面板停止/忘记 IPC（[实现计划](./XSHELL-G1-G2-PLAN.md)） |
| G3 | 面板**没有 svc 管理页**（grep 无命中） | 用户想单独停掉某个扩展只能开应用 | 面板应用详情加一行「扩展：运行中/已确认」+ 停止/忘记 |
| G4 | `svc.localhost` 只经 `net.fetch` 反代，**没有自定义协议** | `<audio src>`、`<img src>` 这类"浏览器自己发请求"的用法走不通 | 需要时照 `media.rs` 补 `svc` 协议 handler（文档已列为 v1 明确未做） |
| G5 | 网盘未声明却使用 `notify` | 多一项权限、少一分信任 | 删 |
| G6 | 网盘 `host.js` 只探测能力，不处理"批准后又被撤销" | 静默失败 | 失败路径统一走"权限引导" toast |
