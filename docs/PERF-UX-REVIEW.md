# 云匣 XDrive · 性能 / 更新 / 选型 / 配置 / 界面 评审

> 2026-12-02。回答「性能能不能优化、要不要上 Vue、COS 配置页要不要做、界面能不能更像资源管理器」。
> 每条先给结论，再给依据；标 ✅ 的是本轮已落地，标 ⏭ 的是建议下一轮。

## 0. 基线（实测，不是感觉）

| 指标 | 数值 | 说明 |
|---|---|---|
| 静态文件 | 39 个要压缩的文本资源（25 个业务 JS + 6 个 XUI JS + 8 个 CSS + html/json/svg） | `node tools/precompress-web.js` 实测 |
| 体积 | 520 KB → 148 KB（gzip -9，-72%） | 同上 |
| 首屏请求 | ~40 个（含图标/manifest） | 浏览器 network |
| 线上链路 | ~~香港 nginx → frp 20072 → mf01 router → 静态/XDrive~~ → **静态文件已在香港本地服务**（`/srv/sites/xiaochengxu/netdisk/current`，容器 `127.0.0.1:8082`，边缘本地反代） | 2026-12-03 复核：容器直取 0.3ms、公网单资源 21–38ms、304 再验证 15–22ms。旧的「一次 RTT ≈ 50–120ms」是 mf01 时代、且只对**后端插件**（XDrive）成立 |
| 关键结论 | **带宽不是瓶颈**；迁移后「请求次数」也不再是主要成本（h2 复用连接，单请求约 20ms），**串行链与首屏门槛**才是 | 2026-12-03 复核更新 |

旧行为里有两处「纯白烧」的往返：

1. `sw.js` 对所有静态资源 cache-first **每次都后台回源校验**：一页 30+ 个文件 = 30+ 次 RTT；
2. `pwa.js` 每 60 s 轮询 `build.json`，且每次切回标签页都 `reg.update()`（再拉一次 `sw.js`）。

## 1. 纯静态 + 静态缓存压缩 —— 已在做，补了最后一段 ✅

结论：**站本来就是纯静态**（无构建、rsync 直发），wire 上也有 gzip；缺的只是「预压缩」和「同一构建别反复校验」。

- ✅ `tools/precompress-web.js`：发布时把文本资源压成同目录 `.gz`（level 9），nginx `gzip_static on` 直接吐，线上零 CPU；源文件没变就跳过，源删了顺手清孤儿 `.gz`；`--check` 供门禁用。
- ✅ 流水线（webhook `projects/netdisk.sh`）在 `inject_build_id` **之后**跑预压缩（顺序错了 `sw.js`/`index.html` 的 `.gz` 会是旧内容）；`tools/deploy.ps1` 手工兜底同样加了这一步。
- ✅ `deploy/xiaozhai/90-netdisk.conf`：`gzip_comp_level 6 → 5`（动态压缩只是兜底，真值来自 `.gz`），并 `deny` 掉直接访问 `*.gz`。
- ✅ `sw.js`：同一 build-id 内 **10 分钟内不重复回源校验**（本地开发 VERSION 不是 build-id 形状，行为不变，改文件立刻生效）。

**不建议做的两件事**（避免过度优化）：

- 不做「打包成 1 个 JS/CSS」：收益主要在首次请求数，而 SW 装好后资源全在本地；代价是破坏「零构建 + 每文件 `node --check` + selftest 逐文件加载 + vendor 可整体替换」这套已经验证过的发布契约。
- 不做「带内容哈希的 immutable 缓存」：站内资源没有哈希文件名，`immutable` 一年会把发布后的旧文件钉死在浏览器里；现在 `no-cache` + SW 自己管版本是对的。真要 immutable，得先上构建产物哈希，属于上面那条打包方案的一部分。

## 2. 自动更新 / build-id —— 机制已完整，本轮修的是「更新的副作用」✅

现状（已有，不动）：`inject_build_id` 三处注入 —— `build.json`（探针）、`sw.js` 的 `const VERSION`（换缓存名）、每个页面的 `<meta name="build-id">`（页面自证）；`pwa.js` 比对页面 build-id 与 `build.json`，不一致就 3 秒倒计时刷新，`sessionStorage` 记次数防止刷新风暴。线上自校验也断言 `healthz.buildId` + `sw.js` 版本一致。

本轮改的三点（都是「省流量 / 别打断用户」）：

- ✅ 轮询只在**页面可见**时跑，60 s → 5 min；切回标签页的 `reg.update()` 也节流到 5 min。
- ✅ **上传中 / 有对话框 / 正在预览时不自动刷新**：改成横幅提示，等空闲（state 变更）再走 3 秒倒计时 —— 否则 3 秒倒计时刚好掐断一个上传中的分片连接。
- ✅ 预缓存单项加 15 s 超时：链路抽风时单个请求挂住会让 `install` 永远不完成，新 worker 卡在 installing。

