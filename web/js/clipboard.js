/* 剪贴板：Ctrl+C / Ctrl+X / Ctrl+V。
 *
 * 写入：navigator.clipboard.write 自定义 MIME `application/x-xdrive+json`，
 *       同时写 text/plain 兜底（部分内核不允许自定义 MIME，会直接拒绝，这里静默降级）。
 * 读取：优先自定义 MIME → text/plain JSON → 系统文件（paste 事件）→ 内部 fallback 剪贴板。
 *
 * 两个「来源」规则（踩过的坑）：
 *   1. 载荷里带 `"src":"xdrive"`，解码时必须校验：别的页面/工具留下的同形状 JSON 不能当成我们的复制；
 *   2. 内部剪贴板同步落 sessionStorage（`xd.clipboard`），整页刷新后 Ctrl+V 仍然可用；
 *      页面/标签关闭自然失效，剪切成功粘贴后主动清掉。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var U = XD.util;

  var MIME = "application/x-xdrive+json";
  var SRC = "xdrive";
  var INTERNAL_KEY = "xd.clipboard";
  var pasteEventHandled = false;
  var lastPasteAt = 0;

  /* ---------------- 载荷编解码（自检台断言） ---------------- */

  function encode(op, paths) {
    return JSON.stringify({
      src: SRC,
      op: op === "cut" ? "cut" : "copy",
      paths: (paths || []).slice()
    });
  }

  /** 非法 JSON / 结构不对 / 不是本应用写的 → null（调用方据此回退内部剪贴板）。 */
  function decode(text) {
    if (!text || typeof text !== "string") return null;
    var data;
    try {
      data = JSON.parse(text);
    } catch (err) {
      return null;
    }
    if (!data || typeof data !== "object") return null;
    /* 来源判定：没有 src 的旧载荷一律不认（可能是别的页面/旧版本留下的） */
    if (data.src !== SRC) return null;
    var op = data.op;
    if (op !== "copy" && op !== "cut") return null;
    if (!Array.isArray(data.paths) || !data.paths.length) return null;
    var paths = [];
    for (var i = 0; i < data.paths.length; i += 1) {
      var p = data.paths[i];
      if (typeof p !== "string" || p.charAt(0) !== "/") return null;
      paths.push(p);
    }
    return { op: op, paths: paths };
  }

  /* ---------------- 写入 ---------------- */

  function storeInternal(op, paths) {
    try {
      global.sessionStorage.setItem(INTERNAL_KEY, encode(op, paths));
    } catch (err) {
      /* 隐私模式/配额满：只是刷新后失效，不影响本次会话 */
    }
  }

  function clearStore() {
    try {
      global.sessionStorage.removeItem(INTERNAL_KEY);
    } catch (err) {
      /* 忽略 */
    }
  }

  function setInternal(op, paths) {
    XD.state.set({
      clipboard: { op: op, paths: paths.slice(), count: paths.length }
    }, "clipboard");
    storeInternal(op, paths);
  }

  /** 启动时把上一次会话里的复制记录读回来（整页刷新后 Ctrl+V 仍然有效）。 */
  function loadInternal() {
    var raw = null;
    try {
      raw = global.sessionStorage.getItem(INTERNAL_KEY);
    } catch (err) {
      raw = null;
    }
    var payload = decode(raw);
    if (!payload) {
      if (raw) clearStore();
      return null;
    }
    XD.state.set({
      clipboard: { op: payload.op, paths: payload.paths, count: payload.paths.length }
    }, "clipboard");
    return payload;
  }

  /** 剪切粘贴成功后清空内部剪贴板（系统剪贴板不动，用户可能还要粘到别处）。 */
  function clear() {
    XD.state.set({ clipboard: null }, "clipboard");
    clearStore();
  }

  function toast(message, opts) {
    if (global.XUI && global.XUI.ui) global.XUI.ui.toast(message, opts || {});
  }

  function mark(op, count) {
    XD.state.status((op === "cut" ? "已剪切 " : "已复制 ") + count + " 项", "info");
  }

  function copy(paths, op) {
    var list = (paths || []).filter(function (p) { return typeof p === "string"; });
    if (!list.length) return Promise.resolve(false);
    var action = op === "cut" ? "cut" : "copy";
    var payload = encode(action, list);

    setInternal(action, list);
    mark(action, list.length);

    var clip = global.navigator && global.navigator.clipboard;
    if (!clip) return Promise.resolve(false);

    if (clip.write && global.ClipboardItem) {
      try {
        var item = new global.ClipboardItem({
          "text/plain": new Blob([payload], { type: "text/plain" }),
          "application/x-xdrive+json": new Blob([payload], { type: "application/x-xdrive+json" })
        });
        return clip.write([item]).then(function () { return true; }).catch(function () {
          return writeText(clip, payload);
        });
      } catch (err) {
        return writeText(clip, payload);
      }
    }
    return writeText(clip, payload);
  }

  function writeText(clip, payload) {
    if (!clip || !clip.writeText) return Promise.resolve(false);
    return clip.writeText(payload).then(function () { return true; }).catch(function () {
      /* 权限被拒：内部剪贴板已经记下了，粘贴照样能用 */
      return false;
    });
  }

  /* ---------------- 读取 ---------------- */

  function readItem(item) {
    var types = item.types || [];
    if (types.indexOf(MIME) >= 0) {
      return item.getType(MIME).then(function (blob) { return blob.text(); }).then(decode).catch(function () {
        return null;
      });
    }
    if (types.indexOf("text/plain") >= 0) {
      return item.getType("text/plain").then(function (blob) { return blob.text(); }).then(decode).catch(function () {
        return null;
      });
    }
    return Promise.resolve(null);
  }

  function read() {
    var clip = global.navigator && global.navigator.clipboard;
    if (!clip || !clip.read) return Promise.resolve(null);
    return clip.read().then(function (items) {
      if (!items || !items.length) return null;
      return readItem(items[0]).then(function (payload) {
        if (payload) return payload;
        if (items.length > 1) return readItem(items[1]);
        return null;
      });
    }).catch(function () {
      return null;
    });
  }

  /* ---------------- 粘贴 ---------------- */

  function applyPayload(payload, destDir) {
    if (!payload || !payload.paths || !payload.paths.length) return Promise.resolve(false);
    return Promise.resolve(XD.app.applyClipboard(payload, destDir)).then(function (ok) {
      if (ok && payload.op === "cut") clear();
      return ok;
    });
  }

  function useInternalFallback(destDir) {
    var state = XD.state.get();
    if (!state.clipboard || !state.clipboard.paths.length) {
      toast("剪贴板里没有可粘贴的内容", { type: "warn" });
      return Promise.resolve(false);
    }
    return applyPayload(state.clipboard, destDir);
  }

  /** Ctrl+V：先试系统剪贴板，读不到再用内部记录。 */
  function paste(destDir) {
    var dest = destDir || XD.state.get().path;
    if (XD.state.get().view === "trash") {
      toast("回收站里不能粘贴，请先回到「我的云盘」", { type: "warn" });
      return Promise.resolve(false);
    }
    lastPasteAt = Date.now();
    if (pasteEventHandled) {
      pasteEventHandled = false;
      return Promise.resolve(true);
    }
    return read().then(function (payload) {
      if (payload) return applyPayload(payload, dest);
      /* 等一小会儿：paste 事件可能带着系统文件（异步 Clipboard API 拿不到文件） */
      return new Promise(function (resolve) {
        global.setTimeout(function () {
          if (pasteEventHandled) {
            pasteEventHandled = false;
            resolve(true);
            return;
          }
          resolve(useInternalFallback(dest));
        }, 120);
      });
    });
  }

  /** document 的 paste 事件：只处理「系统文件」这种异步 API 拿不到的情况。 */
  function handlePasteEvent(ev) {
    if (Date.now() - lastPasteAt < 30) {
      /* 由 Ctrl+V 主动触发的同一次粘贴，交回去 */
      return;
    }
    var data = ev.clipboardData;
    if (!data) return;
    var files = data.files;
    if (files && files.length) {
      ev.preventDefault();
      pasteEventHandled = true;
      if (XD.state.get().view === "trash") {
        toast("回收站里不能粘贴文件，请先回到「我的云盘」", { type: "warn" });
        return;
      }
      var plan = [];
      for (var i = 0; i < files.length; i += 1) {
        plan.push({ file: files[i], relPath: files[i].name, name: files[i].name, size: files[i].size });
      }
      XD.upload.enqueue(plan, XD.state.get().path);
      return;
    }
    /* 自定义 MIME 在 paste 事件里能同步读到（部分内核不允许异步 read） */
    var raw = "";
    try {
      raw = data.getData(MIME) || "";
    } catch (err) {
      raw = "";
    }
    if (!raw) {
      try {
        raw = data.getData("text/plain") || "";
      } catch (err2) {
        raw = "";
      }
    }
    var payload = decode(raw);
    if (payload) {
      ev.preventDefault();
      pasteEventHandled = true;
      if (XD.state.get().view === "trash") {
        toast("回收站里不能粘贴，请先回到「我的云盘」", { type: "warn" });
        return;
      }
      applyPayload(payload, XD.state.get().path);
    }
  }

  function init() {
    loadInternal();
    global.document.addEventListener("paste", handlePasteEvent);
  }

  XD.clipboard = {
    MIME: MIME,
    SRC: SRC,
    INTERNAL_KEY: INTERNAL_KEY,
    init: init,
    loadInternal: loadInternal,
    encode: encode,
    decode: decode,
    copy: copy,
    read: read,
    paste: paste,
    clear: clear,
    applyPayload: applyPayload
  };
})(window);
