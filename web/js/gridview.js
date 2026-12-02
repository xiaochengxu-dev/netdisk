/* 缩略图网格视图：窗口化渲染 + 图片懒加载（不新增接口，直接用 /api/download?path=）。
 *
 * 和列表共享同一套选择模型与框选引擎（XD.listview.marquee），
 * 只是几何从「一行」变成「网格单元」。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var CFG = XD.config;
  var U = XD.util;
  var F = XD.format;

  var refs = { container: null, selBox: null };
  var rows = [];
  var viewKind = "files";
  var cols = 1;
  var handlers = { onOpen: null, onContextMenu: null, onBackgroundContextMenu: null };
  var marquee = null;

  var PAD = 8;

  function cellWidth() { return CFG.GRID_CELL_W; }
  function cellHeight() { return CFG.GRID_CELL_H; }
  function gap() { return CFG.GRID_GAP; }

  function metrics() {
    var width = refs.container ? refs.container.clientWidth || 600 : 600;
    var usable = Math.max(cellWidth(), width - PAD * 2);
    var perRow = Math.max(1, Math.floor((usable + gap()) / (cellWidth() + gap())));
    return {
      cols: perRow,
      width: width,
      contentW: perRow * cellWidth() + (perRow - 1) * gap() + PAD * 2
    };
  }

  function cellRect(index) {
    var m = metrics();
    var col = index % m.cols;
    var row = Math.floor(index / m.cols);
    return {
      x: PAD + col * (cellWidth() + gap()),
      y: PAD + row * (cellHeight() + gap()),
      w: cellWidth(),
      h: cellHeight()
    };
  }

  function selectedMap() {
    var state = XD.state.get();
    var map = Object.create(null);
    for (var i = 0; i < state.selection.length; i += 1) map[state.selection[i]] = true;
    return map;
  }

  function thumbHtml(item) {
    var kind = F.kindOf(item);
    if (kind === "image") {
      var src = XD.api.downloadUrl(item.path);
      return '<img src="' + U.escapeAttr(src) + '" alt="" loading="lazy" decoding="async">';
    }
    return XD.listview.iconHtml(item, 34);
  }

  function render(nextRows, kind) {
    if (!refs.container) return;
    if (kind) viewKind = kind;
    rows = nextRows || [];
    var state = XD.state.get();
    var sel = selectedMap();
    var m = metrics();
    cols = m.cols;
    var cellH = cellHeight();
    var cellW = cellWidth();
    var g = gap();
    var totalRows = Math.ceil(rows.length / m.cols);

    var spacer = refs.container.querySelector(".xd-grid-spacer");
    if (!spacer) {
      spacer = U.el("div", "xd-grid-spacer");
      refs.container.appendChild(spacer);
    }
    spacer.style.height = totalRows * (cellH + g) + PAD + "px";
    spacer.style.width = Math.max(m.width, m.contentW) + "px";

    var scrollTop = refs.container.scrollTop;
    var viewH = refs.container.clientHeight || 400;
    var firstRow = Math.max(0, Math.floor(scrollTop / (cellH + g)) - 1);
    var lastRow = Math.min(totalRows, Math.ceil((scrollTop + viewH) / (cellH + g)) + 1);

    var html = "";
    for (var r = firstRow; r < lastRow; r += 1) {
      for (var c = 0; c < m.cols; c += 1) {
        var i = r * m.cols + c;
        if (i >= rows.length) break;
        var item = rows[i];
        var selected = !!sel[item.path];
        var cls = "xd-grid-cell" + (selected ? " is-selected" : "") +
          (state.cursor === item.path ? " is-cursor" : "");
        var name = item.name || U.basename(item.path || "");
        var dropAttr = item.isDir ? ' data-dir="1" data-drop="' + U.escapeAttr(item.path) + '"' : "";
        html += '<div class="' + cls + '" role="option" aria-selected="' + (selected ? "true" : "false") +
          '" data-index="' + i + '" data-path="' + U.escapeAttr(item.path) + '"' + dropAttr + ' draggable="true" ' +
          'style="left:' + (PAD + c * (cellW + g)) + "px;top:" + (PAD + r * (cellH + g)) + "px;width:" +
          cellW + "px;height:" + cellH + 'px">' +
          '<div class="xd-grid-thumb">' + thumbHtml(item) + "</div>" +
          '<div class="xd-grid-name" title="' + U.escapeAttr(item.path) + '">' +
          U.escapeHtml(name) + "</div></div>";
      }
    }
    spacer.innerHTML = html;
  }

  function paintSelection() {
    if (!refs.container) return;
    var state = XD.state.get();
    var sel = selectedMap();
    var nodes = refs.container.querySelectorAll(".xd-grid-cell");
    for (var i = 0; i < nodes.length; i += 1) {
      var path = nodes[i].getAttribute("data-path");
      var on = !!sel[path];
      nodes[i].classList.toggle("is-selected", on);
      nodes[i].classList.toggle("is-cursor", state.cursor === path);
      nodes[i].setAttribute("aria-selected", on ? "true" : "false");
    }
  }

  function itemAt(index) {
    return rows[index] || null;
  }

  function scrollToPath(path) {
    var idx = -1;
    for (var i = 0; i < rows.length; i += 1) {
      if (rows[i].path === path) { idx = i; break; }
    }
    if (idx < 0) return false;
    var m = metrics();
    var rect = cellRect(idx);
    var viewH = refs.container.clientHeight || 400;
    if (rect.y < refs.container.scrollTop || rect.y + rect.h > refs.container.scrollTop + viewH) {
      refs.container.scrollTop = Math.max(0, rect.y - Math.floor(viewH / 2) + Math.floor(rect.h / 2));
    }
    paintSelection();
    return true;
  }

  function bind() {
    var container = refs.container;

    container.addEventListener("mousedown", function (ev) {
      var node = ev.target.closest && ev.target.closest(".xd-grid-cell");
      if (!node || ev.button !== 0) return;
      var item = itemAt(Number(node.getAttribute("data-index")));
      if (!item) return;
      var state = XD.state.get();
      var next = XD.selection.click(
        { paths: state.selection, anchor: state.anchor },
        XD.state.order(),
        item.path,
        { ctrl: ev.ctrlKey || ev.metaKey, shift: ev.shiftKey }
      );
      XD.state.applySelection(next);
      container.focus({ preventScroll: true });
    });

    container.addEventListener("dblclick", function (ev) {
      var node = ev.target.closest && ev.target.closest(".xd-grid-cell");
      if (!node) return;
      var item = itemAt(Number(node.getAttribute("data-index")));
      if (item && typeof handlers.onOpen === "function") handlers.onOpen(item);
    });

    container.addEventListener("contextmenu", function (ev) {
      var node = ev.target.closest && ev.target.closest(".xd-grid-cell");
      ev.preventDefault();
      if (!node) {
        if (typeof handlers.onBackgroundContextMenu === "function") {
          handlers.onBackgroundContextMenu(ev.clientX, ev.clientY);
        }
        return;
      }
      var item = itemAt(Number(node.getAttribute("data-index")));
      if (!item) return;
      if (!XD.state.isSelected(item.path)) {
        var state = XD.state.get();
        XD.state.applySelection(XD.selection.click(
          { paths: state.selection, anchor: state.anchor },
          XD.state.order(),
          item.path,
          {}
        ));
      }
      if (typeof handlers.onContextMenu === "function") {
        handlers.onContextMenu(item, ev.clientX, ev.clientY);
      }
    });

    /* 缩略图加载失败：退回图标（error 不冒泡，用捕获阶段） */
    container.addEventListener("error", function (ev) {
      var img = ev.target;
      if (!img || img.tagName !== "IMG") return;
      var cell = img.closest ? img.closest(".xd-grid-cell") : null;
      if (!cell) return;
      var item = itemAt(Number(cell.getAttribute("data-index")));
      var thumb = cell.querySelector(".xd-grid-thumb");
      if (thumb) thumb.innerHTML = XD.listview.iconHtml(item || {}, 34);
    }, true);

    container.addEventListener("keydown", function (ev) {
      var state = XD.state.get();
      var order = XD.state.order();
      if (!order.length) return;
      var idx = state.cursor ? order.indexOf(state.cursor) : -1;
      var nextIdx = idx;
      if (ev.key === "ArrowRight") nextIdx = idx < 0 ? 0 : Math.min(order.length - 1, idx + 1);
      else if (ev.key === "ArrowLeft") nextIdx = idx < 0 ? 0 : Math.max(0, idx - 1);
      else if (ev.key === "ArrowDown") nextIdx = idx < 0 ? 0 : Math.min(order.length - 1, idx + cols);
      else if (ev.key === "ArrowUp") nextIdx = idx < 0 ? 0 : Math.max(0, idx - cols);
      else if (ev.key === "Home") nextIdx = 0;
      else if (ev.key === "End") nextIdx = order.length - 1;
      else return;
      ev.preventDefault();
      var path = order[nextIdx];
      var next = ev.shiftKey
        ? XD.selection.click({ paths: state.selection, anchor: state.anchor || order[0] }, order, path, { shift: true })
        : XD.selection.click({ paths: state.selection, anchor: state.anchor }, order, path, {});
      XD.state.applySelection(next);
      scrollToPath(path);
    });

    container.addEventListener("scroll", U.throttle(function () {
      render(rows, viewKind);
    }, 16), { passive: true });

    if (global.ResizeObserver) {
      var ro = new global.ResizeObserver(U.throttle(function () {
        render(rows, viewKind);
      }, 80));
      ro.observe(container);
    }

    marquee = XD.listview.marquee({
      scrollEl: container,
      selBox: refs.selBox,
      count: function () { return rows.length; },
      rectOf: cellRect,
      order: function () { return XD.state.order(); }
    });
  }

  function init(options) {
    refs.container = options.container;
    refs.selBox = options.selBox;
    handlers.onOpen = options.onOpen || null;
    handlers.onContextMenu = options.onContextMenu || null;
    handlers.onBackgroundContextMenu = options.onBackgroundContextMenu || null;
    bind();
  }

  XD.gridview = {
    init: init,
    render: render,
    paintSelection: paintSelection,
    scrollToPath: scrollToPath,
    cellRect: cellRect,
    metrics: metrics
  };
})(window);