## 3. Vue + Pinia —— 不建议重写 ⏭（有更好的折中）

结论：**不是性能问题，是工程契约问题；现在换不划算。**

| 维度 | 现在 | 换 Vue+Pinia |
|---|---|---|
| 状态层 | `state.js`：单例 + `subscribe(fn, reason)` + 视图只读 → 已经是「store + 按 reason 重绘」，语义和 Pinia 的 state/getter/action 基本同构 | 要重写 20 个模块的读状态路径 |
| 列表性能 | 固定行高窗口化，1 万条目只渲染可见 ± overscan 的行 | `v-for` 1 万条必须再上虚拟滚动，否则更差；Vue 的响应式对 1 万条目数组有额外开销 |
| 发布契约 | 零构建：`node --check` 逐文件 + rsync 直发 + selftest 直接引用同一份源码 | 需要 Vite/构建产物 + vendor Vue/Pinia（~130 KB），`check-web`、`selftest`、`verify_static`、流水线全要改 |
| 收益 | 小（表单/列表这类屏没有复杂状态图） | DX 提升，但要先交「构建产物哈希 / immutable / 打包」那套基础设施的学费 |

折中方案（低成本、不破坏契约）：保持零构建，把 `state.js` 的 action 命名与分层对齐 Pinia 习惯（`state/`、`actions/`、`selectors`），并在 `test/selftest.html` 里补 store 断言。如果将来真的要用 Vue：单独开分支、Vite lib 模式、先只迁一个页面（登录/设置），验证 SW 与发布管线稳定后再谈全量。

## 4. COS 凭据配置 / 配置页 —— 现状已是「配置式」，缺的是自助 UI ⏭ 建议做

现状：`deploy/xdrive/config.example.json` 已经把 local / seaweedfs / cos 三段示例写清楚；真值只在 mf01 的 `~/.config/xdrive/config.json`(600) 或 systemd `EnvironmentFile`；切换存储只改 `driver` + `s3.*`，代码不动（验收 A9）。所以「配置式」这件事已经成立。

用户说的「方便自己配完」缺的是**不用 SSH 就能配**。建议方案（约 1.5 天）：

1. `GET /api/config`：脱敏视图 —— `driver`、`s3.endpoint/region/bucket/path_style`、`access_key` 只回前 4 + 后 2（`AKID****abcd`）、`has_secret: true/false`；**secret 永不返回**。
2. `PUT /api/config/storage`：只允许改 `driver` 与 `s3.*`（`auth` 段一律不动）；写 `tmp → fsync → rename`，权限 600；校验复用 `config.Validate()`。
3. `POST /api/config/test`：用候选配置构造一个临时 driver 做 `EnsureBucket` + `List("/")`，成功/失败都原样返回，不落盘、不影响运行中的驱动。
4. 热切换：`Server` 现在持有构造期注入的单个 `driver.Driver`，改成 `atomic`/`RWMutex` 包一层取用点即可（handler 已经在用 `s.drv`，改动集中）；切换失败自动回滚旧驱动。
5. 前端：侧栏加「设置」→ 对话框（存储 / 账号 / 关于）。存储页给预设：`local` / `SeaweedFS(127.0.0.1:18333)` / `腾讯云 COS`（选 region 自动填 `https://cos.<region>.myqcloud.com`、`path_style=false`、bucket 提示 `name-APPID`）；「测试连接」按钮；保存时二次确认「已有文件不会迁移」。
6. 安全红线（延续 AGENTS §0）：secret 只写不读；`X-XD-Request: 1` + 会话；日志里不出现 key；`/api/config*` 走同一套鉴权，不新增匿名口。

不建议做的：把 COS key 放到浏览器 localStorage / URL 参数 / 前端配置页里 —— 那是把「服务端凭据」降级成「页面凭据」，和红线冲突。

## 5. Windows 风格界面 + 上级文件夹 —— 本轮已做 ✅

- ✅ 新增 `web/js/fileicons.js`：Windows 11 风格的**彩色类型图标**（黄色文件夹、白页折角、PDF 红、表格绿、演示橙、代码蓝、音频紫、压缩灰、图片/视频…），全部内联 SVG、零外链；`iconFor()` 按 kind + 扩展名分派。
- ✅ 列表 / 网格 / 预览统一走这套图标（列表 20 px、网格 48 px）；非图片网格去掉缩略图底板，就是「图标 + 名字」。
- ✅ 「.. 上一级」行：只在「我的云盘」非根目录出现，列表和网格都有；不参与选择集（Ctrl+A / 框选都不会选到它），单击即回上一级，可当拖放目标（把条目拖到 `..` 上就是移到上一级）；搜索 / 回收站 / 最近不出现。
- ✅ 间距口径对齐资源管理器：列表行高 34 → **32**、列头 30 → **28**、网格单元 148×150 → **124×112**、单元缝 10 → **8**、列宽 158/118/96 → **144/108/88**、图标与名称 gap 8 → **6**；网格布局坐标统一由 JS 的 8px `PAD` 决定（CSS 不再叠加内边距，左右上下一致）。
- 后续可继续贴 Windows 的地方（按性价比排序）：列宽可拖拽、缩略图尺寸档位（小/中/大图标）、工具栏「查看/排序」合并成菜单、地址栏做成胶囊分段、明暗跟随系统。

