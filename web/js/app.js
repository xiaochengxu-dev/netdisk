/* 启动装配：登录 → /api/me → 恢复上次路径 → 绑定视图 / 深链（?p=/docs/）。
 *
 * 这一层只做「编排」：拉数据、调 api.js、把结果写进 state，再让视图重绘。
 * 它是所有模块的汇合点（XD.app.* 被 menus / keys / dnd / clipboard / upload 调用）。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var CFG = XD.config;
  var U = XD.util;
  var F = XD.format;
  var API = XD.api;
  var S = XD.state;

  var booted = false;
  var activeViewToken = 0;
  var statusTimer = null;
  var searchDebounced = null;
  var pendingSelect = null;
  /** 壳会话（XShell v0.7）：healthz.trusted 之后为 true。401 只可能是瞬态，不能拿它踢用户去登录页。 */
  var shellSessionMode = false;

  var RECENT_KEY = "xdrive:recent";
  var RECENT_MAX = 30;

  /* ==========================================================================
   * 0. 图标补丁（XUI 自带图标之外的项目图标，全部内联 path）
   * ========================================================================== */

  function registerIcons() {
    if (!global.XUI || !global.XUI.icons) return;
    var reg = global.XUI.icons.register;
    reg("arrowLeft", '<line x1="19" y1="12" x2="5" y2="12"></line><polyline points="12 19 5 12 12 5"></polyline>');
    reg("arrowRight", '<line x1="5" y1="12" x2="19" y2="12"></line><polyline points="12 5 19 12 12 19"></polyline>');
    reg("arrowUp", '<line x1="12" y1="19" x2="12" y2="5"></line><polyline points="5 12 12 5 19 12"></polyline>');
    reg("refresh", '<path d="M21 2v6h-6"></path><path d="M21 8a9 9 0 1 0-2.6 8.9"></path>');
    reg("restore", '<polyline points="1 4 1 10 7 10"></polyline><path d="M3.5 15a9 9 0 1 0 2.1-9.4L1 10"></path>');
    reg("rotate", '<path d="M21 2v6h-6"></path><path d="M21 8a9 9 0 1 0-3 9"></path>');
    reg("zoomIn", '<circle cx="11" cy="11" r="7"></circle><line x1="21" y1="21" x2="16.6" y2="16.6"></line><line x1="8" y1="11" x2="14" y2="11"></line><line x1="11" y1="8" x2="11" y2="14"></line>');
    reg("zoomOut", '<circle cx="11" cy="11" r="7"></circle><line x1="21" y1="21" x2="16.6" y2="16.6"></line><line x1="8" y1="11" x2="14" y2="11"></line>');
    reg("fit", '<path d="M8 3H5a2 2 0 0 0-2 2v3"></path><path d="M16 3h3a2 2 0 0 1 2 2v3"></path><path d="M8 21H5a2 2 0 0 1-2-2v-3"></path><path d="M16 21h3a2 2 0 0 0 2-2v-3"></path>');
    reg("folderPlus", '<path d="M3 7a2 2 0 0 1 2-2h4l2 2h6a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"></path><line x1="12" y1="11" x2="12" y2="16"></line><line x1="9.5" y1="13.5" x2="14.5" y2="13.5"></line>');
    reg("clock", '<circle cx="12" cy="12" r="9"></circle><polyline points="12 7 12 12 15.5 14"></polyline>');
    reg("sort", '<line x1="4" y1="6" x2="13" y2="6"></line><line x1="4" y1="12" x2="10" y2="12"></line><line x1="4" y1="18" x2="7" y2="18"></line><line x1="17" y1="5" x2="17" y2="18"></line><polyline points="14 15 17 18 20 15"></polyline>');
    reg("lock", '<rect x="4" y="10" width="16" height="10" rx="2"></rect><path d="M8 10V7a4 4 0 0 1 8 0v3"></path>');
    reg("chest", '<path d="M4 9h16"></path><rect x="3" y="9" width="18" height="11" rx="2"></rect>' +
      '<path d="M8 9V6.5A1.5 1.5 0 0 1 9.5 5h5A1.5 1.5 0 0 1 16 6.5V9"></path>' +
      '<rect x="10.5" y="13" width="3" height="4" rx="0.8"></rect>');
  }

  /* ==========================================================================
   * 1. 工具
   * ========================================================================== */

  function $(id) { return U.byId(id); }

  function toast(message, opts) {
    if (global.XUI && global.XUI.ui) global.XUI.ui.toast(message, opts || {});
  }

  function announce(text) {
    var live = $("ariaLive");
    if (live) live.textContent = text;
  }

  function fillIcons(root) {
    var nodes = (root || global.document).querySelectorAll("[data-icon]");
    for (var i = 0; i < nodes.length; i += 1) {
      var name = nodes[i].getAttribute("data-icon");
      var size = Number(nodes[i].getAttribute("data-icon-size")) || 16;
      if (!nodes[i].innerHTML.trim()) nodes[i].innerHTML = U.icon(name, size);
    }
  }

  function readQuery(name) {
    var m = new RegExp("[?&]" + name + "=([^&#]*)").exec(global.location.search);
    return m ? decodeURIComponent(m[1].replace(/\+/g, " ")) : "";
  }

  function setUrl(path, mode) {
    var query = "?p=" + encodeURIComponent(path);
    if (CFG.API_OVERRIDE) query += "&api=" + encodeURIComponent(CFG.API_OVERRIDE);
    try {
      if (mode === "replace" || mode === "none") {
        global.history.replaceState({ p: path }, "", query);
      } else {
        global.history.pushState({ p: path }, "", query);
      }
    } catch (err) {
      /* file:// 下 pushState 可能被拒，忽略 */
    }
    global.document.title = (path === "/" ? "我的云盘" : U.basename(path)) + " · " + CFG.APP_NAME;
  }

  /* ==========================================================================
   * 2. 最近访问（客户端记录，不新增接口）
   * ========================================================================== */

  function loadRecent() {
    var list = U.storageJson(RECENT_KEY, []);
    return Array.isArray(list) ? list : [];
  }

  /** 最近访问的本地记录 → 列表行（目录/文件混排，按时间倒序）。 */
  function buildRecentRows() {
    return loadRecent().slice().sort(function (a, b) {
      return (b.at || 0) - (a.at || 0);
    }).map(function (item) {
      return {
        path: item.path,
        name: item.name,
        isDir: !!item.isDir,
        size: null,
        mtime: new Date(item.at || Date.now()).toISOString(),
        kind: item.isDir ? "folder" : S.kindOfName(item.name, false),
        ext: item.isDir ? "" : U.ext(item.name),
        originalDir: U.parent(item.path),
        recentAt: item.at
      };
    });
  }

  function pushRecent(entry) {
    if (!entry || !entry.path) return;
    var list = loadRecent().filter(function (item) { return item.path !== entry.path; });
    list.unshift({
      path: entry.path,
      name: entry.name || U.basename(entry.path) || "根目录",
      isDir: !!entry.isDir,
      at: Date.now()
    });
    U.storageSet(RECENT_KEY, JSON.stringify(list.slice(0, RECENT_MAX)));
  }

  /* ==========================================================================
   * 3. 登录
   * ========================================================================== */

  /** 登录页的四种形态：login（普通）/ setup（首启设密码）/ enable（启用插件）/ blocked（浏览器/旧壳）。 */
  var loginMode = "login";

  /** 只更新登录页提示，不重置表单/模式（启用进度每秒刷新用）。 */
  function showNotice(message) {
    var err = $("loginError");
    if (!err) return;
    err.textContent = message || "";
    err.hidden = !message;
  }

  function showLogin(message, mode) {
    S.get().authed = false;
    $("mainView").hidden = true;
    $("loginView").hidden = false;
    $("dropMask").hidden = true;
    var panel = $("uploadPanel");
    if (panel) panel.hidden = true;
    if (XD.preview) XD.preview.close();

    loginMode = mode || "login";
    var form = $("loginForm");
    if (form) form.hidden = loginMode === "enable" || loginMode === "blocked";
    var enable = $("loginEnable");
    if (enable) enable.hidden = loginMode !== "enable";
    var confirmWrap = $("loginConfirmWrap");
    if (confirmWrap) confirmWrap.hidden = loginMode !== "setup";
    var pwLabel = $("loginPasswordLabel");
    if (pwLabel) pwLabel.textContent = loginMode === "setup" ? "设置访问密码（至少 8 位）" : "访问密码";
    var submitText = $("loginSubmitText");
    if (submitText) submitText.textContent = loginMode === "setup" ? "设置并进入" : "进入云匣";
    var pw = $("loginPassword");
    if (pw) pw.autocomplete = loginMode === "setup" ? "new-password" : "current-password";

    var err = $("loginError");
    if (err) {
      err.textContent = message || "";
      err.hidden = !message;
    }
    var hint = $("loginHint");
    if (hint) hint.hidden = !(global.location.hostname === "127.0.0.1" || global.location.hostname === "localhost");
    if (pw) {
      pw.value = "";
      global.setTimeout(function () { if (!form || !form.hidden) pw.focus(); }, 60);
    }
  }

  function showMain() {
    $("loginView").hidden = true;
    $("mainView").hidden = false;
    S.get().authed = true;
    fillIcons();
  }

  function submitLogin(password) {
    var btn = $("loginSubmit");
    var err = $("loginError");
    if (err) err.hidden = true;
    if (btn) btn.disabled = true;
    var auth = loginMode === "setup"
      ? API.setup(password)
      : API.login(password);
    return auth.then(function (res) {
      if (res && res.token && XD.config.setToken) XD.config.setToken(res.token);
      return bootstrap();
    }).catch(function (e) {
      var msg = e && e.code === "EAUTH" ? "密码不对，再试一次"
        : e && e.code === "ERATE" ? "尝试太频繁，请等 5 分钟再试"
        : e && e.code === "EFORBIDDEN" && loginMode === "setup" ? "已经设置过密码，请直接登录"
        : API.describe(e);
      if (err) {
        err.textContent = msg;
        err.hidden = false;
      }
      var input = $("loginPassword");
      if (input) {
        input.select();
        input.focus();
      }
      throw e;
    }).finally(function () {
      if (btn) btn.disabled = false;
    });
  }

  /** 登录后的启动：/api/me → 恢复路径 → 首次列表。 */
  function bootstrap() {
    return API.me().then(function (res) {
      var me = res || {};
      S.set({
        meta: {
          user: me.user || "",
          driver: me.driver || "",
          root: me.root || "/",
          shell: !!me.shell || XD.host.inShell(),
          version: me.version || "",
          buildId: me.buildId || ""
        }
      }, "meta");
      showMain();
      applyMode(S.get().mode);
      applySortLabel();
      var deep = readQuery("p");
      if (deep) {
        var norm = U.normalizePath(deep, U.isDirPath(deep) || deep === "/");
        if (U.isDirPath(norm) || norm === "/") {
          return loadPath(norm, { replace: true });
        }
        pendingSelect = norm;
        return loadPath(U.parent(norm), { replace: true });
      }
      var restore = readQuery("login") ? "/" : S.get().path || "/";
      return loadPath(U.normalizePath(restore, true), { replace: true });
    });
  }

  /* ==========================================================================
   * 4. 列表 / 导航
   * ========================================================================== */

  /** 退出登录：吊销服务端会话 + 清本机数据（缓存/最近/剪贴板），回到登录页。 */
  function logout() {
    var finish = function () {
      shellSessionMode = false;
      if (XD.config.setToken) XD.config.setToken("");
      XD.cache.clear();
      U.storageSet(RECENT_KEY, "[]");
      U.storageRemove(CFG.STORAGE.lastPath);
      try { global.sessionStorage.removeItem("xd.clipboard"); } catch (err) { /* 忽略 */ }
      S.set({
        entries: [],
        selection: [],
        clipboard: null,
        meta: {},
        path: "/",
        offlineCache: null,
        history: { items: ["/"], index: 0 },
        recent: { items: [] }
      }, "logout");
      showLogin("");
      toast("已退出登录", { type: "success" });
    };
    try {
      // 离线时也不要卡住：本地状态照清，服务端会话下次上线自然过期
      API.logout().then(finish, finish);
    } catch (err) {
      toast("退出登录失败：" + API.describe(err), { type: "error" });
    }
  }

  /** 只清本机（缓存/最近/剪贴板），不碰服务器上的文件。 */
  function clearLocalCache() {
    XD.cache.clear();
    U.storageSet(RECENT_KEY, "[]");
    try { global.sessionStorage.removeItem("xd.clipboard"); } catch (err) { /* 忽略 */ }
    S.set({ clipboard: null, offlineCache: null }, "cache");
    if (S.get().view === "recent") render();
    toast("已清空本机缓存；服务器上的文件不受影响", { type: "success" });
  }

  /**
   * 离线/连不上服务器的横幅：显示当前目录缓存时间；正常在线且最新的加载成功时隐藏。
   * 两种触发：navigator.onLine=false（真离线）；onLine=true 但请求没有任何响应（服务器/网络不通）。
   */
  function paintOfflineChip() {
    var chip = $("offlineChip");
    if (!chip) return;
    var st = S.get();
    var on = global.navigator.onLine !== false;
    var at = st.offlineCache || 0;
    if (on && !at) {
      chip.hidden = true;
      return;
    }
    chip.hidden = false;
    var prefix = on ? "连不上服务器" : "离线";
    chip.textContent = at
      ? prefix + " · 显示 " + XD.format.dateTime(new Date(at).toISOString()) + " 的缓存（只读）"
      : prefix + " · 这个目录没有本地缓存";
  }

  function loadPath(path, opts) {
    var o = opts || {};
    var target = U.normalizePath(path, true);
    var token = ++activeViewToken;
    S.set({
      view: "files",
      path: target,
      loading: true,
      error: null,
      selection: [],
      anchor: null,
      cursor: null
    }, "loading");

    return API.list(target).then(function (res) {
      if (token !== activeViewToken) return false;
      var entries = (res && res.entries) || [];
      var sorted = XD.listview.sortEntries(entries, S.get().sort);
      S.set({ entries: sorted, truncated: !!(res && res.truncated), loading: false, error: null, offlineCache: null }, "entries");
      XD.cache.saveList(target, entries, !!(res && res.truncated));
      paintOfflineChip();
      S.pushHistory(target, o.replace ? "replace" : "push");
      S.savePath(target);
      pushRecent({ path: target, name: U.basename(target) || "我的云盘", isDir: true });
      setUrl(target, o.replace ? "replace" : "push");
      if (pendingSelect) {
        var want = pendingSelect;
        pendingSelect = null;
        selectPaths([want]);
      }
      render();
      return true;
    }).catch(function (err) {
      if (token !== activeViewToken) return false;

      // 离线 / 连不上服务器：不报「网络请求失败」，回退到本目录的本地缓存（只读）
      var networkDown = !!err && (err.code === "EOFFLINE" || (err.code === "EIO" && !err.status));
      if (networkDown) {
        var hit = XD.cache.loadList(target);
        if (hit) {
          S.set({
            entries: XD.listview.sortEntries(hit.entries, S.get().sort),
            truncated: !!hit.truncated,
            loading: false,
            error: null,
            offlineCache: hit.at
          }, "entries");
          S.pushHistory(target, o.replace ? "replace" : "push");
          S.savePath(target);
          setUrl(target, o.replace ? "replace" : "push");
          paintOfflineChip();
          render();
          return false;
        }
        S.set({ entries: [], truncated: false, loading: false, error: err, offlineCache: 0 }, "entries");
        paintOfflineChip();
        render();
        renderEmpty({
          icon: "warn",
          title: "离线，且这个目录没有本地缓存",
          note: "联网后会自动刷新；曾浏览过的目录在离线时仍可查看。",
          action: { label: "重试", onClick: refresh }
        });
        return false;
      }

      S.set({ loading: false, error: err }, "loading");
      render();
      if (err && err.code === "ENOTFOUND") {
        toast("这个目录不存在，已回到云盘根目录", { type: "warn" });
        return loadPath("/", { replace: true });
      }
      API.reportError(err, "读取目录失败");
      renderEmpty({
        icon: "warn",
        title: "打不开这个目录",
        note: API.describe(err),
        action: { label: "回到根目录", onClick: function () { loadPath("/"); } }
      });
      return false;
    });
  }

  function refresh() {
    var state = S.get();
    if (state.view === "trash") return loadTrash();
    if (state.view === "search" && state.search.q) return runSearch(state.search.q, true);
    return loadPath(state.path, { replace: true });
  }

  /** 上传完成后静默刷新：不动骨架、不清选择。 */
  function refreshQuiet() {
    var state = S.get();
    if (state.view !== "files") return;
    API.list(state.path).then(function (res) {
      var entries = (res && res.entries) || [];
      S.set({ entries: XD.listview.sortEntries(entries, S.get().sort), truncated: !!(res && res.truncated) }, "entries");
      render();
    }).catch(function (err) {
      API.reportError(err, "刷新目录失败");
    });
  }

  function up() {
    var state = S.get();
    if (state.view === "trash") return;
    if (state.view === "search") {
      search("");
      return;
    }
    if (state.path === "/") return;
    navigate(U.parent(state.path));
  }

  function navigate(path, opts) {
    var o = opts || {};
    if (o.history === "replace") return loadPath(path, { replace: true });
    return loadPath(path, { replace: false });
  }

  function back() {
    if (!S.canBack()) {
      toast("已经是最初的位置了", { type: "warn" });
      return;
    }
    var path = S.back();
    loadPath(path, { replace: true });
  }

  function forward() {
    if (!S.canForward()) return;
    var path = S.forward();
    loadPath(path, { replace: true });
  }

  function open(entry) {
    if (!entry) return;
    var state = S.get();
    if (state.view === "search" && !entry.isDir) {
      /* 搜索结果的语义是「定位」：跳回所在目录并选中它 */
      var dir = U.parent(entry.path);
      var target = entry.path;
      loadPath(dir, { replace: false }).then(function () {
        selectPaths([target]);
        if (S.get().mode === "grid") XD.gridview.scrollToPath(target);
        else XD.listview.scrollToPath(target);
      });
      return;
    }
    if (entry.isDir) {
      navigate(entry.path);
      return;
    }
    pushRecent({ path: entry.path, name: entry.name, isDir: false });
    var kind = F.kindOf(entry);
    if (kind === "video" || kind === "audio" || kind === "image" || kind === "pdf" ||
      kind === "text" || kind === "markdown" || kind === "other") {
      XD.preview.open(entry, S.visibleEntries());
      return;
    }
    if (global.XUI && global.XUI.ui) {
      global.XUI.ui.dialog({
        title: "这个文件不能在线预览",
        body: '<p style="margin:0;color:var(--text-2)">' + U.escapeHtml(F.typeName(entry)) +
          "（" + U.escapeHtml(F.size(entry.size)) + "）需要下载到本地打开。</p>",
        actions: [
          { label: "关闭", variant: "ghost" },
          {
            label: "下载",
            variant: "primary",
            onClick: function () { XD.download.downloadPaths([entry.path]); }
          }
        ]
      });
    }
  }

  /* ==========================================================================
   * 5. 选择
   * ========================================================================== */

  function selectPaths(paths) {
    var order = S.order();
    var valid = (paths || []).filter(function (p) { return order.indexOf(p) >= 0; });
    if (!valid.length) {
      S.applySelection({ paths: [], anchor: null, cursor: null });
      return;
    }
    S.applySelection({ paths: valid, anchor: valid[0], cursor: valid[valid.length - 1] });
    if (valid.length === 1) {
      if (S.get().mode === "grid") XD.gridview.scrollToPath(valid[0]);
      else XD.listview.scrollToPath(valid[0]);
    }
  }

  function selectAll() {
    var order = S.order();
    if (!order.length) return;
    S.applySelection(XD.selection.selectAll(order));
    announce("已全选 " + order.length + " 项");
  }

  function currentEntry() {
    var state = S.get();
    var list = S.visibleEntries();
    if (state.cursor) {
      var byCursor = list.filter(function (item) {
        return (item.path || item.trashPath) === state.cursor;
      })[0];
      if (byCursor) return byCursor;
    }
    if (state.selection.length) {
      var first = state.selection[0];
      return list.filter(function (item) {
        return (item.path || item.trashPath) === first;
      })[0] || null;
    }
    return null;
  }

  function selectionEntries() {
    var state = S.get();
    var set = Object.create(null);
    for (var i = 0; i < state.selection.length; i += 1) set[state.selection[i]] = true;
    return S.visibleEntries().filter(function (item) {
      return set[item.path || item.trashPath];
    });
  }

  /* ==========================================================================
   * 6. 排序 / 视图模式
   * ========================================================================== */

  function sortRows(rows) {
    return XD.listview.sortEntries(rows, S.get().sort);
  }

  function setSort(field, dir) {
    var state = S.get();
    var nextDir = dir || (state.sort.field === field && state.sort.dir === "asc" ? "desc" : "asc");
    var next = { field: field, dir: nextDir };
    S.set({
      sort: next,
      entries: sortRows(state.entries),
      search: {
        q: state.search.q, items: sortRows(state.search.items), loading: state.search.loading,
        truncated: state.search.truncated, error: state.search.error, scope: state.search.scope
      },
      trash: { items: sortRows(state.trash.items), loading: state.trash.loading, error: state.trash.error },
      recent: { items: sortRows(state.recent.items) }
    }, "sort");
    S.savePrefs();
    applySortLabel();
    render();
  }

  function openSortMenu(anchor) {
    var rect = anchor.getBoundingClientRect();
    var state = S.get();
    var mark = function (field, dir) {
      return state.sort.field === field && state.sort.dir === dir ? "check" : "";
    };
    global.XUI.ui.menu([
      { labelOnly: "排序方式" },
      { label: "名称（A → Z）", icon: mark("name", "asc"), onClick: function () { setSort("name", "asc"); } },
      { label: "名称（Z → A）", icon: mark("name", "desc"), onClick: function () { setSort("name", "desc"); } },
      { separator: true },
      { label: "修改时间（旧 → 新）", icon: mark("mtime", "asc"), onClick: function () { setSort("mtime", "asc"); } },
      { label: "修改时间（新 → 旧）", icon: mark("mtime", "desc"), onClick: function () { setSort("mtime", "desc"); } },
      { separator: true },
      { label: "大小（小 → 大）", icon: mark("size", "asc"), onClick: function () { setSort("size", "asc"); } },
      { label: "大小（大 → 小）", icon: mark("size", "desc"), onClick: function () { setSort("size", "desc"); } },
      { separator: true },
      { label: "类型", icon: mark("type", "asc"), onClick: function () { setSort("type", "asc"); } }
    ], rect.left, rect.bottom + 6);
  }

  function applySortLabel() {
    var label = $("btnSortLabel");
    if (!label) return;
    var names = { name: "名称", mtime: "修改时间", size: "大小", type: "类型", path: "位置" };
    var state = S.get();
    label.textContent = names[state.sort.field] || "名称";
    var marks = global.document.querySelectorAll(".xd-sortmark");
    for (var i = 0; i < marks.length; i += 1) {
      var field = marks[i].getAttribute("data-mark");
      if (field === state.sort.field) marks[i].textContent = state.sort.dir === "asc" ? "↑" : "↓";
      else marks[i].textContent = "";
    }
  }

  function applyMode(mode) {
    var state = S.get();
    var next = mode === "grid" ? "grid" : "list";
    if (state.mode !== next) S.set({ mode: next }, "mode");
    S.savePrefs();
    var segs = global.document.querySelectorAll(".xd-viewseg .xui-seg-item");
    for (var i = 0; i < segs.length; i += 1) {
      segs[i].classList.toggle("is-active", segs[i].getAttribute("data-mode") === next);
    }
    render();
  }

  /* ==========================================================================
   * 7. 搜索
   * ========================================================================== */

  function runSearch(q, silent) {
    var state = S.get();
    var query = String(q || "").trim();
    if (!query || query.length < CFG.SEARCH_MIN) return Promise.resolve(false);

    S.set({
      view: "search",
      loading: false,
      search: {
        q: query, items: silent ? state.search.items : [], loading: true,
        truncated: false, error: null, scope: state.search.scope || state.path
      }
    }, "search");
    render();

    var token = ++activeViewToken;
    return API.search({ q: query, path: S.get().search.scope || "/", limit: CFG.SEARCH_LIMIT }).then(function (res) {
      if (token !== activeViewToken) return false;
      var items = sortRows((res && res.entries) || []);
      S.set({
        search: {
          q: query, items: items, loading: false, truncated: !!(res && res.truncated),
          error: null, scope: S.get().search.scope
        }
      }, "search");
      S.applySelection({ paths: [], anchor: null, cursor: null });
      render();
      if (!items.length) toast("没有找到包含「" + query + "」的文件", { type: "info" });
      return true;
    }).catch(function (err) {
      if (token !== activeViewToken) return false;
      S.set({
        search: {
          q: query, items: [], loading: false, truncated: false, error: err, scope: S.get().search.scope
        }
      }, "search");
      render();
      API.reportError(err, "搜索失败");
      return false;
    });
  }

  function search(q) {
    var input = $("searchInput");
    var clearBtn = $("searchClear");
    var query = String(q == null ? (input ? input.value : "") : q).trim();
    if (input && input.value !== query) input.value = query;
    if (clearBtn) clearBtn.hidden = !query;

    if (!query) {
      if (S.get().view === "search") {
        S.set({
          search: { q: "", items: [], loading: false, truncated: false, error: null, scope: S.get().path }
        }, "search");
        loadPath(S.get().path, { replace: true });
      }
      return;
    }
    if (query.length < CFG.SEARCH_MIN) {
      toast("再输入一个字就能搜索", { type: "info" });
      return;
    }
    searchDebounced(query);
  }

  function focusSearch() {
    var input = $("searchInput");
    if (!input) return;
    input.focus();
    input.select();
  }

  /* ==========================================================================
   * 8. 回收站
   * ========================================================================== */

  function loadTrash() {
    S.set({
      view: "trash",
      loading: true,
      error: null,
      selection: [],
      anchor: null,
      cursor: null,
      trash: { items: S.get().trash.items, loading: true, error: null }
    }, "trash");
    render();
    return API.trash().then(function (res) {
      var rows = S.mapTrash((res && res.items) || []);
      S.set({
        view: "trash",
        loading: false,
        trash: { items: sortRows(rows), loading: false, error: null }
      }, "trash");
      render();
      return true;
    }).catch(function (err) {
      S.set({ loading: false, error: err, trash: { items: [], loading: false, error: err } }, "trash");
      render();
      API.reportError(err, "打开回收站失败");
      return false;
    });
  }

  function restoreTrash(trashPaths) {
    var list = (trashPaths || []).filter(Boolean);
    if (!list.length) return Promise.resolve(false);
    return API.restore(list).then(function (res) {
      var ok = ((res && res.restored) || []).length;
      var failed = (res && res.failed) || [];
      if (ok) toast("已恢复 " + ok + " 项", { type: "success" });
      if (failed.length) {
        var first = failed[0];
        toast("有 " + failed.length + " 项没能恢复：" + (first.message || API.describe(first)), { type: "warn" });
      }
      return loadTrash();
    }).catch(function (err) {
      API.reportError(err, "恢复失败");
      return false;
    });
  }

  function purgeTrash(trashPaths) {
    var all = !trashPaths || !trashPaths.length;
    var state = S.get();
    var count = all ? state.trash.items.length : trashPaths.length;
    if (!count) {
      toast("回收站是空的", { type: "info" });
      return Promise.resolve(false);
    }
    return global.XUI.ui.confirm({
      title: all ? "清空回收站" : "彻底删除",
      message: all
        ? "回收站里的 " + count + " 项将被永久删除，无法恢复。"
        : "选中的 " + count + " 项将被永久删除，无法恢复。",
      confirmLabel: "永久删除",
      danger: true
    }).then(function (okd) {
      if (!okd) return false;
      var payload = all ? { all: true } : { trashPaths: trashPaths };
      return API.purge(payload).then(function () {
        toast("已永久删除 " + count + " 项", { type: "success" });
        return loadTrash();
      }).catch(function (err) {
        API.reportError(err, "彻底删除失败");
        return false;
      });
    });
  }

  /* ==========================================================================
   * 9. 变更：删除 / 重命名 / 新建 / 移动 / 复制粘贴
   * ========================================================================== */

  function deletePaths(paths) {
    var list = (paths || []).slice();
    if (!list.length) {
      toast("先选中要删除的项目", { type: "warn" });
      return Promise.resolve(false);
    }
    var state = S.get();
    if (state.view === "trash") return purgeTrash(list);
    return XD.menus.confirmDelete(list, { permanent: false }).then(function (okd) {
      if (!okd) return false;
      return API.remove(list, false).then(function (res) {
        var trashed = ((res && res.trashed) || []).length;
        var failed = (res && res.failed) || [];
        if (trashed) toast("已移到回收站 " + trashed + " 项", { type: "success" });
        if (failed.length) {
          toast(failed.length + " 项删除失败：" + (failed[0].message || API.describe(failed[0])), { type: "warn" });
        }
        S.applySelection({ paths: [], anchor: null, cursor: null });
        return loadPath(state.path, { replace: true }).then(function () { return loadTrashCount(); });
      }).catch(function (err) {
        API.reportError(err, "删除失败");
        return false;
      });
    });
  }

  function rename(entry) {
    if (!entry) return Promise.resolve(false);
    var name = entry.name || U.basename(entry.path || "");
    return XD.menus.askName({
      title: "重命名",
      label: "新名称",
      value: name,
      hint: "名称里不能包含 /",
      validate: function (value) {
        var problem = XD.menus.validateName(value);
        if (problem) return problem;
        if (value === name) return "名称没有变化";
        return null;
      }
    }).then(function (next) {
      if (!next || next === name) return false;
      return API.rename(entry.path, next).then(function (res) {
        var created = res && res.entry;
        toast("已重命名为「" + next + "」", { type: "success" });
        S.applySelection({ paths: [], anchor: null, cursor: null });
        return loadPath(S.get().path, { replace: true }).then(function () {
          if (created && created.path) selectPaths([created.path]);
          return true;
        });
      }).catch(function (err) {
        if (err && err.code === "EEXIST") {
          toast("已经有同名项目了，换一个名字试试", { type: "warn" });
        } else {
          API.reportError(err, "重命名失败");
        }
        return false;
      });
    });
  }

  function renameCurrent() {
    var entry = currentEntry();
    if (!entry) {
      toast("先选中要重命名的项目", { type: "warn" });
      return;
    }
    if (S.get().view === "trash") {
      toast("回收站里的项目不能重命名，请先恢复", { type: "warn" });
      return;
    }
    rename(entry);
  }

  function newFolder() {
    var state = S.get();
    if (state.view !== "files") {
      toast("请先回到「我的云盘」再新建文件夹", { type: "warn" });
      return;
    }
    var taken = {};
    state.entries.forEach(function (entry) { taken[entry.name] = true; });
    var suggestion = U.uniqueName("新建文件夹", taken, true);
    XD.menus.askName({
      title: "新建文件夹",
      label: "文件夹名称",
      value: suggestion,
      selectAll: true,
      validate: XD.menus.validateName,
      confirmLabel: "创建"
    }).then(function (name) {
      if (!name) return null;
      var target = U.join(state.path, name);
      return API.mkdir(target).then(function (res) {
        toast("已创建「" + name + "」", { type: "success" });
        return loadPath(state.path, { replace: true }).then(function () {
          var entry = res && res.entry;
          selectPaths([entry && entry.path ? entry.path : U.normalizePath(target, true)]);
          return true;
        });
      }).catch(function (err) {
        if (err && err.code === "EEXIST") toast("已经有同名文件夹了", { type: "warn" });
        else API.reportError(err, "新建失败");
        return false;
      });
    });
  }

  /** 把 dest 里同名的已有项改名（保留两者）。 */
  function keepBoth(sourcePath, dest) {
    var name = U.basename(sourcePath);
    var existing = U.join(dest, name);
    return API.list(dest).then(function (res) {
      var names = ((res && res.entries) || []).map(function (e) { return e.name; });
      var next = U.uniqueName(name, names, U.isDirPath(sourcePath));
      return API.rename(existing, next);
    });
  }

  function movePaths(paths, dest) {
    var list = (paths || []).slice();
    if (!list.length || !dest) return Promise.resolve(false);
    var check = XD.dnd.canDrop(list, dest);
    if (!check.ok) {
      toast(check.reason, { type: "warn" });
      return Promise.resolve(false);
    }
    S.status("正在移动 " + list.length + " 项…", "info");
    return API.move(list, dest).then(function (res) {
      return finishTransfer("move", list, dest, res);
    }).catch(function (err) {
      API.reportError(err, "移动失败");
      return false;
    });
  }

  /**
   * move / copy 的统一收尾：处理 failed 里的 EEXIST（替换 / 跳过 / 保留两者）。
   */
  function finishTransfer(op, list, dest, res) {
    var done = ((res && (res.moved || res.copied)) || []).length;
    var failed = (res && res.failed) || [];
    var verb = op === "move" ? "移动" : "复制";
    if (done) toast("已" + verb + " " + done + " 项到 " + (dest === "/" ? "根目录" : dest), { type: "success" });

    var conflicts = failed.filter(function (item) { return item.code === "EEXIST"; });
    var others = failed.filter(function (item) { return item.code !== "EEXIST"; });
    if (others.length) {
      toast(others.length + " 项" + verb + "失败：" + (others[0].message || API.describe(others[0])), { type: "warn" });
    }

    var chain = Promise.resolve();
    conflicts.forEach(function (item) {
      chain = chain.then(function () {
        return XD.menus.askConflict(U.basename(item.path)).then(function (choice) {
          if (!choice || choice === "skip") return null;
          if (choice === "replace") {
            return op === "move" ? API.move([item.path], dest, true) : API.copy([item.path], dest, true);
          }
          /* 保留两者：先把已经存在的目标改名，再把源放进去 */
          return keepBoth(item.path, dest).then(function () {
            return op === "move" ? API.move([item.path], dest, false) : API.copy([item.path], dest, false);
          });
        }).catch(function (err) {
          API.reportError(err, verb + "失败");
          return null;
        });
      });
    });

    return chain.then(function () {
      var state = S.get();
      S.applySelection({ paths: [], anchor: null, cursor: null });
      var inView = state.view === "files" && (
        state.path === dest || list.some(function (p) { return U.parent(p) === state.path; })
      );
      if (inView) return loadPath(state.path, { replace: true });
      S.status("已" + verb + " " + done + " 项", "info");
      return true;
    });
  }

  function copyPaths(paths, op) {
    var list = (paths || []).slice();
    if (!list.length) {
      toast("先选中要" + (op === "cut" ? "剪切" : "复制") + "的项目", { type: "warn" });
      return Promise.resolve(false);
    }
    return XD.clipboard.copy(list, op === "cut" ? "cut" : "copy");
  }

  function applyClipboard(payload, destDir) {
    if (!payload || !payload.paths || !payload.paths.length) return Promise.resolve(false);
    var dest = U.normalizePath(destDir || S.get().path, true);
    var op = payload.op === "cut" ? "move" : "copy";
    var list = payload.paths.filter(function (p) { return U.parent(p) !== dest; });
    var skippedSame = payload.paths.length - list.length;
    if (!list.length) {
      toast("源和目标是同一个目录，不需要粘贴", { type: "warn" });
      return Promise.resolve(false);
    }
    S.status("正在" + (op === "move" ? "移动" : "复制") + " " + list.length + " 项…", "info");
    var call = op === "move" ? API.move(list, dest) : API.copy(list, dest);
    return call.then(function (res) {
      if (skippedSame) toast("有 " + skippedSame + " 项已经在目标目录里，已跳过", { type: "info" });
      return finishTransfer(op, list, dest, res);
    }).catch(function (err) {
      API.reportError(err, op === "move" ? "移动失败" : "复制失败");
      return false;
    });
  }

  function paste(destDir) {
    return XD.clipboard.paste(destDir || S.get().path);
  }

  function pasteInto(destDir) {
    return XD.clipboard.paste(destDir);
  }

  /** 键盘打开右键菜单（Shift+F10 / 菜单键）：资源管理器里的等价操作。 */
  function openContextMenu() {
    var state = S.get();
    var entries = selectionEntries();
    var anchorEl = null;
    var targetPath = state.cursor || (entries[0] && (entries[0].path || entries[0].trashPath));
    if (targetPath) {
      anchorEl = global.document.querySelector(
        '.xd-row[data-path="' + targetPath.replace(/"/g, '\\"') + '"], ' +
        '.xd-grid-cell[data-path="' + targetPath.replace(/"/g, '\\"') + '"]'
      );
    }
    var x = 160;
    var y = 160;
    if (anchorEl) {
      var rect = anchorEl.getBoundingClientRect();
      x = Math.round(rect.left + 48);
      y = Math.round(rect.top + rect.height - 4);
    } else {
      var wrap = $("listWrap");
      if (wrap) {
        var box = wrap.getBoundingClientRect();
        x = Math.round(box.left + 80);
        y = Math.round(box.top + 60);
      }
    }
    if (entries.length && state.view !== "recent") {
      XD.menus.entryMenu(entries, x, y);
    } else {
      XD.menus.backgroundMenu(x, y);
    }
  }

  /* ==========================================================================
   * 10. 上传 / 下载
   * ========================================================================== */

  function addUploadPlan(plan, destDir) {
    if (!plan || !plan.length) {
      toast("没有可上传的文件", { type: "warn" });
      return Promise.resolve([]);
    }
    var dir = U.normalizePath(destDir || S.get().path, true);
    if (S.get().view === "trash") {
      toast("回收站不能上传，请先回到我的云盘", { type: "warn" });
      return Promise.resolve([]);
    }
    announce("开始上传 " + plan.length + " 个文件到 " + dir);
    return XD.upload.enqueue(plan, dir);
  }

  function pickUpload() {
    if (S.get().view === "trash") {
      toast("回收站不能上传，请先回到我的云盘", { type: "warn" });
      return;
    }
    XD.upload.pick();
  }

  function downloadSelection(paths) {
    var list = (paths || S.get().selection || []).slice();
    var entries = list.length
      ? S.visibleEntries().filter(function (item) {
        return list.indexOf(item.path) >= 0 || list.indexOf(item.trashPath) >= 0;
      })
      : [];
    if (!entries.length) {
      toast("先选中要下载的文件", { type: "warn" });
      return Promise.resolve(false);
    }
    if (S.get().view === "trash") {
      toast("回收站里的项目需要先恢复再下载", { type: "warn" });
      return Promise.resolve(false);
    }
    return XD.download.downloadSelection(entries);
  }

  function copyDownloadLinks(paths) {
    var list = (paths || S.get().selection || []).slice();
    var entries = S.visibleEntries().filter(function (item) {
      return list.indexOf(item.path) >= 0;
    });
    return XD.download.copyDownloadLinks(entries);
  }

  /* ==========================================================================
   * 11. 渲染
   * ========================================================================== */

  function viewRows() {
    var state = S.get();
    if (state.view === "search") return state.search.items;
    if (state.view === "trash") return state.trash.items;
    if (state.view === "recent") return state.recent.items;
    return state.entries;
  }

  function renderEmpty(cfg) {
    var empty = $("emptyState");
    if (!empty) return;
    var icon = $("emptyIcon");
    var title = $("emptyTitle");
    var note = $("emptyNote");
    var action = $("emptyAction");
    if (!cfg) {
      empty.hidden = true;
      return;
    }
    empty.hidden = false;
    if (icon) icon.innerHTML = U.icon(cfg.icon || "folder", 44);
    if (title) title.textContent = cfg.title || "";
    if (note) note.textContent = cfg.note || "";
    if (action) {
      if (cfg.action) {
        action.hidden = false;
        action.textContent = cfg.action.label;
        action.onclick = cfg.action.onClick;
      } else {
        action.hidden = true;
        action.onclick = null;
      }
    }
  }

  function emptyConfig(state) {
    if (state.view === "trash") {
      if (state.trash.loading) return null;
      return {
        icon: "trash",
        title: "回收站是空的",
        note: "删除的文件会先放到这里，可以恢复或彻底删除。"
      };
    }
    if (state.view === "search") {
      if (state.search.loading) return null;
      return {
        icon: "search",
        title: state.search.q ? "没有找到「" + state.search.q + "」" : "输入两个以上的字开始搜索",
        note: "搜索会匹配文件名（不区分大小写），范围是整个云盘。"
      };
    }
    if (state.view === "recent") {
      return {
        icon: "clock",
        title: "还没有最近访问记录",
        note: "打开过的文件夹和预览过的文件会出现在这里。"
      };
    }
    if (state.loading) return null;
    return {
      icon: "folderPlus",
      title: "这个文件夹是空的",
      note: "把文件或文件夹拖进窗口，或者点下面的按钮上传。",
      action: { label: "上传文件", onClick: pickUpload }
    };
  }

  function render() {
    var state = S.get();
    var rows = viewRows();
    var list = $("listView");
    var grid = $("gridView");

    var showSkeleton = state.loading && !rows.length;
    var isEmpty = !state.loading && !rows.length;

    renderChrome(state, rows);

    if (showSkeleton) {
      renderEmpty(null);
      if (list) list.hidden = false;
      if (grid) grid.hidden = true;
      renderSkeleton(list);
      return;
    }

    if (isEmpty) {
      if (list) list.hidden = true;
      if (grid) grid.hidden = true;
      renderEmpty(emptyConfig(state) || {
        icon: "warn",
        title: "加载失败",
        note: API.describe(state.error)
      });
      return;
    }

    renderEmpty(null);
    var isList = state.mode === "list" || state.view === "trash";

    /* 「..」上一级行：只在「我的云盘」的非根目录出现（搜索/回收站/最近没有层级意义） */
    var parentEntry = null;
    if (state.view === "files" && state.path !== "/") {
      parentEntry = {
        path: U.parent(state.path),
        name: "..",
        isDir: true,
        isParent: true,
        kind: "folder",
        size: null,
        mtime: ""
      };
    }
    XD.listview.setParent(parentEntry);
    XD.gridview.setParent(parentEntry);

    if (list) list.hidden = !isList;
    if (grid) grid.hidden = isList;

    if (isList) {
      XD.listview.setViewKind(state.view);
      XD.listview.render(rows, state.view);
    } else {
      XD.gridview.render(rows, state.view);
    }
  }

  function renderSkeleton(container) {
    if (!container) return;
    var spacer = container.querySelector(".xui-vlist-spacer");
    if (spacer) spacer.innerHTML = "";
    container.style.overflow = "hidden";
    var html = '<div class="xd-skeleton-list">';
    for (var i = 0; i < 10; i += 1) html += '<div class="xd-skeleton-row"></div>';
    container.innerHTML = html + "</div>";
  }

  function breadcrumbSegments(path) {
    var parts = U.split(path);
    var segs = [{ label: "我的云盘", path: "/" }];
    var acc = "";
    for (var i = 0; i < parts.length; i += 1) {
      acc += "/" + parts[i];
      segs.push({ label: parts[i], path: acc + "/" });
    }
    return segs;
  }

  function crumbButton(seg, isCurrent) {
    return '<button class="xd-crumb' + (isCurrent ? " is-current" : "") + '" type="button" ' +
      'data-nav="' + U.escapeAttr(seg.path) + '" data-drop="' + U.escapeAttr(seg.path) + '">' +
      U.escapeHtml(seg.label) + "</button>";
  }

  function renderBreadcrumb(state) {
    var nav = $("breadcrumb");
    if (!nav) return;
    if (state.view === "trash") {
      nav.innerHTML = '<button class="xd-crumb is-current" type="button">回收站</button>';
      return;
    }
    if (state.view === "search") {
      nav.innerHTML = '<button class="xd-crumb" type="button" data-nav="/">我的云盘</button>' +
        '<span class="xd-crumb-sep">/</span>' +
        '<button class="xd-crumb is-current" type="button">搜索「' + U.escapeHtml(state.search.q) + '」</button>';
      return;
    }
    if (state.view === "recent") {
      nav.innerHTML = '<button class="xd-crumb is-current" type="button">最近</button>';
      return;
    }

    var segs = breadcrumbSegments(state.path);
    var maxVisible = 5;
    var html = "";
    if (segs.length > maxVisible) {
      var head = segs.slice(0, 2);
      var tail = segs.slice(segs.length - 3);
      head.forEach(function (seg) {
        html += crumbButton(seg, seg.path === state.path);
        html += '<span class="xd-crumb-sep">/</span>';
      });
      html += '<span class="xd-crumb-ellipsis">…</span>';
      tail.forEach(function (seg, idx) {
        html += '<span class="xd-crumb-sep">/</span>';
        html += crumbButton(seg, idx === tail.length - 1);
      });
    } else {
      segs.forEach(function (seg, idx) {
        if (idx) html += '<span class="xd-crumb-sep">/</span>';
        html += crumbButton(seg, idx === segs.length - 1);
      });
    }
    nav.innerHTML = html;
  }

  function renderChrome(state, rows) {
    renderBreadcrumb(state);
    applySortLabel();

    var title = $("viewTitle");
    var meta = $("viewMeta");
    var count = rows.length;
    if (title) {
      if (state.view === "trash") title.textContent = "回收站";
      else if (state.view === "search") title.textContent = "搜索「" + state.search.q + "」";
      else if (state.view === "recent") title.textContent = "最近";
      else title.textContent = state.path === "/" ? "我的云盘" : U.basename(state.path);
    }
    if (meta) {
      var bits = [];
      if (state.loading) bits.push("加载中…");
      else bits.push(F.count(count));
      if (state.view === "files" && state.truncated) bits.push("仅显示前 10000 项");
      if (state.view === "search" && state.search.truncated) bits.push("结果已截断");
      meta.textContent = bits.join(" · ");
    }

    /* 列头：不同视图换列 */
    var head = $("listHead");
    var isGrid = state.mode === "grid";
    if (head) head.classList.toggle("is-hidden", isGrid);
    var locCol = head ? head.querySelector(".xd-col-location") : null;
    if (locCol) locCol.hidden = !(state.view === "search" || state.view === "trash");
    var typeCol = head ? head.querySelector(".xd-col-type") : null;
    if (typeCol) typeCol.hidden = state.view === "search" || state.view === "trash";
    var content = $("content");
    if (content) {
      content.classList.toggle("is-search", state.view === "search");
      content.classList.toggle("is-trash", state.view === "trash");
    }
    var locLabel = locCol ? locCol.querySelector("span") : null;
    if (locLabel) locLabel.textContent = state.view === "trash" ? "原位置" : "位置";

    /* 侧栏 */
    var navs = global.document.querySelectorAll(".xui-nav-item[data-nav]");
    for (var i = 0; i < navs.length; i += 1) {
      var navView = navs[i].getAttribute("data-nav");
      navs[i].classList.toggle("is-active", navView === state.view);
    }
    var sidebar = $("sidebar");
    if (sidebar) sidebar.classList.toggle("is-collapsed", !!state.sidebarCollapsed);
    var navFiles = $("navCountFiles");
    if (navFiles) navFiles.textContent = state.view === "files" && state.path === "/" ? String(state.entries.length) : "";
    var navTrash = $("navCountTrash");
    if (navTrash) navTrash.textContent = state.trash.items.length ? String(state.trash.items.length) : "";

    /* 工具栏按钮可用性 */
    var backBtn = $("btnBack");
    if (backBtn) backBtn.disabled = !S.canBack();
    var fwdBtn = $("btnForward");
    if (fwdBtn) fwdBtn.disabled = !S.canForward();
    var upBtn = $("btnUp");
    if (upBtn) upBtn.disabled = state.path === "/" && state.view === "files";

    /* 回收站视图：上传/新建文件夹/视图切换/排序都没有意义，换成「清空回收站」 */
    var isTrash = state.view === "trash";
    var btnUpload = $("btnUpload");
    if (btnUpload) btnUpload.hidden = isTrash;
    var btnNewFolder = $("btnNewFolder");
    if (btnNewFolder) btnNewFolder.hidden = isTrash;
    var btnTrashEmpty = $("btnTrashEmpty");
    if (btnTrashEmpty) {
      btnTrashEmpty.hidden = !isTrash;
      btnTrashEmpty.disabled = !state.trash.items.length;
    }
    var viewseg = global.document.querySelector(".xd-viewseg");
    if (viewseg) viewseg.hidden = isTrash;
    var btnSort = $("btnSort");
    if (btnSort) btnSort.hidden = isTrash;

    /* 选中操作条 */
    var selActions = $("selectionActions");
    var selText = $("selectionText");
    var selEntries = selectionEntries();
    if (selActions) selActions.hidden = !selEntries.length;
    var selDownload = $("btnSelDownload");
    if (selDownload) selDownload.hidden = isTrash;
    var selRestore = $("btnSelRestore");
    if (selRestore) selRestore.hidden = !isTrash;
    var selDeleteLabel = $("btnSelDelete") ? $("btnSelDelete").querySelector("span:last-child") : null;
    if (selDeleteLabel) selDeleteLabel.textContent = isTrash ? "彻底删除" : "删除";
    if (selText) {
      if (selEntries.length) {
        var total = selEntries.reduce(function (sum, item) { return sum + (item.isDir ? 0 : Number(item.size) || 0); }, 0);
        selText.textContent = "已选 " + selEntries.length + " 项 · " + F.size(total);
      } else {
        selText.textContent = "";
      }
    }

    /* 状态栏 */
    var statCount = $("statCount");
    if (statCount) statCount.textContent = state.loading ? "读取中…" : F.count(count);
    var statSel = $("statSelection");
    if (statSel) {
      if (selEntries.length) {
        var size = selEntries.reduce(function (sum, item) { return sum + (item.isDir ? 0 : Number(item.size) || 0); }, 0);
        statSel.textContent = "已选 " + selEntries.length + " 项 · " + F.size(size);
        statSel.hidden = false;
      } else {
        statSel.hidden = true;
      }
    }
    var statMsg = $("statMessage");
    if (statMsg) {
      if (state.status && state.status.text) {
        statMsg.textContent = state.status.text;
        statMsg.className = "xui-status-item xd-stat-message is-" + (state.status.tone || "info");
        statMsg.hidden = false;
      } else {
        statMsg.hidden = true;
      }
    }
    var statTransfer = $("statTransfer");
    var summary = S.uploadsSummary();
    if (statTransfer) {
      if (summary.active) {
        statTransfer.textContent = "↑ " + summary.active + " 个传输 · " + F.speed(summary.speed);
        statTransfer.hidden = false;
      } else if (summary.count) {
        statTransfer.textContent = "↑ 传输 " + summary.done + "/" + summary.count;
        statTransfer.hidden = false;
      } else {
        statTransfer.hidden = true;
      }
    }
    var statUploads = $("statUploads");
    if (statUploads) {
      statUploads.hidden = !summary.count;
      if (summary.count) statUploads.textContent = "上传队列（" + summary.active + " 进行中）";
    }
    var statDriver = $("statDriver");
    if (statDriver) {
      var driver = state.meta.driver || "—";
      var driverNames = { local: "本地磁盘", s3: "对象存储（S3）" };
      statDriver.textContent = (driverNames[driver] || driver) + (XD.host.inShell() ? " · XShell" : "");
    }
    var driverBadge = $("driverBadge");
    if (driverBadge) {
      driverBadge.textContent = "驱动：" + (state.meta.driver || "—") +
        " · " + (XD.host.inShell() ? XD.host.describe() : "浏览器");
    }

    /* 搜索框回填 */
    var input = $("searchInput");
    if (input && state.view === "search" && input.value !== state.search.q) input.value = state.search.q;
    var clearBtn = $("searchClear");
    if (clearBtn) clearBtn.hidden = !(input && input.value);

    if (state.meta.user) global.document.documentElement.setAttribute("data-user", state.meta.user);
  }

  /* ==========================================================================
   * 12. 事件绑定
   * ========================================================================== */

  function bindToolbar() {
    var backBtn = $("btnBack");
    if (backBtn) backBtn.innerHTML = U.icon("arrowLeft", 16);
    var fwdBtn = $("btnForward");
    if (fwdBtn) fwdBtn.innerHTML = U.icon("arrowRight", 16);
    var upBtn = $("btnUp");
    if (upBtn) upBtn.innerHTML = U.icon("arrowUp", 16);
    var refreshBtn = $("btnRefresh");
    if (refreshBtn) refreshBtn.innerHTML = U.icon("refresh", 16);
    var themeBtn = $("btnTheme");
    if (themeBtn) themeBtn.innerHTML = U.icon("moon", 16);

    U.on(backBtn, "click", back);
    U.on(fwdBtn, "click", forward);
    U.on(upBtn, "click", up);
    U.on(refreshBtn, "click", function () { refresh(); });

    U.on($("btnUpload"), "click", pickUpload);
    U.on($("btnNewFolder"), "click", newFolder);
    U.on($("btnSort"), "click", function () { openSortMenu(this); });

    U.on($("btnTheme"), "click", function () {
      if (!global.XUI || !global.XUI.theme) return;
      global.XUI.theme.toggleMode();
      var mode = global.document.documentElement.getAttribute("data-theme");
      this.innerHTML = U.icon(mode === "light" ? "sun" : "moon", 16);
      U.storageSet(CFG.STORAGE.theme, mode);
    });

    U.on($("btnMore"), "click", function (ev) {
      if (ev) ev.stopPropagation();
      var rect = this.getBoundingClientRect();
      XD.menus.moreMenu(Math.max(8, rect.right - 220), rect.bottom + 6);
    });

    // 登录前也能改后端地址：纯静态站点 + 本机插件时，这是唯一的入口。
    U.on($("loginBackend"), "click", function () { XD.menus.showBackend(); });

    U.on($("btnSelDownload"), "click", function () { downloadSelection(); });    U.on($("btnSelRestore"), "click", function () {
      restoreTrash(S.get().selection.slice());
    });
    U.on($("btnSelDelete"), "click", function () {
      if (S.get().view === "trash") purgeTrash(S.get().selection.slice());
      else deletePaths(S.get().selection.slice());
    });
    U.on($("btnTrashEmpty"), "click", function () { purgeTrash(null); });

    var segs = global.document.querySelectorAll(".xd-viewseg .xui-seg-item");
    for (var i = 0; i < segs.length; i += 1) {
      (function (node, mode) {
        node.innerHTML = U.icon(mode === "grid" ? "grid" : "list", 15);
        U.on(node, "click", function () { applyMode(mode); });
      })(segs[i], segs[i].getAttribute("data-mode"));
    }

    var heads = global.document.querySelectorAll(".xd-col");
    for (var j = 0; j < heads.length; j += 1) {
      (function (node) {
        U.on(node, "click", function () {
          var field = node.getAttribute("data-sort");
          if (field === "path") return;
          setSort(field);
        });
      })(heads[j]);
    }

    U.on($("uploadClose"), "click", function () { XD.upload.showPanel(false); });
    U.on($("statUploads"), "click", function () {
      var panel = $("uploadPanel");
      XD.upload.showPanel(panel ? panel.hidden : true);
    });
  }

  function bindSidebar() {
    var navs = global.document.querySelectorAll(".xui-nav-item[data-nav]");
    var fileNav = global.document.querySelector('.xui-nav-item[data-nav="files"]');
    if (fileNav) fileNav.setAttribute("data-drop", "/");

    for (var i = 0; i < navs.length; i += 1) {
      (function (node) {
        U.on(node, "click", function () {
          var view = node.getAttribute("data-nav");
          if (view === "files") {
            if (S.get().view === "files" && S.get().path === "/") refresh();
            else navigate("/");
            return;
          }
          if (view === "trash") {
            loadTrash();
            return;
          }
          if (view === "recent") {
            S.set({
              view: "recent",
              loading: false,
              selection: [],
              anchor: null,
              cursor: null,
              recent: { items: buildRecentRows() }
            }, "view");
            render();
            return;
          }
        });
      })(navs[i]);
    }

    U.on($("btnCollapse"), "click", function () {
      var collapsed = !S.get().sidebarCollapsed;
      S.set({ sidebarCollapsed: collapsed }, "chrome");
      var sidebar = $("sidebar");
      if (sidebar) sidebar.classList.toggle("is-collapsed", collapsed);
      S.savePrefs();
      render();
    });

    /* 面包屑导航 + 拖放目标 */
    U.on($("breadcrumb"), "click", function (ev) {
      var btn = ev.target.closest ? ev.target.closest("[data-nav]") : null;
      if (!btn) return;
      var target = btn.getAttribute("data-nav");
      if (!target) return;
      if (S.get().view !== "files") search("");
      if (target === S.get().path) refresh();
      else navigate(target);
    });

    U.on($("navUploads"), "click", function () {
      var panel = $("uploadPanel");
      XD.upload.showPanel(panel ? panel.hidden : true);
    });
  }

  function bindSearch() {
    var input = $("searchInput");
    if (!input) return;
    searchDebounced = U.debounce(function (q) { runSearch(q); }, CFG.SEARCH_DEBOUNCE);
    U.on(input, "input", function () {
      var clearBtn = $("searchClear");
      if (clearBtn) clearBtn.hidden = !input.value;
      if (!input.value.trim()) {
        if (S.get().view === "search") search("");
        return;
      }
      search(input.value);
    });
    U.on($("searchClear"), "click", function () {
      if (input) input.value = "";
      search("");
      if (input) input.focus();
    });
    U.on(input, "keydown", function (ev) {
      if (ev.key === "Enter") {
        ev.preventDefault();
        searchDebounced.flush();
        if (input.value.trim().length >= CFG.SEARCH_MIN) runSearch(input.value.trim());
      }
    });
  }

  function bindContextMenu() {
    var openEntryMenu = function (entry, x, y) {
      var entries = S.get().selection.length ? selectionEntries() : [entry];
      XD.menus.entryMenu(entries, x, y);
    };
    var openBackgroundMenu = function (x, y) {
      XD.menus.backgroundMenu(x, y);
    };

    XD.listview.init({
      container: $("listView"),
      wrap: $("listWrap"),
      selBox: $("selBox"),
      content: $("content"),
      onOpen: function (entry) { open(entry); },
      onUp: up,
      onContextMenu: openEntryMenu,
      onBackgroundContextMenu: openBackgroundMenu
    });

    XD.gridview.init({
      container: $("gridView"),
      selBox: $("selBox"),
      onOpen: function (entry) { open(entry); },
      onUp: up,
      onContextMenu: openEntryMenu,
      onBackgroundContextMenu: openBackgroundMenu
    });

    /* 列表/网格空白处右键：清空选择并弹菜单 */
    U.on($("listWrap"), "contextmenu", function (ev) {
      if (ev.target.closest && ev.target.closest("[data-path]")) return;
      if (S.get().view === "files" || S.get().view === "trash") {
        ev.preventDefault();
        openBackgroundMenu(ev.clientX, ev.clientY);
      }
    });
  }

  function bindPopState() {
    global.addEventListener("popstate", function (ev) {
      var p = (ev.state && ev.state.p) || readQuery("p");
      if (!p) return;
      var target = U.normalizePath(p, U.isDirPath(p) || p === "/");
      if (U.isDirPath(target) || target === "/") {
        if (S.get().view !== "files" || S.get().path !== target) loadPath(target, { replace: true });
      }
    });
  }

  function bindLogin() {
    var form = $("loginForm");
    if (!form) return;
    form.addEventListener("submit", function (ev) {
      ev.preventDefault();
      var input = $("loginPassword");
      var value = input ? input.value : "";
      var err = $("loginError");
      function fail(msg) {
        if (err) {
          err.textContent = msg;
          err.hidden = false;
        }
        if (input) input.focus();
      }
      if (!value) {
        fail("请输入访问密码");
        return;
      }
      if (loginMode === "setup") {
        if (value.length < 8) {
          fail("访问密码至少 8 位");
          return;
        }
        var confirm = $("loginConfirm");
        if (!confirm || confirm.value !== value) {
          fail("两次输入不一致");
          return;
        }
      }
      submitLogin(value).catch(function () {
        /* 错误已经显示在登录表单里 */
      });
    });
  }

  /** 启用失败时按错误码补一句「怎么处理」；其余交回 API.describe。 */
  function enableErrorText(err) {
    var code = err && err.code;
    if (code === "EBUSY") return "已有一个安装在进行中，请等它结束或重开应用后再试。";
    if (code === "ENOENT") return "插件还没有安装好，请重试「启用插件」。";
    if (code === "EPERM") return "权限被拒绝：请在 XShell 面板里允许本应用运行专有插件（svc.local）后重试。";
    if (code === "ELIMIT") return "插件文件超过大小限制，请检查站点发布产物。";
    return API.describe(err);
  }

  /** 登录页「启用插件」：下载/校验（壳弹确认）→ 启动 → 切到 svc.localhost。 */
  function bindEnable() {
    var btn = $("loginEnable");
    if (!btn) return;
    var busy = false;
    btn.addEventListener("click", function () {
      if (busy || !XD.service || !XD.service.supported()) return;
      busy = true;
      btn.disabled = true;
      var t0 = Date.now();
      function progress() {
        var s = Math.max(0, Math.round((Date.now() - t0) / 1000));
        showNotice("正在启用插件…已等待 " + s + " 秒。首次需下载约 10 MB（1–2 分钟），" +
          "出现确认框后请点「允许」。");
      }
      progress();
      var timer = global.setInterval(progress, 1000);
      XD.service.ensure().then(function (base) {
        global.clearInterval(timer);
        showNotice("正在启动服务…");
        XD.config.setApiBase(base || XD.service.BASE_URL);
        return startSession();
      }).catch(function (err) {
        global.clearInterval(timer);
        showLogin("启用失败：" + enableErrorText(err), "enable");
      }).finally(function () {
        btn.disabled = false;
        busy = false;
      });
    });
  }

  function renderStatusOnly(state) {
    var statMsg = $("statMessage");
    if (!statMsg) return;
    if (state.status && state.status.text) {
      statMsg.textContent = state.status.text;
      statMsg.className = "xui-status-item xd-stat-message is-" + (state.status.tone || "info");
      statMsg.hidden = false;
      if (statusTimer) global.clearTimeout(statusTimer);
      statusTimer = global.setTimeout(function () {
        var now = S.get();
        if (now.status && now.status.text === state.status.text &&
          Date.now() - state.status.at >= 3800) {
          S.set({ status: { text: "", tone: "info", at: 0 } }, "status");
        }
      }, 4000);
    } else {
      statMsg.hidden = true;
    }
    announce(state.status && state.status.text ? state.status.text : "");
  }

  function bindState() {
    S.subscribe(function (state, reason) {
      if (!state.authed) return;
      if (reason === "selection") {
        if (state.mode === "grid") XD.gridview.paintSelection();
        else XD.listview.paintSelection();
        renderChrome(state, viewRows());
        return;
      }
      if (reason === "status") {
        renderStatusOnly(state);
        return;
      }
      if (reason === "transfer" || reason === "uploads") {
        renderChrome(state, viewRows());
        return;
      }
      render();
    });
  }

  /* ==========================================================================
   * 13. 启动
   * ========================================================================== */

  function loadTrashCount() {
    if (S.get().view === "trash") return;
    API.trash().then(function (res) {
      var items = S.mapTrash((res && res.items) || []);
      S.set({ trash: { items: items, loading: false, error: null } }, "trash-count");
    }).catch(function () {
      /* 回收站数量只是锦上添花，失败静默 */
    });
  }

  function start() {
    if (booted) return;
    /* 不是完整壳页面（比如 test/selftest.html 只加载模块）就不做装配 */
    if (!$("mainView")) return;
    booted = true;

    registerIcons();
    fillIcons();

    if (global.XUI) {
      global.XUI.init({
        theme: { mode: CFG.THEME, skin: CFG.SKIN, density: CFG.DENSITY },
        i18n: { defaultLocale: "zh-CN" }
      });
    }

    S.loadPrefs();

    bindLogin();
    bindEnable();
    bindToolbar();
    bindSidebar();
    bindSearch();
    bindContextMenu();
    bindPopState();
    bindState();

    XD.dnd.init();
    XD.upload.init();
    XD.clipboard.init();
    XD.preview.init();
    XD.keys.init();

    API.onUnauthorized = function () {
      /* 壳会话下票据由壳每次转发时注入，401 只会是插件刚重启/竞态，
       * 不能因此把用户踢回登录页——壳里那页根本没有可用的入口。 */
      if (shellSessionMode) return;
      if (XD.config.setToken) XD.config.setToken("");
      showLogin("会话已过期，请重新登录");
    };

    /* 网络状态 */
    var paintOnline = function () {
      var on = global.navigator.onLine !== false;
      var was = S.get().online;
      paintOfflineChip();
      S.set({ online: on }, "online");
      if (on && was === false) {
        // 刚恢复网络：静默回到当前目录（失败时 loadPath 自己会兜底）
        refresh();
      }
    };
    global.addEventListener("online", paintOnline);
    global.addEventListener("offline", paintOnline);
    paintOnline();

    /* 主题偏好 */
    if (global.XUI && global.XUI.theme) {
      var savedMode = U.storageGet(CFG.STORAGE.theme);
      if (savedMode === "light" || savedMode === "dark") {
        global.XUI.theme.setMode(savedMode);
        var themeBtn = $("btnTheme");
        if (themeBtn) themeBtn.innerHTML = U.icon(savedMode === "light" ? "sun" : "moon", 16);
      }
    }

    /* 首屏：先决定后端形态（浏览器 / 旧壳 / 待启用 / 可登录），再探健康检查。 */
    beginSession();
  }

  /** 首屏：决定后端形态（浏览器 / 旧壳 / 待启用 / 可登录）。 */
  function beginSession() {
    return resolveBackend().then(function (state) {
      if (state.mode === "blocked" || state.mode === "enable") {
        showLogin(state.message, state.mode);
        return null;
      }
      if (state.base) XD.config.setApiBase(state.base);
      return startSession();
    });
  }

  /**
   * 壳里开窗时插件才刚被壳拉起（startOnOpen），前几秒 healthz 必然失败。
   * 给它几次重试的机会，别立刻把「连不上插件」怼到用户脸上让他去点「启用插件」。
   */
  function healthzWithRetry(left) {
    return API.healthz().catch(function (err) {
      if (left <= 0) throw err;
      return new Promise(function (resolve) { global.setTimeout(resolve, 900); })
        .then(function () { return healthzWithRetry(left - 1); });
    });
  }

  /** 已存 token 就直接进；否则探 `/api/healthz`：未设密码 → setup，否则登录表单。 */
  function startSession() {
    var hasToken = !!(XD.config.getToken && XD.config.getToken());
    var reuse = hasToken
      ? API.me().then(function () { return true; }).catch(function (err) {
          if (err && err.code === "EAUTH") {
            XD.config.setToken("");
            return false;
          }
          throw err;
        })
      : Promise.resolve(false);
    return reuse.then(function (ok) {
      if (ok) return bootstrap();
      // 壳里刚开窗时插件还在启动：给几次重试（纯浏览器/无壳不重试，失败就直接说）。
      var retries = XD.service && XD.service.supported() ? 3 : 0;
      return healthzWithRetry(retries).then(function (hz) {
        /* 壳会话（XShell v0.7）：壳替本应用认证过了，不必再要访问密码。
         * 老壳/未声明 auth:"shell" 时 hz.trusted 不存在，照旧走下面的密码流程。 */
        if (hz && hz.trusted) {
          /* 清掉可能残留的旧会话 token：壳会话下它没有意义，留着反而先撞一次 401
           * （插件优先认 Authorization，坏 token 会让第一次 /api/me 失败并闪一句「会话已过期」）。 */
          shellSessionMode = true;
          if (XD.config.setToken) XD.config.setToken("");
          return bootstrap();
        }
        if (hz && hz.setupRequired) {
          showLogin("首次使用：设置一个访问密码（至少 8 位，只保存在本机）。", "setup");
        } else {
          showLogin("");
        }
        return hz;
      });
    }).catch(function (err) {
      /* 壳里 + 应用声明了插件：与其让人对着一个连不上的登录框，不如直接给「启用插件」。
       * 插件被停掉/需要重装（manifest 换了 sha）时就靠这个入口自愈。 */
      var canEnable = !!(XD.service && XD.service.supported());
      showLogin(
        "连不上插件：" + API.describe(err) + "。请确认 XShell 里的插件已启动。",
        canEnable ? "enable" : "login"
      );
      throw err;
    });
  }

  function resolveBackend() {
    var source = XD.config.apiBaseSource ? XD.config.apiBaseSource() : "default";
    // 调试/自定义地址优先：`?api=` 或已保存的地址不再走自动选择。
    if (source === "query" || source === "stored") return Promise.resolve({ mode: "ready" });
    if (XD.service && XD.service.supported()) {
      return XD.service.find().then(function (svc) {
        if (!svc) {
          return { mode: "blocked", message: "当前 XShell 不认识这个应用的插件声明（需要 v0.5+）。" };
        }
        if (svc.installed && svc.running) {
          return { mode: "ready", base: XD.service.BASE_URL };
        }
        return {
          mode: "enable",
          message: svc.installed
            ? "插件已安装但未启动。"
            : "首次使用：启用插件（由 XShell 托管，会下载并校验，需要你确认一次）。"
        };
      }).catch(function (err) {
        return { mode: "blocked", message: "读取插件状态失败：" + API.describe(err) };
      });
    }
    if (XD.host && XD.host.inShell()) {
      return Promise.resolve({
        mode: "blocked",
        message: "请升级 XShell（需要 v0.5+ 才能启用插件）。"
      });
    }
    return Promise.resolve({
      mode: "blocked",
      message: "网盘后端由 XShell 托管的本机插件提供；请在 XShell 里打开本应用。"
    });
  }

  global.document.addEventListener("DOMContentLoaded", function () {
    start();
  });

  XD.app = {
    start: start,
    navigate: navigate,
    loadPath: loadPath,
    refresh: refresh,
    refreshQuiet: refreshQuiet,
    back: back,
    forward: forward,
    up: up,
    open: open,
    currentEntry: currentEntry,
    selectAll: selectAll,
    selectPaths: selectPaths,
    selectionEntries: selectionEntries,
    setSort: setSort,
    setMode: applyMode,
    search: search,
    focusSearch: focusSearch,
    newFolder: newFolder,
    rename: rename,
    renameCurrent: renameCurrent,
    deletePaths: deletePaths,
    movePaths: movePaths,
    copyPaths: copyPaths,
    paste: paste,
    pasteInto: pasteInto,
    openContextMenu: openContextMenu,
    applyClipboard: applyClipboard,
    addUploadPlan: addUploadPlan,
    pickUpload: pickUpload,
    downloadSelection: downloadSelection,
    copyDownloadLinks: copyDownloadLinks,
    loadTrash: loadTrash,
    restoreTrash: restoreTrash,
    purgeTrash: purgeTrash,
    showLogin: showLogin,
    logout: logout,
    clearLocalCache: clearLocalCache,
    toast: toast,
    render: render,
    renderEmpty: renderEmpty
  };
})(window);
