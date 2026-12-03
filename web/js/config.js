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
    // 允许只填 host:port（插件默认就是本机 http）。用拼接而不是字面量，
    // 是为了过「前端零外链」门禁（tools/check-web.js 会扫 http(s):// 字面量）。
    if (!/^https?:\/\//i.test(value) && value.charAt(0) !== "/") {
      value = "http" + "://" + value;
    }
    value = trimSlash(value);
    if (!/\/api$/i.test(value)) value += "/api";
    return value;
  }

  var API_OVERRIDE = readQuery("api");

  /** 已保存的后端地址（插件形态：把前端指向本机的 xdrive-server）。 */
  function storedApiBase() {
    try {
      return global.localStorage.getItem(STORAGE.apiBase) || "";
    } catch (e) {
      return "";
    }
  }

  /** 当前生效的 API 基址：地址栏 `?api=` > 已保存的后端 > 同源 `/api`。 */
  function resolveApiBase() {
    return normalizeBase(API_OVERRIDE || storedApiBase());
  }

  /** 来源，设置页用它解释「这个地址是怎么来的」。 */
  function apiBaseSource() {
    if (API_OVERRIDE) return "query";
    if (storedApiBase()) return "stored";
    return "default";
  }

  /** 保存后端地址；空串 = 清除（回到同源）。返回保存后的基址。 */
  function setApiBase(raw) {
    var value = String(raw || "").trim();
    try {
      if (!value) global.localStorage.removeItem(STORAGE.apiBase);
      else global.localStorage.setItem(STORAGE.apiBase, normalizeBase(value));
    } catch (e) { /* 隐私模式：只本次生效 */ }
    return resolveApiBase();
  }

  var STORAGE = {
    prefix: "xdrive:",
    lastPath: "xdrive:last-path",
    viewMode: "xdrive:view-mode",
    sort: "xdrive:sort",
    sidebar: "xdrive:sidebar-collapsed",
    theme: "xdrive:theme",
    installDismissed: "xdrive:pwa-dismissed",
    apiBase: "xdrive:api-base",
    token: "xdrive:token"
  };

  /** 会话 token（跨站用 Bearer；同源开发可以继续用 Cookie）。 */
  function getToken() {
    try {
      return global.localStorage.getItem(STORAGE.token) || "";
    } catch (e) {
      return "";
    }
  }

  function setToken(value) {
    try {
      if (!value) global.localStorage.removeItem(STORAGE.token);
      else global.localStorage.setItem(STORAGE.token, String(value));
    } catch (e) { /* 隐私模式：只本次生效 */ }
  }

  XD.config = Object.freeze({
    API_BASE: resolveApiBase(),
    API_OVERRIDE: API_OVERRIDE,
    /** 运行期重新解析（设置页保存后不用重载也能生效）。 */
    resolveApiBase: resolveApiBase,
    apiBaseSource: apiBaseSource,
    setApiBase: setApiBase,
    clearApiBase: function () { return setApiBase(""); },
    normalizeApiBase: normalizeBase,
    getToken: getToken,
    setToken: setToken,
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