### 5.1 目录切换过渡与误点击防护

目录切换通常在几十毫秒内完成，双击文件夹后手快的第三下（或慢一点的第二下）很容易落在**刚换上来**的新内容上，
比如「..」行下面第一个文件夹 —— 误开、误选。这轮加了三层：

| 层 | 行为 | 时长（默认动效） |
|---|---|---|
| 渐出 | `state.loading` 变 true：旧列表压到 45% 并淡出，顶部工具条下沿出现 2px 加载条 | `--d-fast`（120ms） |
| 停留 | 至少停 **160ms** 再揭盖，避免「一闪而过」看不出切换 | 160ms |
| 渐入 | 数据进 state、视图重绘后的下一拍揭盖：去掉压暗，新内容淡入 | `--d-fast`（120ms） |
| 误点防护 | 加载期保护层挡住全部点击；揭盖后 **180ms** 内全部拦，**500ms** 内「续击」（`detail>=2` / `dblclick`）继续拦 | — |

实现上没动 `app.js`：新增 `web/js/navfx.js`（订阅 `XD.state` 的 `loading` 翻转 + 注入保护层 + 捕获阶段拦事件）
与 `web/css/navfx.css`（只消费 XUI 令牌；`data-motion="reduced"` 时过渡近似瞬时、加载条改静态）。
`tools/mock-api.mjs --list-delay 3000` 可以稳定复现加载态，自检台新增 `navfx.isBlocked` 三种时间窗的断言。

## 6. 参考 music-player 的部分（第 0 条）

| music-player 的做法 | 网盘是否采用 | 原因 |
|---|---|---|
| 发布流水线注入 build-id（`lib/inject-build-id.sh`） | 已是同一份 | 两个仓共用 webhook 的 lib |
| SW 同一构建 10 分钟内不重复回源 + 预缓存超时 | ✅ 已移植 | 本仓最大的白烧往返 |
| 导航**缓存优先** + 后台刷新（秒开壳） | ❌ 未采用 | 网盘在线时必须先拿到最新 HTML：build-id 自愈 + 刷新风暴的代价更大；离线回落已足够 |
| 独立 `offline.html` | 暂不 | 现在内联 503 文案覆盖了「壳没缓存好」的场景 |
| `web/js/build.js` 构建号注入/自动刷新 | 本仓等价物是 `pwa.js` + `build.json` | 口径一致 |

## 7. 本轮改动清单

- `web/sw.js`：缓存时间戳 + 同构建免回源 + 预缓存超时；预缓存清单加 `js/fileicons.js`。
- `web/js/pwa.js`：可见性节流、5 min 轮询、上传/弹窗/预览期间延迟刷新、`reg.update` 节流。
- `web/js/fileicons.js`（新）：Windows 风格图标集。
- `web/js/listview.js` / `web/js/gridview.js`：图标分派 + 「..」行（含框选/键盘/拖放几何偏移、选择集隔离）。
- `web/js/app.js`：注入父级条目、`onUp` 绑定。
- `web/js/config.js`：间距常量（行高 / 网格单元 / 缝）向资源管理器口径收拢。
- `web/index.html` / `web/test/selftest.html`：加载新模块。
- `web/css/app.css`：图标尺寸、`.is-parent`、网格去掉缩略图底板、行高与列宽收紧。
- `web/js/navfx.js` + `web/css/navfx.css`（新）：目录切换的压暗/加载条/淡入 + 误点击防护。
- `web/index.html` / `web/sw.js`：加载并预缓存 `navfx`；`tools/mock-api.mjs` 加 `--list-delay`。
- `tools/precompress-web.js`（新）+ `.gitignore` + `tools/deploy.ps1` + webhook `projects/netdisk.sh`：预压缩接入发布。
- `deploy/xiaozhai/90-netdisk.conf`：预压缩口径 + `gzip_comp_level 5` + `*.gz` deny。

## 8. 验收与上线注意

- 本机：`node tools/check-web.js` 通过；`web/test/selftest.html` 30/30 PASS；mock 实测截图（列表/网格/浅色/选择/「..」回退）。
- 线上：`nginx -t` 由流水线把关；**旧的 webhook 流水线如果还没更新，预压缩不会跑**，`gzip_static` 找不到 `.gz` 会自动退回动态 gzip —— 不会坏，只是省不到 CPU。
- nginx 配置改动要 `nginx -s reload` 才生效（流水线在 vhost 有变化时自动 reload）。
