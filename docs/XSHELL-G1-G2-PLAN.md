# XShell G1 / G2 实现记录（已完成：XShell 7d76534）

> 背景：`docs/XSHELL-APP-LIFECYCLE.md` §10 的 G1（定时检查更新）与 G2（面板扩展状态）。
> **当前不能动**：XShell 工作区有 14 个文件未提交的改动（`main.rs`/`panel.rs`/`db.rs`/`service.rs`/
> `build_info.rs`/`Cargo.toml`/`release.yml` 等），两条线同时改同一批文件会互相覆盖。
> 这份文档把"到时候怎么改、改哪、怎么验"写死，等那条线提交后照做即可（预计 30–60 分钟）。

## G1 · 定时检查 manifest 更新

### 现状
- `apps.check_update` 只在面板里手点（`main.rs` 的 IPC 分支），拉取后走 `apply_update`：
  hash 相同 → 「已是最新」；新增权限/hosts 变化 → 重新审批；其余 → 静默收敛。
- 结果：站点发了新权限，用户不点就永远看不到；而 `svc.local` 这类新能力**必须先批准**才可用。

### 改法（最小侵入）
1. **触发**：Shell 启动后 **5 分钟**首次、之后**每 24h** 遍历已安装应用，逐个 `apps.check_update` 的同一函数路径
   （不要复制逻辑：抽 `fn spawn_update_check(app_id)`，IPC 与定时器都调它）。
2. **节流**：`shell.db` 加一张 `update_checks(app_id TEXT PRIMARY KEY, checked_at INTEGER)`；
   24h 内不再重复拉（避免每次启动都对所有 origin 发请求）。
3. **提示策略**（关键是别打扰）：
   - 内容变化 / 权限收缩 → `apply_update` 现有的静默分支，**不弹任何东西**；
   - 新增权限或 hosts 变化 → 托盘气泡/面板角标「1 个应用有新版本待确认」，点开进重审批页；
   - origin 变化 → 只记审计 `update.reject`，不弹（现有行为）。
4. **审计**：`update.check` 已有；补 `update.notify`（记录 app_id、added perms 数量），不记 manifest 内容。
5. **网络失败**：静默忽略，24h 后再试；不要把失败写进面板。

### 验收
| # | 步骤 | 期望 |
|---|---|---|
| 1 | 站点 manifest 加一个新权限并发布，壳启动 5 分钟后 | 面板出现「待确认」角标；点开走重审批 |
| 2 | 只改描述/名称（权限不变） | 无任何提示；`apps.perms` 里名称已更新 |
| 3 | 断网启动 | 无报错、无提示；`update_checks` 不写成功时间 |
| 4 | 24h 内重启 3 次 | 每个应用只拉取 1 次（看访问日志/审计） |

## G2 · 面板里的「应用扩展」

### 现状
- 壳已实现 `svc.install/start/stop/status/forget`，但**面板里没有任何入口**
  （`panel.rs` 搜 `svc` 无命中）；用户想单独停掉某个扩展只能打开应用设置页。
- `apps.perms` 回包已含权限/目录/热键/下载/缓存，缺「扩展运行态」。

### 改法
1. **回包**：`apps.perms` 增加
   ```json
   "services": [{ "id": "localcache", "installed": true, "running": false }]
   ```
   - `installed` 来自 `db.get_svc_approval(app_id, id).is_some()`；
   - `running` 来自 `svc.status()`（已有，不含端口）；
   - 遍历来源：`svc_approvals` 里该 app 的所有 id（`db.list_svc_approvals(app_id)`，需要补一个查询）。
2. **面板 UI**：应用详情页加一节「应用扩展（本机）」，每行：`<id>` + 状态胶囊（运行中/已安装未启动）+ 「停止」「忘记」按钮。
   - 「停止」→ 新增 IPC `svc.stop_by_panel { app_id, id }`（复用 `Supervisor::stop`）；
   - 「忘记」→ 新增 IPC `svc.forget_by_panel`（stop + 删 hash），确认框写明「不会删除程序本身」；
   - 面板不提供「启动」：启动必须由应用带 spec 触发（参数 hash 才可比对）。
3. **审计**：`svc.stop`/`svc.forget` 记 `by=panel`。
4. **权限文案**：`model.rs` 里 `svc.local` 的描述要写清「在本机运行该应用自带的扩展（只经壳启动/转发）」。

### 验收
| # | 步骤 | 期望 |
|---|---|---|
| 1 | 应用装了扩展并在跑 | 面板显示「运行中」，点停止后进程消失、状态变「已安装未启动」 |
| 2 | 点「忘记」 | 确认框出现；确认后 `svc_approvals` 无记录，应用再启动需重新 `svc.install` |
| 3 | 未安装扩展的应用 | 该节显示「没有本机扩展」而不是空白 |
| 4 | 面板停止后应用重新 `svc.start` | 能正常拉起（面板操作不影响应用的启动权） |

## 落地顺序建议

1. 先等 XShell 那条线把 14 个文件提交（或明确冻结）；
2. G2 先做（纯读 + 两个 IPC，风险低）；
3. G1 后做（涉及定时器与网络，加 `update_checks` 表时需要 v5 迁移，和现有 v4 迁移一样带 `PRAGMA user_version`）；
4. 两个都做完整的 `cargo test` + 手动验收表，再一起发版（壳没有自更新，用户要自己换 exe）。
