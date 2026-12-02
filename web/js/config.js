/* 全局配置：API 基址、常量、默认排序。
 *
 * 零构建：本文件是 classic script（IIFE + window 命名空间），
 * 门禁用 `node --check` 逐文件做语法检查，不要写成 ES module。
 *
 * API 基址规则（对应 docs/API.md §0）：
 *   默认同源 `/api`；`?api=` 可覆盖（传 origin 或带 /api 的完整前缀都认）。
 *   例：?api=http://127.0.0.1:8791  → http://127.0.0.1:8791/api
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});

  function trimSlash(s) {
    return String(s || "").replace(/\/+$/, "");
  }

  function readQuery(name) {
    try {
      var m = new RegExp("[?&]" + name + "=([^&#]*)").exec(global.location.search);
      return m ? decodeURIComponent(m[1].replace(/\+/g, " ")) : "";
    } catch (err) {
      return "";
    }
  }

  /** 把 `?api=` 的取值规范成 API 前缀（永远以 /api 结尾，不带尾斜杠）。 */
  function normalizeBase(raw) {
    var value = String(raw || "").trim();
    if (!value) return "/api";
    value = trimSlash(value);
    if (!/\/api$/i.test(value)) value += "/api";
    return value;
  }

  var API_OVERRIDE = readQuery("api");

  var STORAGE = {
    prefix: "xdrive:",
    lastPath: "xdrive:last-path",
    viewMode: "xdrive:view-mode",
    sort: "xdrive:sort",
    sidebar: "xdrive:sidebar-collapsed",
    theme: "xdrive:theme",
    installDismissed: "xdrive:pwa-dismissed",
    apiBase: "xdrive:api-base"
  };

  XD.config = Object.freeze({
    API_BASE: normalizeBase(API_OVERRIDE),
    API_OVERRIDE: API_OVERRIDE,
    APP_NAME: "云匣 XDrive",
    APP_VERSION: "0.1.0",

    /** 契约上限（docs/API.md §0 / §4 / §5）。 */
    CHUNK_SIZE: 8 * 1024 * 1024,
    UPLOAD_CONCURRENCY: 3,
    MAX_ZIP_ITEMS: 2000,
    MAX_FILE_BYTES: 32 * 1024 * 1024 * 1024,
    SEARCH_MIN: 2,
    SEARCH_LIMIT: 200,
    SEARCH_DEBOUNCE: 320,
    TEXT_MAX: 1024 * 1024,

    /** 交互常量（间距口径对齐资源管理器：行高 32、网格单元 124×112、缝 8）。 */
    ROW_HEIGHT: 32,
    ROW_HEIGHT_COMPACT: 28,
    GRID_CELL_W: 124,
    GRID_CELL_H: 112,
    GRID_GAP: 8,
    OVERSCAN: 8,
    TOAST_MS: 3200,
    NAV_DEBOUNCE: 40,

    STORAGE: STORAGE,
    DEFAULT_SORT: Object.freeze({ field: "name", dir: "asc" }),
    SORT_FIELDS: Object.freeze(["name", "mtime", "type", "size"]),
    VIEW_MODES: Object.freeze(["list", "grid"]),
    DENSITY: "default",
    SKIN: "azure",
    THEME: "dark"
  });
})(window);
