/* 批量下载：一次 POST /api/zip，ReadableStream 进度，可取消。
 *
 *   showSaveFilePicker 可用 → 直接边下边写盘；
 *   否则 → 收进 Blob 后 <a download> 落地；
 *   XShell（window.XSHELL）→ 走 host.net.download，避免页面下载被壳拦截。
 *
 * 另外提供「复制下载链接」（单文件直链），拖到浏览器外拿不到文件时的替代路径。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var U = XD.util;
  var F = XD.format;
  var API = XD.api;

  var active = null;   // { controller, card, cancel }

  /* ---------------- 目标清单（自检台断言） ---------------- */

  /** 选中的条目 → POST /api/zip 的 paths（保持顺序，目录带尾斜杠）。 */
  function zipPaths(entries) {
    var out = [];
    var seen = Object.create(null);
    (entries || []).forEach(function (entry) {
      if (!entry || !entry.path) return;
      if (seen[entry.path]) return;
      seen[entry.path] = true;
      out.push(entry.path);
    });
    if (out.length > XD.config.MAX_ZIP_ITEMS) {
      out = out.slice(0, XD.config.MAX_ZIP_ITEMS);
    }
    return out;
  }

  function defaultName() {
    var d = new Date();
    var pad = function (n) { return (n < 10 ? "0" : "") + n; };
    return "xdrive-" + d.getFullYear() + pad(d.getMonth() + 1) + pad(d.getDate()) + "-" +
      pad(d.getHours()) + pad(d.getMinutes());
  }

  /* ---------------- 文件名 ---------------- */

  function filenameFromDisposition(header, fallback) {
    if (!header) return fallback;
    var star = /filename\*=UTF-8''([^;]+)/i.exec(header);
    if (star && star[1]) {
      try {
        return decodeURIComponent(star[1]);
      } catch (err) {
        return star[1];
      }
    }
    var plain = /filename="?([^";]+)"?/i.exec(header);
    if (plain && plain[1]) return plain[1];
    return fallback;
  }

  /* ---------------- 进度卡片 ---------------- */

  function ensureCard(title) {
    var card = U.byId("downloadCard");
    if (!card) {
      card = U.el("section", "xd-dlcard");
      card.id = "downloadCard";
      card.setAttribute("role", "status");
      global.document.body.appendChild(card);
    }
    card.hidden = false;
    card.innerHTML =
      '<div class="xd-dlcard-head"><span class="xd-ico">' + U.icon("download", 16) + "</span>" +
      '<strong class="xd-dlcard-title"></strong>' +
      '<span class="xd-dlcard-meta"></span>' +
      '<button class="xui-icon-btn is-sm" type="button" id="downloadCancel" title="取消下载" aria-label="取消下载">' +
      U.icon("close", 14) + "</button></div>" +
      '<div class="xui-progress"><div class="xui-progress-fill" id="downloadFill" style="width:0%"></div></div>';
    card.querySelector(".xd-dlcard-title").textContent = title || "正在下载";
    return card;
  }

  function paint(card, loaded, total, speed) {
    if (!card) return;
    var pct = total > 0 ? Math.min(99, Math.floor((loaded / total) * 100)) : 35;
    var fill = card.querySelector("#downloadFill");
    var meta = card.querySelector(".xd-dlcard-meta");
    if (fill) fill.style.width = pct + "%";
    if (meta) {
      meta.textContent = total > 0
        ? F.size(loaded) + " / " + F.size(total) + " · " + F.speed(speed)
        : F.size(loaded) + " · " + F.speed(speed);
    }
  }

  function removeCard(card) {
    if (card && card.parentNode) card.parentNode.removeChild(card);
  }

  /* ---------------- 流式落盘 ---------------- */

  function canPickFile() {
    return typeof global.showSaveFilePicker === "function" && !XD.host.inShell();
  }

  /** 必须在用户手势里先调用（拿到文件句柄），再开始网络请求。 */
  function pickTarget(filename) {
    if (!canPickFile()) return Promise.resolve(null);
    return global.showSaveFilePicker({
      suggestedName: filename,
      types: [{ description: "下载文件", accept: { "application/zip": [".zip"], "application/octet-stream": [".bin"] } }]
    }).then(function (handle) {
      return handle.createWritable ? handle.createWritable() : null;
    }).catch(function () {
      return null;   // 用户取消或内核不支持 → 退回 <a download>
    });
  }

  function readStream(res, onProgress, signal, onChunk) {
    if (!res.body || typeof res.body.getReader !== "function") {
      return res.blob().then(function (blob) {
        if (onChunk) onChunk(blob);
        return { blob: onChunk ? null : blob, loaded: blob.size };
      });
    }
    var reader = res.body.getReader();
    var loaded = 0;
    var chunks = [];
    var startedAt = Date.now();
    var lastAt = startedAt;
    var lastLoaded = 0;

    function step() {
      if (signal && signal.aborted) {
        reader.cancel().catch(function () { /* 忽略 */ });
        var abortErr = new Error("已取消");
        abortErr.code = "ABORTED";
        throw abortErr;
      }
      return reader.read().then(function (result) {
        if (result.done) return null;
        loaded += result.value.length;
        /* 有 sink 时边下边写（大文件不进内存），否则攒成 Blob 给 <a download> */
        if (onChunk) onChunk(result.value);
        else chunks.push(result.value);
        var now = Date.now();
        var dt = Math.max(1, now - lastAt) / 1000;
        var speed = (loaded - lastLoaded) / dt;
        lastAt = now;
        lastLoaded = loaded;
        if (onProgress) onProgress(loaded, speed);
        return step();
      });
    }

    return step().then(function () {
      return {
        blob: onChunk ? null : new Blob(chunks),
        loaded: loaded,
        speed: loaded / Math.max(1, (Date.now() - startedAt) / 1000)
      };
    });
  }

  function downloadBlob(blob, filename) {
    var url = global.URL.createObjectURL(blob);
    var a = global.document.createElement("a");
    a.href = url;
    a.download = filename;
    a.style.display = "none";
    global.document.body.appendChild(a);
    a.click();
    global.setTimeout(function () {
      global.document.body.removeChild(a);
      global.URL.revokeObjectURL(url);
    }, 4000);
  }

  /* ---------------- 主流程 ---------------- */

  function finishSuccess(card, filename) {
    if (card) {
      var fill = card.querySelector("#downloadFill");
      if (fill) fill.style.width = "100%";
      card.querySelector(".xd-dlcard-meta").textContent = filename;
      global.setTimeout(function () { removeCard(card); }, 1600);
    }
  }

  function cleanup() {
    active = null;
  }

  /**
   * 下载一组路径：ZIP 或单文件。
   * @param {string[]} paths
   * @param {{title?:string, name?:string}} opts
   */
  function downloadPaths(paths, opts) {
    var list = (paths || []).filter(Boolean);
    if (!list.length) return Promise.resolve(false);
    var o = opts || {};
    var single = list.length === 1 && !U.isDirPath(list[0]);
    var filename = single
      ? U.basename(list[0])
      : (o.name || defaultName()) + ".zip";

    if (XD.host.inShell()) {
      if (!XD.host.has("net.download")) {
        XD.menus.toast("这个 XShell 版本没有「托管下载」，改用浏览器保存", { type: "warn" });
        return browserDownload(list, filename, o);
      }
      return shellDownload(list, filename).catch(function (err) {
        if (!err || err.code !== "EFALLBACK") throw err;
        var cause = err.cause || err;
        // 壳的页面下载会被拦截，浏览器路径只有 File System Access API 能落盘
        if (typeof global.showSaveFilePicker !== "function") {
          API.reportError(cause, "XShell 下载失败");
          return false;
        }
        XD.menus.toast("XShell 没能下载（" + API.describe(cause) + "），改用浏览器保存", { type: "warn" });
        return browserDownload(list, filename, o);
      });
    }
    return browserDownload(list, filename, o);
  }

  /** 浏览器路径：ZIP（或单文件）流式下载，有 picker 就边下边写盘。 */
  function browserDownload(list, filename, o) {
    o = o || {};
    var single = list.length === 1 && !U.isDirPath(list[0]);
    var controller = new global.AbortController();
    var card = ensureCard(o.title || (single ? "正在下载 " + U.basename(list[0]) : "正在打包 " + list.length + " 项"));
    active = { controller: controller, card: card };
    var cancelBtn = card.querySelector("#downloadCancel");
    if (cancelBtn) {
      cancelBtn.addEventListener("click", function () {
        controller.abort();
        removeCard(card);
        XD.state.status("已取消下载", "warn");
        cleanup();
      });
    }

    return pickTarget(filename).then(function (writable) {
      return (single
        ? API.downloadResponse(list[0], { signal: controller.signal })
        : API.zip(list, o.name || defaultName(), { signal: controller.signal })
      ).then(function (res) {
        var headerName = single
          ? filename
          : filenameFromDisposition(res.headers.get("Content-Disposition"), filename);
        var total = Number(res.headers.get("Content-Length")) || 0;

        var writer = writable;
        var writeChain = Promise.resolve();

        function writeChunk(value) {
          if (!writer) return;
          writeChain = writeChain.then(function () {
            return writer.write(value);
          }).catch(function () { writer = null; });
        }

        return readStream(res, function (loaded, speed) {
          paint(card, loaded, total, speed);
        }, controller.signal, writable ? writeChunk : null).then(function (result) {
          if (writer) {
            return writeChain.then(function () { return writer.close(); }).then(function () {
              finishSuccess(card, headerName);
              return true;
            });
          }
          downloadBlob(result.blob, headerName);
          finishSuccess(card, headerName);
          return true;
        }).catch(function (err) {
          if (writer) { try { writer.abort(); } catch (e) { /* 忽略 */ } }
          throw err;
        });
      });
    }).then(function (ok) {
      cleanup();
      return ok;
    }).catch(function (err) {
      removeCard(card);
      cleanup();
      if (err && (err.name === "AbortError" || err.code === "ABORTED")) return false;
      API.reportError(err, "下载失败");
      return false;
    });
  }

  function downloadSelection(entries) {
    var paths = zipPaths(entries);
    if (!paths.length) {
      XD.menus.toast("先选中要下载的文件", { type: "warn" });
      return Promise.resolve(false);
    }
    return downloadPaths(paths);
  }

  /* ---------------- XShell 通道 ---------------- */

  /** 壳里页面下载会被拦截：逐个文件交给 host.net.download（带类型审批）。 */
  function expandFiles(paths, out, depth) {
    if (depth > 8) return Promise.resolve(out);
    var chain = Promise.resolve();
    paths.forEach(function (path) {
      chain = chain.then(function () {
        if (!U.isDirPath(path)) {
          out.push(path);
          return null;
        }
        return API.list(path).then(function (res) {
          var children = ((res && res.entries) || []).map(function (e) { return e.path; });
          return expandFiles(children, out, depth + 1);
        }).catch(function () { return null; });
      });
    });
    return chain.then(function () { return out; });
  }

  function shellDownload(paths, filename) {
    var card = ensureCard("交给 XShell 下载");
    return expandFiles(paths, [], 0).then(function (files) {
      if (!files.length) {
        removeCard(card);
        XD.menus.toast("没有可交给 XShell 下载的文件", { type: "warn" });
        return false;
      }
      paint(card, 0, files.length, 0);
      var chain = Promise.resolve();
      files.forEach(function (path, idx) {
        chain = chain.then(function () {
          // 跨站（svc.localhost）用短签名 URL；壳的 net.download 认得 svc 地址并转发。
          return API.previewUrl(path).then(function (url) {
            return XD.host.download({
              url: url,
              filename: U.basename(path),
              kind: "file"
            });
          }).then(function () {
            paint(card, idx + 1, files.length, 0);
            return true;
          });
        });
      });
      return chain.then(function () {
        finishSuccess(card, files.length + " 个文件");
        void filename;
        return true;
      });
    }).catch(function (err) {
      removeCard(card);
      // 交给 downloadPaths 决定降级（壳拒绝 / 类型未批准 / 引擎缺失）
      var e = new Error(API.describe(err));
      e.code = "EFALLBACK";
      e.cause = err;
      throw e;
    });
  }

  /* ---------------- 复制下载链接 ---------------- */

  function copyDownloadLinks(entries) {
    var list = (entries || []).filter(Boolean);
    if (!list.length) return Promise.resolve(false);
    var lines = list.map(function (entry) {
      if (entry.isDir || U.isDirPath(entry.path)) {
        return entry.path + "（文件夹：请用「下载」打包为 ZIP）";
      }
      return API.downloadUrl(entry.path);
    });
    var text = lines.join("\n");
    return Promise.resolve(XD.menus.copyText(text)).then(function (ok) {
      XD.menus.toast(ok ? "已复制 " + list.length + " 个下载链接" : "复制失败：浏览器不允许访问剪贴板",
        { type: ok ? "success" : "warn" });
      return ok;
    });
  }

  XD.download = {
    zipPaths: zipPaths,
    defaultName: defaultName,
    downloadPaths: downloadPaths,
    downloadSelection: downloadSelection,
    copyDownloadLinks: copyDownloadLinks,
    filenameFromDisposition: filenameFromDisposition
  };
})(window);
