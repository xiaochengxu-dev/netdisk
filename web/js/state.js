/* 单例状态仓库：当前路径 / 条目 / 排序 / 选择集 / 导航历史 / 剪贴板 / 预览 / 上传任务。
 *
 * 约定：
 *   - 只有这里存可变状态，视图全部是「读 state → 渲染」的纯消费者；
 *   - 每次修改都走 set(patch, reason)，订阅者按 reason 决定重绘哪一块；
 *   - 不做请求：拉数据、写接口都交给 api.js / app.js。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var CFG = XD.config;
  var U = XD.util;

  var listeners = [];

  function freshState() {
    return {
      /* 会话 */
      ready: false,
      authed: false,
      meta: { user: "", driver: "", root: "/", shell: false, version: "", buildId: "" },

      /* 视图 */
      view: "files",             // files | recent | trash | search
      mode: "list",              // list | grid
      path: "/",
      loading: false,
      error: null,
      entries: [],
      truncated: false,

      /* 排序 */
      sort: { field: CFG.DEFAULT_SORT.field, dir: CFG.DEFAULT_SORT.dir },

      /* 选择 */
      selection: [],
      anchor: null,
      cursor: null,

      /* 导航 */
      history: { items: ["/"], index: 0 },

      /* 搜索 */
      search: { q: "", items: [], loading: false, truncated: false, error: null, scope: "/" },

      /* 回收站 */
      trash: { items: [], loading: false, error: null },

      /* 最近（客户端本地记录，不新增接口） */
      recent: { items: [] },

      /* 剪贴板（应用内兜底；系统剪贴板读不到时用它） */
      clipboard: null,           // { op: "copy"|"cut", paths: [...], count: n }

      /* 预览 */
      preview: null,             // { path, entry, list: [entries], index }

      /* 上传 */
      uploads: [],
      transfer: { active: 0, speed: 0, eta: 0 },

      /* 对话框 / 浮层 */
      rename: null,
      sidebarCollapsed: false,

      /* 状态栏瞬态消息 */
      status: { text: "", tone: "info", at: 0 },
      online: true
    };
  }

  var state = freshState();

  /* ---------------- 订阅 ---------------- */

  function subscribe(fn) {
    if (typeof fn !== "function") return function () {};
    listeners.push(fn);
    return function () {
      var idx = listeners.indexOf(fn);
      if (idx >= 0) listeners.splice(idx, 1);
    };
  }

  function emit(reason) {
    for (var i = 0; i < listeners.length; i += 1) {
      try {
        listeners[i](state, reason || "change");
      } catch (err) {
        global.console.error("[state] 订阅者异常（reason=" + reason + "）：", err);
      }
    }
  }

  function get() {
    return state;
  }

  /** 浅合并；reason 决定订阅者重绘范围。 */
  function set(patch, reason) {
    if (!patch) return state;
    for (var key in patch) {
      if (Object.prototype.hasOwnProperty.call(patch, key)) state[key] = patch[key];
    }
    emit(reason || "change");
    return state;
  }

  function reset() {
    state = freshState();
    emit("reset");
    return state;
  }

  /* ---------------- 选择 ---------------- */

  function selectedSet() {
    var map = Object.create(null);
    for (var i = 0; i < state.selection.length; i += 1) map[state.selection[i]] = true;
    return map;
  }

  function isSelected(path) {
    return state.selection.indexOf(path) >= 0;
  }

  function applySelection(next) {
    if (!next) return;
    state.selection = next.paths || [];
    state.anchor = next.anchor || null;
    state.cursor = next.cursor || null;
    emit("selection");
  }

  /** 视图里的显示顺序（供 Shift 区间与框选使用）。 */
  function order() {
    return visibleEntries().map(function (item) {
      return item.path || item.trashPath;
    });
  }

  function visibleEntries() {
    if (state.view === "search") return state.search.items;
    if (state.view === "trash") return state.trash.items;
    if (state.view === "recent") return state.recent.items;
    return state.entries;
  }

  function clearSelection() {
    if (!state.selection.length && !state.anchor) return;
    state.selection = [];
    state.anchor = null;
    state.cursor = null;
    emit("selection");
  }

  /* ---------------- 导航历史 ---------------- */

  function pushHistory(path, mode) {
    var hist = state.history;
    if (mode === "replace") {
      hist.items[hist.index] = path;
    } else if (mode !== "none") {
      var current = hist.items[hist.index];
      if (current === path) {
        emit("history");
        return;
      }
      hist.items = hist.items.slice(0, hist.index + 1).concat([path]);
      hist.index = hist.items.length - 1;
      if (hist.items.length > 100) {
        hist.items = hist.items.slice(hist.items.length - 100);
        hist.index = hist.items.length - 1;
      }
    }
    emit("history");
  }

  function canBack() {
    return state.history.index > 0;
  }

  function canForward() {
    return state.history.index < state.history.items.length - 1;
  }

  function back() {
    if (!canBack()) return null;
    state.history.index -= 1;
    emit("history");
    return state.history.items[state.history.index];
  }

  function forward() {
    if (!canForward()) return null;
    state.history.index += 1;
    emit("history");
    return state.history.items[state.history.index];
  }

  /* ---------------- 上传任务 ---------------- */

  function addUploads(tasks) {
    if (!tasks || !tasks.length) return;
    /* 新任务插到顶部：资源管理器里最新开始的传输永远在眼前 */
    state.uploads = tasks.concat(state.uploads);
    emit("uploads");
  }

  function patchUpload(id, patch) {
    for (var i = 0; i < state.uploads.length; i += 1) {
      if (state.uploads[i].id !== id) continue;
      var task = state.uploads[i];
      for (var key in patch) {
        if (Object.prototype.hasOwnProperty.call(patch, key)) task[key] = patch[key];
      }
      emit("uploads");
      return task;
    }
    return null;
  }

  function removeUpload(id) {
    state.uploads = state.uploads.filter(function (task) { return task.id !== id; });
    emit("uploads");
  }

  function uploadsSummary() {
    var active = 0;
    var done = 0;
    var failed = 0;
    var speed = 0;
    var loaded = 0;
    var total = 0;
    for (var i = 0; i < state.uploads.length; i += 1) {
      var t = state.uploads[i];
      total += Number(t.size) || 0;
      loaded += Number(t.loaded) || 0;
      if (t.status === "uploading" || t.status === "queued" || t.status === "begin") {
        active += 1;
        speed += Number(t.speed) || 0;
      } else if (t.status === "done") done += 1;
      else if (t.status === "error") failed += 1;
    }
    return {
      active: active,
      done: done,
      failed: failed,
      speed: speed,
      loaded: loaded,
      total: total,
      count: state.uploads.length,
      percent: total > 0 ? Math.min(100, Math.floor((loaded / total) * 100)) : 0
    };
  }

  function setTransfer(patch) {
    var next = {
      active: patch.active != null ? patch.active : state.transfer.active,
      speed: patch.speed != null ? patch.speed : state.transfer.speed,
      eta: patch.eta != null ? patch.eta : state.transfer.eta
    };
    state.transfer = next;
    emit("transfer");
  }

  /* ---------------- 状态栏消息 ---------------- */

  function status(text, tone) {
    state.status = { text: String(text || ""), tone: tone || "info", at: Date.now() };
    emit("status");
  }

  /* ---------------- 偏好持久化 ---------------- */

  function loadPrefs() {
    var mode = U.storageGet(CFG.STORAGE.viewMode);
    if (CFG.VIEW_MODES.indexOf(mode) >= 0) state.mode = mode;
    var sort = U.storageJson(CFG.STORAGE.sort, null);
    if (sort && CFG.SORT_FIELDS.indexOf(sort.field) >= 0 && (sort.dir === "asc" || sort.dir === "desc")) {
      state.sort = { field: sort.field, dir: sort.dir };
    }
    state.sidebarCollapsed = U.storageGet(CFG.STORAGE.sidebar) === "1";
    var lastPath = U.storageGet(CFG.STORAGE.lastPath);
    if (lastPath) state.path = U.normalizePath(lastPath, true);
  }

  function savePath(path) {
    U.storageSet(CFG.STORAGE.lastPath, path);
  }

  function savePrefs() {
    U.storageSet(CFG.STORAGE.viewMode, state.mode);
    U.storageSet(CFG.STORAGE.sort, JSON.stringify(state.sort));
    U.storageSet(CFG.STORAGE.sidebar, state.sidebarCollapsed ? "1" : "0");
  }

  /* ---------------- 回收站数据映射 ---------------- */

  var KIND_BY_EXT = {
    image: ["png", "jpg", "jpeg", "gif", "webp", "bmp", "svg", "avif", "ico", "heic"],
    video: ["mp4", "webm", "mov", "mkv", "avi", "m4v"],
    audio: ["mp3", "wav", "flac", "aac", "ogg", "opus", "m4a"],
    pdf: ["pdf"],
    markdown: ["md", "markdown"],
    text: ["txt", "log", "csv", "tsv", "json", "xml", "yml", "yaml", "ini", "conf", "toml", "env", "sh", "js", "mjs", "ts", "jsx", "tsx", "css", "scss", "html", "htm", "py", "go", "rs", "java", "c", "h", "cpp", "hpp", "sql", "ps1", "bat", "cmd", "vue"],
    archive: ["zip", "rar", "7z", "tar", "gz", "bz2", "xz", "iso"],
    office: ["doc", "docx", "xls", "xlsx", "ppt", "pptx"]
  };

  var EXT_KIND_INDEX = (function () {
    var index = Object.create(null);
    Object.keys(KIND_BY_EXT).forEach(function (kind) {
      KIND_BY_EXT[kind].forEach(function (e) { index[e] = kind; });
    });
    return index;
  })();

  /** 服务端 Entry 自带 kind；回收站条目只有名字，这里按扩展名补。 */
  function kindOfName(name, isDir) {
    if (isDir) return "folder";
    var e = String(name || "").split(".").pop().toLowerCase();
    if (String(name).indexOf(".") < 0) return "other";
    return EXT_KIND_INDEX[e] || "other";
  }

  /**
   * GET /api/trash → 视图行：补上展示需要的字段（原位置目录、类型、可读时间）。
   * selftest 会断言这里的映射结果。
   */
  function mapTrash(items) {
    return (items || []).map(function (item) {
      var original = item.original || "/" + (item.name || "");
      return {
        trashPath: item.trashPath,
        path: item.trashPath,
        name: item.name || U.basename(item.trashPath || ""),
        size: Number(item.size) || 0,
        mtime: item.mtime || "",
        isDir: !!item.isDir,
        kind: kindOfName(item.name, item.isDir),
        ext: item.isDir ? "" : U.ext(item.name),
        original: original,
        originalDir: U.parent(original)
      };
    });
  }

  XD.state = {
    get: get,
    set: set,
    reset: reset,
    subscribe: subscribe,
    emit: emit,
    selectedSet: selectedSet,
    isSelected: isSelected,
    applySelection: applySelection,
    clearSelection: clearSelection,
    order: order,
    visibleEntries: visibleEntries,
    pushHistory: pushHistory,
    canBack: canBack,
    canForward: canForward,
    back: back,
    forward: forward,
    addUploads: addUploads,
    patchUpload: patchUpload,
    removeUpload: removeUpload,
    uploadsSummary: uploadsSummary,
    setTransfer: setTransfer,
    status: status,
    loadPrefs: loadPrefs,
    savePrefs: savePrefs,
    savePath: savePath,
    kindOfName: kindOfName,
    mapTrash: mapTrash
  };
})(window);
