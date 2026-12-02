/* 通用工具：路径运算、防抖、DOM 助手、转义、命名冲突。
 *
 * 路径口径（docs/API.md §0）：一律以 `/` 开头；**以 `/` 结尾表示目录**，文件不带尾斜杠。
 * 这些函数都是纯函数，自检台（test/selftest.html）直接调用它们做断言。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});

  /* ---------------- 路径 ---------------- */

  function isDirPath(path) {
    return typeof path === "string" && path.length > 1 && path.charAt(path.length - 1) === "/";
  }

  /** 折叠重复斜杠、消掉 ./ 与 ..；目录保留尾斜杠。根永远是 "/"。 */
  function clean(path) {
    var raw = String(path == null ? "" : path);
    var wasDir = raw.length > 1 && raw.charAt(raw.length - 1) === "/";
    var parts = raw.split("/");
    var out = [];
    for (var i = 0; i < parts.length; i += 1) {
      var seg = parts[i];
      if (!seg || seg === ".") continue;
      if (seg === "..") {
        if (out.length) out.pop();
        continue;
      }
      out.push(seg);
    }
    var joined = "/" + out.join("/");
    if (!out.length) return "/";
    return wasDir ? joined + "/" : joined;
  }

  /** 拼子项：join("/docs/", "a.txt") → "/docs/a.txt"；join("/", "docs") → "/docs"。 */
  function join(dir, name) {
    var d = clean(dir || "/");
    var n = String(name == null ? "" : name).replace(/^\/+/, "");
    if (!n) return d;
    var base = d === "/" ? "/" : d.replace(/\/+$/, "") + "/";
    var trailing = n.length > 1 && n.charAt(n.length - 1) === "/" ? "/" : "";
    return clean(base + n.replace(/\/+$/, "")) + trailing;
  }

  /** 父目录：parent("/docs/a.txt") → "/docs/"；parent("/docs/") → "/"；parent("/") → "/"。 */
  function parent(path) {
    var p = clean(path);
    if (p === "/") return "/";
    var segs = split(p);
    if (!segs.length) return "/";
    segs.pop();
    return segs.length ? "/" + segs.join("/") + "/" : "/";
  }

  /** 末段：basename("/docs/a.txt") → "a.txt"；basename("/docs/") → "docs"；basename("/") → ""。 */
  function basename(path) {
    var segs = split(path);
    return segs.length ? segs[segs.length - 1] : "";
  }

  /** 目录名（带尾斜杠）："/docs/sub/" → "sub"；文件给的是父目录名。 */
  function dirname(path) {
    return basename(parent(path));
  }

  /** 拆段：split("/docs/a.txt") → ["docs","a.txt"]。 */
  function split(path) {
    return String(path == null ? "" : path)
      .split("/")
      .filter(function (seg) { return !!seg; });
  }

  /** 扩展名（小写，不含点）：ext("a.tar.gz") → "gz"；ext("README") → ""。 */
  function ext(name) {
    var base = basename(String(name == null ? "" : name));
    var idx = base.lastIndexOf(".");
    if (idx <= 0 || idx === base.length - 1) return "";
    return base.slice(idx + 1).toLowerCase();
  }

  /** 去掉扩展名：stripExt("a (1).txt") → "a (1)"。 */
  function stripExt(name) {
    var base = String(name == null ? "" : name);
    var idx = base.lastIndexOf(".");
    if (idx <= 0) return base;
    return base.slice(0, idx);
  }

  /** 输入框/深链里的路径规范化：空 → "/"，目录自动补尾斜杠（调用方可用 asDir 控制）。 */
  function normalizePath(path, asDir) {
    var p = clean(path || "/");
    if (asDir && p !== "/" && p.charAt(p.length - 1) !== "/") p += "/";
    return p;
  }

  /** 是否祖先目录（或自身）：isAncestor("/a/", "/a/b/c.txt") → true。 */
  function isAncestor(dirPath, path) {
    var d = normalizePath(dirPath, true);
    var p = clean(path);
    if (d === "/") return p !== "/";
    return p === d || p.indexOf(d) === 0;
  }

  /** 当前目录是否包含该条目（用于判断「拖到自己所在的目录」是无效操作）。 */
  function sameDir(a, b) {
    return parent(a) === parent(b);
  }

  /* ---------------- 命名冲突：a.txt → a (1).txt ---------------- */

  function normalizeTaken(taken) {
    if (!taken) return Object.create(null);
    if (taken instanceof Set) {
      var fromSet = Object.create(null);
      taken.forEach(function (v) { fromSet[String(v).toLowerCase()] = true; });
      return fromSet;
    }
    if (Array.isArray(taken)) {
      var fromArr = Object.create(null);
      taken.forEach(function (v) { fromArr[String(v).toLowerCase()] = true; });
      return fromArr;
    }
    var map = Object.create(null);
    Object.keys(taken).forEach(function (k) {
      if (taken[k]) map[String(k).toLowerCase()] = true;
    });
    return map;
  }

  /**
   * 生成不冲突的名字："报告.pdf" → "报告 (1).pdf" → "报告 (2).pdf"。
   * isDir 为真时不拆扩展名（目录名里的点不是扩展名）。
   */
  function uniqueName(name, taken, isDir) {
    var lower = normalizeTaken(taken);
    var base = String(name == null ? "" : name);
    if (!lower[base.toLowerCase()]) return base;
    var stem = isDir ? base : stripExt(base);
    var suffix = isDir ? "" : base.slice(stem.length);
    for (var i = 1; i < 10000; i += 1) {
      var candidate = stem + " (" + i + ")" + suffix;
      if (!lower[candidate.toLowerCase()]) return candidate;
    }
    return stem + " (" + Date.now() + ")" + suffix;
  }

  /* ---------------- 函数 ---------------- */

  function debounce(fn, wait) {
    var timer = null;
    var lastArgs = null;
    function wrapped() {
      lastArgs = arguments;
      if (timer) global.clearTimeout(timer);
      timer = global.setTimeout(function () {
        timer = null;
        fn.apply(null, lastArgs);
      }, Math.max(0, wait || 0));
    }
    wrapped.cancel = function () {
      if (timer) global.clearTimeout(timer);
      timer = null;
    };
    wrapped.flush = function () {
      if (!timer) return;
      global.clearTimeout(timer);
      timer = null;
      fn.apply(null, lastArgs);
    };
    return wrapped;
  }

  function throttle(fn, wait) {
    var last = 0;
    var timer = null;
    return function () {
      var now = Date.now();
      var args = arguments;
      var remain = wait - (now - last);
      if (remain <= 0) {
        last = now;
        fn.apply(null, args);
      } else if (!timer) {
        timer = global.setTimeout(function () {
          timer = null;
          last = Date.now();
          fn.apply(null, args);
        }, remain);
      }
    };
  }

  function once(fn) {
    var called = false;
    return function () {
      if (called) return undefined;
      called = true;
      return fn.apply(null, arguments);
    };
  }

  function clamp(n, min, max) {
    return Math.min(max, Math.max(min, n));
  }

  function uid(prefix) {
    return (prefix || "id") + "_" + Date.now().toString(36) + Math.random().toString(36).slice(2, 8);
  }

  function sortByName(list) {
    return list.slice().sort(function (a, b) {
      return String(a).localeCompare(String(b), "zh-Hans-CN", { numeric: true, sensitivity: "base" });
    });
  }

  /* ---------------- 文本 / DOM ---------------- */

  var HTML_ESCAPES = { "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" };

  function escapeHtml(text) {
    return String(text == null ? "" : text).replace(/[&<>"']/g, function (ch) {
      return HTML_ESCAPES[ch];
    });
  }

  function escapeAttr(text) {
    return escapeHtml(text).replace(/`/g, "&#96;");
  }

  /** 建元素的轻量助手：el("div", "cls", "文本")。 */
  function el(tag, cls, text) {
    var node = global.document.createElement(tag);
    if (cls) node.className = cls;
    if (text != null) node.textContent = String(text);
    return node;
  }

  function icon(name, size) {
    if (global.XUI && global.XUI.icons) return global.XUI.icons.svg(name, size || 16);
    return "";
  }

  function byId(id) {
    return global.document.getElementById(id);
  }

  function clear(node) {
    if (!node) return node;
    while (node.firstChild) node.removeChild(node.firstChild);
    return node;
  }

  function on(node, type, handler, opts) {
    if (!node) return function () {};
    node.addEventListener(type, handler, opts);
    return function () { node.removeEventListener(type, handler, opts); };
  }

  /* ---------------- 存储（隐私模式下静默降级） ---------------- */

  function storageGet(key) {
    try {
      return global.localStorage.getItem(key);
    } catch (err) {
      return null;
    }
  }

  function storageSet(key, value) {
    try {
      global.localStorage.setItem(key, String(value));
      return true;
    } catch (err) {
      return false;
    }
  }

  function storageRemove(key) {
    try {
      global.localStorage.removeItem(key);
    } catch (err) {
      /* 忽略 */
    }
  }

  function storageJson(key, fallback) {
    var raw = storageGet(key);
    if (!raw) return fallback;
    try {
      return JSON.parse(raw);
    } catch (err) {
      return fallback;
    }
  }

  XD.util = {
    isDirPath: isDirPath,
    clean: clean,
    join: join,
    parent: parent,
    basename: basename,
    dirname: dirname,
    split: split,
    ext: ext,
    stripExt: stripExt,
    normalizePath: normalizePath,
    isAncestor: isAncestor,
    sameDir: sameDir,
    uniqueName: uniqueName,
    debounce: debounce,
    throttle: throttle,
    once: once,
    clamp: clamp,
    uid: uid,
    sortByName: sortByName,
    escapeHtml: escapeHtml,
    escapeAttr: escapeAttr,
    el: el,
    icon: icon,
    byId: byId,
    clear: clear,
    on: on,
    storageGet: storageGet,
    storageSet: storageSet,
    storageRemove: storageRemove,
    storageJson: storageJson
  };
})(window);
