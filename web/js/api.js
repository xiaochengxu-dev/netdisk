/* 唯一出口：所有 HTTP 调用都在这里（其它模块一律不直接 fetch）。
 *
 * 职责：
 *   - 统一拼 URL（同源 /api，可被 config.API_BASE 覆盖）；
 *   - 统一 credentials: "same-origin" + 写请求 X-XD-Request: 1；
 *   - 401 → 通过 onUnauthorized 钩子把界面切回登录；
 *   - 错误码 → 中文提示（docs/API.md §0 的错误码表）。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var CFG = XD.config;

  var ERROR_TEXT = {
    EAUTH: "未登录或会话已过期，请重新登录",
    EFORBIDDEN: "没有权限执行这个操作",
    ENOTFOUND: "文件或目录不存在",
    EEXIST: "目标已存在同名文件",
    EINVAL: "请求参数不合法",
    ELIMIT: "超出大小或数量限制",
    ERATE: "操作太频繁，请稍后再试",
    EIO: "存储服务出错，请稍后重试",
    EOFFLINE: "现在离线，这个操作需要联网"
  };

  /** 浏览器说的离线状态（`navigator.onLine` 只在明确 false 时可信）。 */
  function isOffline() {
    return !!(global.navigator && global.navigator.onLine === false);
  }

  function ApiError(code, message, status) {
    this.name = "ApiError";
    this.code = code || "EIO";
    this.status = status || 0;
    this.message = message || ERROR_TEXT[this.code] || "操作失败";
    this.stack = new Error(this.message).stack;
  }
  ApiError.prototype = Object.create(Error.prototype);
  ApiError.prototype.constructor = ApiError;

  function describe(err) {
    if (!err) return "操作失败";
    if (err.code && ERROR_TEXT[err.code] && (!err.message || err.message === err.code)) {
      return ERROR_TEXT[err.code];
    }
    if (err.message) return err.message;
    return "操作失败";
  }

  /* ---------------- URL ---------------- */

  function base() {
    // 每次现解析：设置页保存后端地址后，无需重载页面就能生效。
    if (XD.config && XD.config.resolveApiBase) return XD.config.resolveApiBase();
    return CFG.API_BASE || "/api";
  }

  function apiUrl(endpoint, query) {
    var path = String(endpoint || "").replace(/^\/+/, "");
    var url = base().replace(/\/+$/, "") + "/" + path;
    if (!query) return url;
    var parts = [];
    Object.keys(query).forEach(function (key) {
      var value = query[key];
      if (value === undefined || value === null || value === "") return;
      parts.push(encodeURIComponent(key) + "=" + encodeURIComponent(String(value)));
    });
    return parts.length ? url + "?" + parts.join("&") : url;
  }

  /** 下载/预览直链（绝对 URL，跨设备复制到剪贴板时也是可用的）。 */
  function downloadUrl(path) {
    var rel = apiUrl("download", { path: path });
    if (/^https?:/i.test(rel)) return rel;
    try {
      return new URL(rel, global.location.href).href;
    } catch (err) {
      return rel;
    }
  }

  /* ---------------- 核心请求 ---------------- */

  function parseResponse(res) {
    var ct = res.headers && res.headers.get ? res.headers.get("Content-Type") || "" : "";
    if (ct.indexOf("application/json") >= 0) {
      return res.json().catch(function () { return null; });
    }
    return res.text().then(function (text) { return text; }).catch(function () { return null; });
  }

  function errorFrom(res, body) {
    var code = body && body.error && body.error.code;
    var message = body && body.error && body.error.message;
    if (!code) code = res.status === 401 ? "EAUTH" : res.status === 403 ? "EFORBIDDEN" : "EIO";
    var text = message || ERROR_TEXT[code] || "操作失败（HTTP " + res.status + "）";
    return new ApiError(code, text, res.status);
  }

  function onAuthLost() {
    try {
      if (typeof XD.api.onUnauthorized === "function") XD.api.onUnauthorized();
    } catch (err) {
      global.console.error("[api] 401 处理钩子异常：", err);
    }
  }

  /** 同源 → same-origin；`?api=` 指到另一个源时改成 include，否则 Cookie 不会带上。 */
  function credentialsFor(url) {
    try {
      var parsed = new global.URL(url, global.location.href);
      if (parsed.origin && global.location.origin && parsed.origin !== global.location.origin) {
        return "include";
      }
    } catch (err) {
      /* URL 解析失败按同源处理 */
    }
    return "same-origin";
  }

  /**
   * @param {string} method
   * @param {string} endpoint
   * @param {{query?:object, body?:object, raw?:BodyInit, contentType?:string, signal?:AbortSignal, keepResponse?:boolean}} opts
   */
  function request(method, endpoint, opts) {
    var o = opts || {};
    // 离线时立刻失败：不排队、不超时等待，调用方（如 loadPath）据此走本地缓存
    if (isOffline()) {
      return Promise.reject(new ApiError("EOFFLINE", ERROR_TEXT.EOFFLINE, 0));
    }
    var url = apiUrl(endpoint, o.query);
    var headers = {};
    var init = {
      method: method,
      credentials: credentialsFor(url),
      headers: headers
    };

    // 跨站（netdisk → svc.localhost）不带 Cookie 语义，用 Bearer；同源也认（api 端两种都收）。
    var token = XD.config && XD.config.getToken ? XD.config.getToken() : "";
    if (token) headers["Authorization"] = "Bearer " + token;

    if (o.signal) init.signal = o.signal;

    if (method !== "GET" && method !== "HEAD") {
      headers["X-XD-Request"] = "1";
    }

    if (o.body !== undefined && o.body !== null) {
      headers["Content-Type"] = "application/json; charset=utf-8";
      init.body = JSON.stringify(o.body);
    } else if (o.raw !== undefined && o.raw !== null) {
      headers["Content-Type"] = o.contentType || "application/octet-stream";
      init.body = o.raw;
    }

    return global
      .fetch(url, init)
      .catch(function (err) {
        if (err && (err.name === "AbortError" || err.code === 20)) throw err;
        if (isOffline()) throw new ApiError("EOFFLINE", ERROR_TEXT.EOFFLINE, 0);
        throw new ApiError("EIO", "网络请求失败，请检查连接后重试", 0);
      })
      .then(function (res) {
        if (res.status === 401) {
          onAuthLost();
        }
        if (o.keepResponse) {
          if (!res.ok) {
            return parseResponse(res).then(function (body) { throw errorFrom(res, body); });
          }
          return res;
        }
        if (res.ok) {
          if (res.status === 204) return null;
          return parseResponse(res);
        }
        return parseResponse(res).then(function (body) { throw errorFrom(res, body); });
      });
  }

  /* ---------------- 会话 ---------------- */

  function login(password) {
    return request("POST", "login", { body: { password: String(password || "") } });
  }

  /** 首启设置访问密码（只在未设置时可成功；成功后返回 token）。 */
  function setup(password) {
    return request("POST", "setup", { body: { password: String(password || "") } });
  }

  /** 短签名下载链接（媒体元素带不了 Authorization）。 */
  function link(path, ttl) {
    return request("GET", "link", { query: { path: path, ttl: ttl } });
  }

  /** 把 `/api/...` 解析成绝对 URL（跨站时媒体元素需要绝对地址）。 */
  function absoluteUrl(rel) {
    if (!rel) return "";
    if (/^https?:/i.test(rel)) return rel;
    try {
      // 注意别用 `base` 做局部变量名：会遮蔽同名函数，`base()` 变成 undefined。
      var apiBase = base().replace(/\/+$/, "");
      var origin = new URL(apiBase, global.location.href).origin;
      return new URL(rel, origin).href;
    } catch (err) {
      return rel;
    }
  }

  /** 预览/媒体地址：有 token（跨站）就走短签名；否则沿用同源下载地址。 */
  function previewUrl(path) {
    var token = XD.config && XD.config.getToken ? XD.config.getToken() : "";
    if (!token) return Promise.resolve(downloadUrl(path));
    return link(path, 600).then(function (res) {
      return absoluteUrl(res && res.url);
    }).catch(function () {
      return downloadUrl(path);
    });
  }

  function logout() {
    return request("POST", "logout", { body: {} });
  }

  function me() {
    return request("GET", "me");
  }

  function healthz() {
    return request("GET", "healthz");
  }
  /* v0.4.0 存储设置：只读写「存哪儿」，凭据由 XShell 的凭据档案注入（页面永远看不到值）。 */
  function storage() {
    return request("GET", "storage");
  }
  function saveStorage(body) {
    return request("PUT", "storage", { body: body || {} });
  }
  function storageBuckets() {
    return request("GET", "storage/buckets");
  }

  /* ---------------- 浏览 ---------------- */

  function list(path) {
    return request("GET", "list", { query: { path: path || "/" } });
  }

  function stat(path) {
    return request("GET", "stat", { query: { path: path } });
  }

  function search(query) {
    return request("GET", "search", {
      query: {
        q: query.q,
        path: query.path || "/",
        limit: query.limit || CFG.SEARCH_LIMIT,
        maxDepth: query.maxDepth || 8
      }
    });
  }

  function text(path, max) {
    return request("GET", "text", { query: { path: path, max: max || CFG.TEXT_MAX } });
  }

  /* ---------------- 变更 ---------------- */

  function mkdir(path) {
    return request("POST", "mkdir", { body: { path: path } });
  }

  function rename(path, name) {
    return request("POST", "rename", { body: { path: path, name: name } });
  }

  function move(paths, dest, overwrite) {
    return request("POST", "move", {
      body: { paths: paths, dest: dest, overwrite: !!overwrite }
    });
  }

  function copy(paths, dest, overwrite) {
    return request("POST", "copy", {
      body: { paths: paths, dest: dest, overwrite: !!overwrite }
    });
  }

  function remove(paths, permanent) {
    return request("POST", "delete", {
      body: { paths: paths, permanent: !!permanent }
    });
  }

  /* ---------------- 回收站 ---------------- */

  function trash() {
    return request("GET", "trash");
  }

  function restore(trashPaths) {
    return request("POST", "trash/restore", { body: { trashPaths: trashPaths } });
  }

  function purge(payload) {
    return request("POST", "trash/purge", { body: payload });
  }

  /* ---------------- 分享（只读链接，docs/API.md §6） ---------------- */

  function shareCreate(path, opts) {
    var o = opts || {};
    return request("POST", "share", {
      body: {
        path: path,
        expiresInHours: o.expiresInHours === undefined ? 168 : o.expiresInHours,
        password: o.password || ""
      }
    });
  }

  function shareList() {
    return request("GET", "share");
  }

  function shareRevoke(token) {
    return request("DELETE", "share", { query: { token: token } });
  }

  /** 改期/改密码：只传要改的字段（password: "" = 清除密码）。 */
  function shareUpdate(token, patch) {
    var body = { token: token };
    var p = patch || {};
    if (p.expiresInHours !== undefined) body.expiresInHours = p.expiresInHours;
    if (p.password !== undefined) body.password = p.password;
    return request("PATCH", "share", { body: body });
  }

  /* ---------------- 上传（分片） ---------------- */

  function uploadBegin(payload) {
    return request("POST", "upload/begin", { body: payload });
  }

  function uploadPart(uploadId, offset, chunk) {
    return request("PUT", "upload/part", {
      query: { uploadId: uploadId, offset: offset },
      raw: chunk,
      contentType: "application/octet-stream"
    });
  }

  function uploadStatus(uploadId) {
    return request("GET", "upload/status", { query: { uploadId: uploadId } });
  }

  function uploadFinish(uploadId) {
    return request("POST", "upload/finish", { body: { uploadId: uploadId } });
  }

  function uploadCancel(uploadId) {
    return request("DELETE", "upload", { query: { uploadId: uploadId } });
  }

  /* ---------------- 下载 / 打包 ---------------- */

  function zip(paths, name, opts) {
    return request("POST", "zip", {
      body: { paths: paths, name: name },
      keepResponse: true,
      signal: opts && opts.signal
    });
  }

  /** 单文件流式下载（预览器也用同一入口）。 */
  function downloadResponse(path, opts) {
    return request("GET", "download", {
      query: { path: path },
      keepResponse: true,
      signal: opts && opts.signal
    });
  }

  /* ---------------- 发布版本（PWA 用；不走 /api，也不进 SW 缓存） ---------------- */

  function fetchBuildInfo() {
    return global
      .fetch("build.json?t=" + Date.now(), { cache: "no-store", credentials: "same-origin" })
      .then(function (res) {
        if (!res || !res.ok) return null;
        return res.json();
      })
      .catch(function () {
        return null;   // 本地没有 build.json：静默跳过
      });
  }

  function reportError(err, prefix) {
    var text = describe(err);
    if (global.XUI && global.XUI.ui) {
      global.XUI.ui.toast((prefix ? prefix + "：" : "") + text, { type: "error" });
    } else {
      global.console.error("[api]", prefix || "", text);
    }
    return text;
  }

  XD.api = {
    ApiError: ApiError,
    onUnauthorized: null,
    base: base,
    apiUrl: apiUrl,
    downloadUrl: downloadUrl,
    absoluteUrl: absoluteUrl,
    previewUrl: previewUrl,
    describe: describe,
    reportError: reportError,
    isOffline: isOffline,

    request: request,

    login: login,
    setup: setup,
    link: link,
    logout: logout,
    me: me,
    healthz: healthz,
    storage: storage,
    saveStorage: saveStorage,
    storageBuckets: storageBuckets,

    list: list,
    stat: stat,
    search: search,
    text: text,

    mkdir: mkdir,
    rename: rename,
    move: move,
    copy: copy,
    remove: remove,

    trash: trash,
    restore: restore,
    purge: purge,

    shareCreate: shareCreate,
    shareList: shareList,
    shareRevoke: shareRevoke,
    shareUpdate: shareUpdate,

    uploadBegin: uploadBegin,
    uploadPart: uploadPart,
    uploadStatus: uploadStatus,
    uploadFinish: uploadFinish,
    uploadCancel: uploadCancel,

    zip: zip,
    downloadResponse: downloadResponse,
    fetchBuildInfo: fetchBuildInfo
  };
})(window);
