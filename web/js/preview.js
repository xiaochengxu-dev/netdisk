/* 预览浮层：图片（缩放/滚轮/旋转/适应）、视频/音频（原生控件，走 Range）、PDF（iframe）、
 * 文本/代码（等宽 + 行号，取 /api/text）、Markdown（最小安全渲染：先转义，再套结构）。
 *
 * 同目录里可预览的条目之间用 ← / → 切换；Esc 或点遮罩关闭。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var U = XD.util;
  var F = XD.format;
  var API = XD.api;

  var PREVIEWABLE = { image: true, video: true, audio: true, pdf: true, text: true, markdown: true, other: true };

  var el = {};
  var model = {
    open: false,
    entry: null,
    list: [],
    index: 0,
    scale: 1,
    rotate: 0,
    loading: false,
    requestId: 0
  };

  function previewable(entry) {
    if (!entry || entry.isDir) return false;
    return !!PREVIEWABLE[F.kindOf(entry)];
  }

  /* ==========================================================================
   * Markdown 最小安全渲染（自检台断言）
   * ========================================================================== */

  function safeUrl(url) {
    var decoded = String(url || "").replace(/&amp;/g, "&");
    if (/^https?:\/\//i.test(decoded)) return true;
    if (decoded.charAt(0) === "/" || decoded.charAt(0) === "#" || decoded.charAt(0) === ".") return true;
    if (/^mailto:/i.test(decoded)) return true;
    return false;
  }

  /** 行内：先整体转义，再识别链接 / 行内代码 / 粗体（不会引入未转义内容）。 */
  function inline(raw) {
    var escaped = U.escapeHtml(raw);
    var out = "";
    var rest = escaped;
    var linkRe = /\[([^\]]*)\]\(([^)\s]+)\)/;
    var guard = 0;
    while (guard < 200) {
      guard += 1;
      var m = linkRe.exec(rest);
      if (!m) break;
      out += rest.slice(0, m.index);
      var text = m[1];
      var url = m[2];
      if (safeUrl(url)) {
        out += '<a href="' + U.escapeAttr(url.replace(/"/g, "%22")) + '" target="_blank" rel="noopener noreferrer">' +
          text + "</a>";
      } else {
        out += text;
      }
      rest = rest.slice(m.index + m[0].length);
    }
    out += rest;
    out = out.replace(/`([^`]+)`/g, "<code>$1</code>");
    out = out.replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
    return out;
  }

  function renderMarkdown(text) {
    var lines = String(text == null ? "" : text).replace(/\r\n?/g, "\n").split("\n");
    var html = [];
    var inCode = false;
    var inList = false;
    var listType = "ul";

    function closeList() {
      if (!inList) return;
      html.push("</" + listType + ">");
      inList = false;
    }

    for (var i = 0; i < lines.length; i += 1) {
      var line = lines[i];

      if (/^\s*```/.test(line)) {
        if (inCode) {
          html.push("</code></pre>");
          inCode = false;
        } else {
          closeList();
          html.push("<pre><code>");
          inCode = true;
        }
        continue;
      }
      if (inCode) {
        html.push(U.escapeHtml(line) + "\n");
        continue;
      }

      var heading = /^(#{1,6})\s+(.*)$/.exec(line);
      if (heading) {
        closeList();
        var level = heading[1].length;
        html.push("<h" + level + ">" + inline(heading[2].trim()) + "</h" + level + ">");
        continue;
      }

      if (/^\s*([-*_])\s*\1\s*\1[\s-*_]*$/.test(line) || /^\s*---+\s*$/.test(line)) {
        closeList();
        html.push("<hr>");
        continue;
      }

      var ul = /^\s*[-*+]\s+(.*)$/.exec(line);
      var ol = /^\s*\d+[.)]\s+(.*)$/.exec(line);
      if (ul || ol) {
        var want = ul ? "ul" : "ol";
        if (!inList || listType !== want) {
          closeList();
          html.push("<" + want + ">");
          inList = true;
          listType = want;
        }
        html.push("<li>" + inline((ul || ol)[1]) + "</li>");
        continue;
      }

      var quote = /^\s*>\s?(.*)$/.exec(line);
      if (quote) {
        closeList();
        html.push("<blockquote>" + inline(quote[1]) + "</blockquote>");
        continue;
      }

      if (!line.trim()) {
        closeList();
        continue;
      }

      closeList();
      html.push("<p>" + inline(line.trim()) + "</p>");
    }

    if (inCode) html.push("</code></pre>");
    closeList();
    return html.join("\n");
  }

  /* ==========================================================================
   * 视图
   * ========================================================================== */

  function refs() {
    if (el.layer) return el;
    el.layer = U.byId("previewLayer");
    el.body = U.byId("previewBody");
    el.name = U.byId("previewName");
    el.meta = U.byId("previewMeta");
    el.icon = U.byId("previewIcon");
    el.foot = U.byId("previewFoot");
    el.zoomGroup = U.byId("previewZoomGroup");
    return el;
  }

  function current() {
    return model.list[model.index] || model.entry;
  }

  function paintImage() {
    var img = el.body.querySelector("img.xd-preview-image");
    if (!img) return;
    img.style.transform = "scale(" + model.scale.toFixed(2) + ") rotate(" + model.rotate + "deg)";
  }

  function setMessage(icon, title, note) {
    el.body.innerHTML = "";
    var box = U.el("div", "xd-preview-message");
    var ic = U.el("span", "xd-preview-ic");
    ic.innerHTML = U.icon(icon, 34);
    box.appendChild(ic);
    box.appendChild(U.el("strong", "", title));
    if (note) box.appendChild(U.el("span", "xd-muted", note));
    var dl = U.el("button", "xui-btn is-sm is-primary", "下载这个文件");
    dl.type = "button";
    dl.addEventListener("click", function () {
      XD.download.downloadPaths([current().path]);
    });
    box.appendChild(dl);
    el.body.appendChild(box);
  }

  function render() {
    var entry = current();
    if (!entry) return;
    var kind = F.kindOf(entry);
    var url = "";

    el.name.textContent = entry.name || U.basename(entry.path);
    el.meta.textContent = (kind === "folder" ? "文件夹" : F.typeName(entry)) +
      (entry.size ? " · " + F.size(entry.size) : "") + " · " + F.dateTime(entry.mtime);
    el.icon.innerHTML = XD.listview.iconHtml(entry, 18);
    el.zoomGroup.hidden = kind !== "image";
    el.foot.textContent = "";
    el.body.innerHTML = "";
    model.scale = 1;
    model.rotate = 0;
    model.requestId += 1;
    var rid = model.requestId;

    /** 媒体地址要等签名链接（跨站不能带 Authorization）。 */
    function withUrl(apply) {
      API.previewUrl(entry.path).then(function (u) {
        if (rid !== model.requestId) return;
        url = u;
        apply(u);
      }).catch(function (err) {
        if (rid !== model.requestId) return;
        setMessage("warn", "读取失败", API.describe(err));
      });
    }

    if (kind === "image") {
      var img = U.el("img", "xd-preview-image");
      img.alt = entry.name || "";
      img.draggable = false;
      img.addEventListener("load", function () {
        el.foot.textContent = img.naturalWidth + " × " + img.naturalHeight + " 像素";
      });
      img.addEventListener("error", function () {
        setMessage("warn", "图片加载失败", "文件可能已损坏，或服务端拒绝访问。");
      });
      el.body.appendChild(img);
      paintImage();
      withUrl(function (u) { loadImage(img, entry, u); });
      return;
    }

    if (kind === "video") {
      var video = U.el("video");
      video.controls = true;
      video.preload = "metadata";
      video.addEventListener("error", function () {
        setMessage("warn", "视频无法播放", "浏览器不支持这个编码，可以下载后本地播放。");
      });
      el.foot.textContent = "拖动进度条按需请求（服务端支持 Range）";
      el.body.appendChild(video);
      withUrl(function (u) { video.src = u; });
      return;
    }

    if (kind === "audio") {
      var audio = U.el("audio");
      audio.controls = true;
      audio.preload = "metadata";
      el.foot.textContent = "音频播放中";
      el.body.appendChild(audio);
      withUrl(function (u) { audio.src = u; });
      return;
    }

    if (kind === "pdf") {
      var frame = U.el("iframe", "xd-preview-frame");
      frame.title = entry.name || "PDF 预览";
      el.foot.textContent = "PDF 由浏览器内置查看器渲染";
      el.body.appendChild(frame);
      withUrl(function (u) { frame.src = u; });
      return;
    }

    if (kind === "markdown" || kind === "text" || kind === "other") {
      setMessage("fileText", "正在读取文本…", "");
      loadText(entry).then(function (out) {
        if (rid !== model.requestId) return;
        paintText(kind, out.text, out.meta);
      }).catch(function (err) {
        if (rid !== model.requestId) return;
        if (err && err.code === "EINVAL") {
          setMessage("warn", "这个文件不支持文本预览", "可能是二进制文件，下载后本地打开试试。");
          return;
        }
        setMessage("warn", "读取失败", API.describe(err));
      });
      return;
    }

    setMessage("file", "这个类型暂时不能预览", "点下面的按钮下载到本地打开。");
  }

  /** 图片读穿：本机缓存命中直接出（秒开、可离线），否则远程并在成功后回填。 */
  function loadImage(img, entry, url) {
    var lc = XD.localcache;
    if (!lc || !lc.available()) {
      img.src = url;
      return;
    }
    lc.get(entry.path).then(function (blob) {
      if (blob) {
        img.src = URL.createObjectURL(blob);
        return true;
      }
      img.src = url;
      lc.fillFromUrl(entry.path, url, entry);
      return false;
    }).catch(function () {
      img.src = url;
    });
  }

  /** 文本读穿：命中缓存直接渲染；回源成功后把「已转码的 UTF-8 文本」写回本地。 */
  function loadText(entry) {
    var lc = XD.localcache;
    if (lc && lc.available()) {
      return lc.getText(entry.path).then(function (text) {
        if (text != null && text !== "") return { text: text, meta: { cached: true } };
        return fetchText(entry);
      });
    }
    return fetchText(entry);
  }

  function fetchText(entry) {
    return API.text(entry.path, XD.config.TEXT_MAX).then(function (res) {
      var text = (res && res.text) || "";
      var lc = XD.localcache;
      if (lc && lc.available()) lc.putText(entry.path, text, entry.mtime);
      return { text: text, meta: res || {} };
    });
  }

  function paintText(kind, text, meta) {
    el.body.innerHTML = "";
    if (kind === "markdown") {
      var md = U.el("div", "xd-preview-md");
      md.innerHTML = renderMarkdown(text);
      el.body.appendChild(md);
    } else {
      var wrap = U.el("div", "xd-preview-text");
      var code = U.el("div", "xd-preview-code");
      var lines = text.split("\n");
      var maxLines = 8000;
      if (lines.length > maxLines) lines = lines.slice(0, maxLines);
      var gutter = U.el("div", "xd-preview-lines");
      var src = U.el("div", "xd-preview-src");
      var numbers = [];
      for (var i = 1; i <= lines.length; i += 1) numbers.push(i);
      gutter.textContent = numbers.join("\n");
      src.textContent = lines.join("\n");
      code.appendChild(gutter);
      code.appendChild(src);
      wrap.appendChild(code);
      el.body.appendChild(wrap);
    }
    var notes = [];
    if (meta && meta.cached) notes.push("本机缓存");
    if (meta && meta.encoding && meta.encoding !== "utf-8") notes.push("编码 " + meta.encoding);
    if (meta && meta.truncated) notes.push("仅显示前 " + F.size(XD.config.TEXT_MAX));
    el.foot.textContent = notes.join(" · ") || (meta && meta.bytes ? F.size(meta.bytes) : "");
  }

  /* ==========================================================================
   * 打开 / 关闭 / 切换
   * ========================================================================== */

  function open(entry, entries) {
    refs();
    if (!entry) return;
    var all = entries || XD.state.visibleEntries();
    var list = all.filter(previewable);
    var idx = -1;
    for (var i = 0; i < list.length; i += 1) {
      if (list[i].path === entry.path) { idx = i; break; }
    }
    if (idx < 0) {
      list = [entry];
      idx = 0;
    }
    model.open = true;
    model.list = list;
    model.index = idx;
    model.entry = list[idx];
    el.layer.hidden = false;
    el.body.innerHTML = "";
    el.meta.textContent = "";
    el.foot.textContent = "";
    render();
    updateNav();
    var closeBtn = U.byId("previewClose");
    if (closeBtn) closeBtn.focus({ preventScroll: true });
  }

  function close() {
    refs();
    if (!model.open) return;
    model.open = false;
    model.requestId += 1;
    el.layer.hidden = true;
    el.body.innerHTML = "";
    var media = U.byId("previewBody");
    if (media) {
      var players = media.querySelectorAll("video, audio");
      for (var i = 0; i < players.length; i += 1) {
        try { players[i].pause(); } catch (err) { /* 忽略 */ }
        players[i].removeAttribute("src");
      }
    }
  }

  function isOpen() {
    return model.open;
  }

  function updateNav() {
    var prev = U.byId("previewPrev");
    var next = U.byId("previewNext");
    if (prev) prev.disabled = model.list.length < 2;
    if (next) next.disabled = model.list.length < 2;
  }

  function go(delta) {
    if (!model.open || model.list.length < 2) return;
    model.index = (model.index + delta + model.list.length) % model.list.length;
    model.entry = model.list[model.index];
    render();
    updateNav();
  }

  function next() { go(1); }
  function prev() { go(-1); }

  function zoom(factor) {
    if (F.kindOf(current()) !== "image") return;
    model.scale = U.clamp(model.scale * factor, 0.1, 8);
    paintImage();
  }

  function fit() {
    model.scale = 1;
    model.rotate = 0;
    paintImage();
  }

  function rotate() {
    if (F.kindOf(current()) !== "image") return;
    model.rotate = (model.rotate + 90) % 360;
    paintImage();
  }

  /** 键盘：返回 true 表示这次按键被预览器消费。 */
  function handleKey(ev) {
    if (!model.open) return false;
    if (ev.key === "Escape") {
      close();
      return true;
    }
    if (ev.key === "ArrowLeft") {
      prev();
      return true;
    }
    if (ev.key === "ArrowRight") {
      next();
      return true;
    }
    if (ev.key === "+" || ev.key === "=") {
      zoom(1.25);
      return true;
    }
    if (ev.key === "-") {
      zoom(0.8);
      return true;
    }
    if (ev.key === "0") {
      fit();
      return true;
    }
    return false;
  }

  /* ==========================================================================
   * 事件绑定
   * ========================================================================== */

  function bind() {
    refs();
    var layer = el.layer;

    /* 工具栏图标（XUI 图标集里没有专用按钮，这里一次填好） */
    var iconMap = {
      previewPrev: ["arrowLeft", "上一个"],
      previewNext: ["arrowRight", "下一个"],
      previewZoomOut: ["zoomOut", "缩小"],
      previewZoomIn: ["zoomIn", "放大"],
      previewFit: ["fit", "适应窗口"],
      previewRotate: ["rotate", "旋转"],
      previewDownload: ["download", "下载"],
      previewClose: ["close", "关闭"]
    };
    Object.keys(iconMap).forEach(function (id) {
      var node = U.byId(id);
      if (node && !node.innerHTML.trim()) node.innerHTML = U.icon(iconMap[id][0], 15);
    });

    layer.addEventListener("click", function (ev) {
      if (ev.target === layer || ev.target === el.body) close();
    });

    layer.addEventListener("wheel", function (ev) {
      if (F.kindOf(current()) !== "image") return;
      ev.preventDefault();
      zoom(ev.deltaY < 0 ? 1.12 : 0.9);
    }, { passive: false });

    var closeBtn = U.byId("previewClose");
    if (closeBtn) closeBtn.addEventListener("click", close);
    var prevBtn = U.byId("previewPrev");
    if (prevBtn) prevBtn.addEventListener("click", prev);
    var nextBtn = U.byId("previewNext");
    if (nextBtn) nextBtn.addEventListener("click", next);
    var zoomIn = U.byId("previewZoomIn");
    if (zoomIn) zoomIn.addEventListener("click", function () { zoom(1.25); });
    var zoomOut = U.byId("previewZoomOut");
    if (zoomOut) zoomOut.addEventListener("click", function () { zoom(0.8); });
    var fitBtn = U.byId("previewFit");
    if (fitBtn) fitBtn.addEventListener("click", fit);
    var rotateBtn = U.byId("previewRotate");
    if (rotateBtn) rotateBtn.addEventListener("click", rotate);
    var dl = U.byId("previewDownload");
    if (dl) dl.addEventListener("click", function () {
      var entry = current();
      if (entry) XD.download.downloadPaths([entry.path]);
    });
  }

  function init() {
    bind();
    refs();
    el.layer.hidden = true;
  }

  XD.preview = {
    init: init,
    open: open,
    close: close,
    isOpen: isOpen,
    next: next,
    prev: prev,
    handleKey: handleKey,
    renderMarkdown: renderMarkdown,
    previewable: previewable,
    getEntry: function () { return model.open ? current() : null; }
  };
})(window);
