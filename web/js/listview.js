/* 详情列表视图 + 通用框选。
 *
 * 固定行高窗口化：只渲染可视区 ± overscan 的行（DOM 行数 ≤ 可见行数 + 2*overscan），
 * 10000 条时滚动不掉帧。所有状态从 XD.state 读，视图本身不存数据。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var CFG = XD.config;
  var U = XD.util;
  var F = XD.format;

  /* ---------------- 排序（自检台直接断言这里） ---------------- */

  var collator = null;
  function nameOf(entry) {
    return String((entry && entry.name) || "");
  }

  function compareName(a, b) {
    if (!collator) {
      try {
        collator = new global.Intl.Collator("zh-Hans-CN", { numeric: true, sensitivity: "base" });
      } catch (err) {
        collator = null;
      }
    }
    var an = nameOf(a);
    var bn = nameOf(b);
    if (collator) return collator.compare(an, bn);
    return an.localeCompare(bn);
  }

  function timeValue(entry) {
    var t = Date.parse(entry && entry.mtime ? entry.mtime : "");
    return isNaN(t) ? 0 : t;
  }

  /**
   * 排序比较器：目录永远在前（Windows 资源管理器口径），同组内按字段比较，
   * 完全相等时退回 path 比较，保证结果稳定、可复现。
   */
  function compare(a, b, sort) {
    var s = sort || CFG.DEFAULT_SORT;
    var aDir = !!(a && a.isDir);
    var bDir = !!(b && b.isDir);
    if (aDir !== bDir) return aDir ? -1 : 1;

    var result = 0;
    if (s.field === "size") {
      result = (Number(a.size) || 0) - (Number(b.size) || 0);
    } else if (s.field === "mtime") {
      result = timeValue(a) - timeValue(b);
    } else if (s.field === "type") {
      result = F.typeName(a).localeCompare(F.typeName(b), "zh-Hans-CN");
      if (result === 0) result = compareName(a, b);
    } else if (s.field === "path") {
      result = String(a.path || "").localeCompare(String(b.path || ""), "zh-Hans-CN");
    } else {
      result = compareName(a, b);
    }

    if (result === 0) result = String(a.path || "").localeCompare(String(b.path || ""));
    if (s.dir === "desc") {
      /* 目录优先不跟着倒序翻：倒序只翻同一组内部 */
      return -result;
    }
    return result;
  }

  function sortEntries(entries, sort) {
    return (entries || []).slice().sort(function (a, b) {
      return compare(a, b, sort);
    });
  }

  /* ---------------- 图标 ---------------- */

  function iconFor(entry) {
    var kind = F.kindOf(entry);
    if (kind === "folder") return "folder";
    if (kind === "image") return "image";
    if (kind === "video") return "film";
    if (kind === "audio") return "waveform";
    if (kind === "pdf") return "fileText";
    if (kind === "markdown") return "fileText";
    if (kind === "text") return "fileText";
    if (kind === "archive") return "layers";
    if (kind === "office") return "fileText";
    if (kind === "code") return "code";
    return "file";
  }

  function iconClass(entry) {
    if (entry && entry.isDir) return "is-folder";
    return "is-" + F.kindOf(entry);
  }

  function iconHtml(entry, size) {
    return '<span class="xd-ico ' + iconClass(entry) + '">' + U.icon(iconFor(entry), size || 17) + "</span>";
  }

  /* ---------------- 视图 ---------------- */

  var refs = {
    container: null,
    wrap: null,
    selBox: null,
    content: null
  };

  var rows = [];
  var viewKind = "files";
  var handlers = {
    onOpen: null,
    onContextMenu: null,
    onBackgroundContextMenu: null
  };

  function rowHeight() {
    return CFG.ROW_HEIGHT;
  }

  function selectedMap() {
    var state = XD.state.get();
    var map = Object.create(null);
    for (var i = 0; i < state.selection.length; i += 1) map[state.selection[i]] = true;
    return map;
  }

  function escapeA(text) {
    return U.escapeAttr(text);
  }

  function locationOf(item) {
    var p = item.originalDir && viewKind === "trash" ? item.originalDir : U.parent(item.path || "");
    return p === "/" ? "根目录" : p;
  }

  function cellsHtml(item, sel) {
    var name = U.escapeHtml(item.name);
    var title = escapeA(item.path || item.name);
    var out = "";
    out += '<span class="xd-cell xd-cell-name xd-cell-mergestart">' + iconHtml(item) +
      '<span class="xd-name" title="' + title + '">' + name + "</span></span>";

    if (viewKind === "search" || viewKind === "trash") {
      out += '<span class="xd-cell xd-cell-location" title="' + escapeA(locationOf(item)) + '">' +
        U.escapeHtml(F.ellipsis(locationOf(item), 64)) + "</span>";
    }

    out += '<span class="xd-cell xd-cell-mtime" title="' + escapeA(F.dateTime(item.mtime)) + '">' +
      U.escapeHtml(F.dateTime(item.mtime)) + "</span>";

    if (viewKind === "files" || viewKind === "recent") {
      out += '<span class="xd-cell xd-cell-type">' + U.escapeHtml(F.typeName(item)) + "</span>";
    }

    out += '<span class="xd-cell xd-cell-size">' +
      (item.isDir || item.size == null ? "—" : U.escapeHtml(F.size(item.size))) + "</span>";
    return out;
  }

  function rowClass(item, sel, state) {
    var cls = "xui-vlist-row xd-row";
    if (item.isDir) cls += " is-dir";
    if (sel[item.path]) cls += " is-selected";
    if (state.cursor === item.path) cls += " is-cursor";
    return cls;
  }

  function render(nextRows, kind) {
    if (!refs.container) return;
    if (kind) viewKind = kind;
    rows = nextRows || [];
    var state = XD.state.get();
    var sel = selectedMap();
    var h = rowHeight();

    var spacer = refs.container.querySelector(".xui-vlist-spacer");
    if (!spacer) {
      spacer = U.el("div", "xui-vlist-spacer");
      refs.container.appendChild(spacer);
    }
    /* 去掉加载骨架：它是容器的直接子节点，不能留在列表底下 */
    var skeleton = refs.container.querySelector(".xd-skeleton-list");
    if (skeleton && skeleton.parentNode) skeleton.parentNode.removeChild(skeleton);
    refs.container.style.overflow = "";
    spacer.style.height = rows.length * h + "px";

    var scrollTop = refs.container.scrollTop;
    var viewH = refs.container.clientHeight || 400;
    var overscan = CFG.OVERSCAN;
    var start = Math.max(0, Math.floor(scrollTop / h) - overscan);
    var end = Math.min(rows.length, Math.ceil((scrollTop + viewH) / h) + overscan);

    var html = "";
    for (var i = start; i < end; i += 1) {
      var item = rows[i];
      var dropAttr = item.isDir
        ? ' data-dir="1" data-drop="' + escapeA(item.path) + '"'
        : "";
      html += '<div class="' + rowClass(item, sel, state) + '" role="option" aria-selected="' +
        (sel[item.path] ? "true" : "false") + '" data-index="' + i + '" data-path="' +
        escapeA(item.path) + '"' + dropAttr + ' draggable="true" style="height:' + h +
        "px;top:" + i * h + 'px">' + cellsHtml(item, sel) + "</div>";
    }
    spacer.innerHTML = html;
    refs.container.setAttribute("data-rows", String(rows.length));
    refs.container.classList.remove("is-empty");
  }

  /** 只改选中态：框选/多选时按帧调用，比重建行便宜得多。 */
  function paintSelection() {
    if (!refs.container) return;
    var state = XD.state.get();
    var sel = selectedMap();
    var nodes = refs.container.querySelectorAll(".xd-row");
    for (var i = 0; i < nodes.length; i += 1) {
      var path = nodes[i].getAttribute("data-path");
      var on = !!sel[path];
      nodes[i].classList.toggle("is-selected", on);
      nodes[i].classList.toggle("is-cursor", state.cursor === path);
      nodes[i].setAttribute("aria-selected", on ? "true" : "false");
    }
  }

  function rowAt(index) {
    return rows[index] || null;
  }

  function indexFromEvent(ev) {
    var node = ev.target.closest ? ev.target.closest(".xd-row") : null;
    if (!node) return -1;
    return Number(node.getAttribute("data-index"));
  }

  function scrollToPath(path) {
    var idx = -1;
    for (var i = 0; i < rows.length; i += 1) {
      if (rows[i].path === path) { idx = i; break; }
    }
    if (idx < 0) return false;
    var h = rowHeight();
    var viewH = refs.container.clientHeight || 400;
    var top = idx * h;
    if (top < refs.container.scrollTop || top + h > refs.container.scrollTop + viewH) {
      refs.container.scrollTop = Math.max(0, top - Math.floor(viewH / 2) + Math.floor(h / 2));
    }
    paintSelection();
    return true;
  }

  /* ---------------- 通用框选引擎（列表与网格共用） ---------------- */

  /**
   * cfg: {
   *   scrollEl, selBox, wrapEl,
   *   count(): number,
   *   rectOf(i): {x,y,w,h},       // 内容坐标系
   *   order(): string[],          // 下标 → 路径
   * }
   */
  function attachMarquee(cfg) {
    var drag = null;

    function contentPoint(ev) {
      var box = cfg.scrollEl.getBoundingClientRect();
      return {
        x: ev.clientX - box.left + cfg.scrollEl.scrollLeft,
        y: ev.clientY - box.top + cfg.scrollEl.scrollTop
      };
    }

    function visibleSpan(top, bottom) {
      var h = rowHeight();
      return { from: Math.max(0, Math.floor(top / h) - 40), to: Math.ceil(bottom / h) + 40 };
    }

    function paint() {
      if (!drag) return;
      var rect = XD.selection.rectFromPoints(drag.startX, drag.startY, drag.curX, drag.curY);
      var order = cfg.order();
      var span = visibleSpan(rect.y, rect.y + rect.h);
      var hits = XD.selection.hitTest(
        order.length,
        rect,
        cfg.rectOf,
        { from: Math.min(span.from, order.length), to: Math.min(span.to, order.length) }
      );
      var next = XD.selection.fromIndices(order, hits, { ctrl: drag.ctrl, base: drag.base });
      XD.state.applySelection(next);

      /* 视觉框：内容坐标 → 视口坐标 */
      var box = cfg.selBox;
      var left = Math.min(drag.startX, drag.curX);
      var top = Math.min(drag.startY, drag.curY);
      box.style.left = left + "px";
      box.style.top = (top - cfg.scrollEl.scrollTop) + "px";
      box.style.width = Math.abs(drag.curX - drag.startX) + "px";
      box.style.height = Math.abs(drag.curY - drag.startY) + "px";
      box.hidden = false;
    }

    function autoScroll(ev) {
      var box = cfg.scrollEl.getBoundingClientRect();
      var edge = 26;
      var step = 0;
      if (ev.clientY < box.top + edge) step = -14;
      else if (ev.clientY > box.bottom - edge) step = 14;
      if (!step) return false;
      cfg.scrollEl.scrollTop += step;
      return true;
    }

    function onMove(ev) {
      if (!drag) return;
      var p = contentPoint(ev);
      drag.curX = p.x;
      drag.curY = p.y;
      autoScroll(ev);
      paint();
      ev.preventDefault();
    }

    function onUp() {
      if (!drag) return;
      drag = null;
      cfg.selBox.hidden = true;
      global.document.removeEventListener("mousemove", onMove, true);
      global.document.removeEventListener("mouseup", onUp, true);
      cfg.scrollEl.removeEventListener("scroll", onScrollDuringDrag);
    }

    function onScrollDuringDrag() {
      if (!drag) return;
      paint();
    }

    function onDown(ev) {
      if (ev.button !== 0) return;
      var target = ev.target;
      var onRow = target.closest ? target.closest(".xd-row, .xd-grid-cell") : null;
      if (onRow) return;
      var p = contentPoint(ev);
      var state = XD.state.get();
      drag = {
        startX: p.x,
        startY: p.y,
        curX: p.x,
        curY: p.y,
        ctrl: ev.ctrlKey || ev.metaKey,
        base: (ev.ctrlKey || ev.metaKey) ? state.selection.slice() : []
      };
      if (!drag.ctrl) {
        XD.state.applySelection(XD.selection.clear());
      }
      global.document.addEventListener("mousemove", onMove, true);
      global.document.addEventListener("mouseup", onUp, true);
      cfg.scrollEl.addEventListener("scroll", onScrollDuringDrag, { passive: true });
      ev.preventDefault();
    }

    cfg.scrollEl.addEventListener("mousedown", onDown);
    return { cancel: onUp };
  }

  /* ---------------- 事件绑定 ---------------- */

  var marquee = null;

  function bind() {
    var container = refs.container;

    container.addEventListener("mousedown", function (ev) {
      /* 点击列表空白：清空选择并把焦点交给列表（框选由 attachMarquee 接管） */
      var onRow = ev.target.closest && ev.target.closest(".xd-row");
      if (!onRow) return;
      if (ev.button !== 0) return;
      var idx = Number(onRow.getAttribute("data-index"));
      var item = rowAt(idx);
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
      var node = ev.target.closest && ev.target.closest(".xd-row");
      if (!node) return;
      var item = rowAt(Number(node.getAttribute("data-index")));
      if (item && typeof handlers.onOpen === "function") handlers.onOpen(item);
    });

    container.addEventListener("contextmenu", function (ev) {
      var node = ev.target.closest && ev.target.closest(".xd-row");
      ev.preventDefault();
      if (!node) {
        if (typeof handlers.onBackgroundContextMenu === "function") {
          handlers.onBackgroundContextMenu(ev.clientX, ev.clientY);
        }
        return;
      }
      var item = rowAt(Number(node.getAttribute("data-index")));
      if (!item) return;
      var state = XD.state.get();
      if (!XD.state.isSelected(item.path)) {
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

    /* 键盘：方向键移动光标，Shift 扩展选择 */
    container.addEventListener("keydown", function (ev) {
      var state = XD.state.get();
      var order = XD.state.order();
      if (!order.length) return;
      var idx = state.cursor ? order.indexOf(state.cursor) : -1;
      var nextIdx = idx;
      if (ev.key === "ArrowDown") nextIdx = idx < 0 ? 0 : Math.min(order.length - 1, idx + 1);
      else if (ev.key === "ArrowUp") nextIdx = idx < 0 ? 0 : Math.max(0, idx - 1);
      else if (ev.key === "Home") nextIdx = 0;
      else if (ev.key === "End") nextIdx = order.length - 1;
      else if (ev.key === "PageDown") nextIdx = Math.min(order.length - 1, idx + Math.floor((container.clientHeight || 400) / rowHeight()) - 1);
      else if (ev.key === "PageUp") nextIdx = Math.max(0, idx - Math.floor((container.clientHeight || 400) / rowHeight()) + 1);
      else return;

      ev.preventDefault();
      if (nextIdx < 0) return;
      var path = order[nextIdx];
      var next;
      if (ev.shiftKey) {
        next = XD.selection.click({ paths: state.selection, anchor: state.anchor || order[0] }, order, path, { shift: true });
      } else {
        next = XD.selection.click({ paths: state.selection, anchor: state.anchor }, order, path, {});
      }
      XD.state.applySelection(next);
      scrollToPath(path);
    });

    /* 滚动时重算窗口 */
    var onScroll = U.throttle(function () {
      render(rows, viewKind);
    }, 16);
    container.addEventListener("scroll", onScroll, { passive: true });

    /* 尺寸变化重算（侧栏折叠、窗口缩放） */
    if (global.ResizeObserver) {
      var ro = new global.ResizeObserver(U.throttle(function () {
        render(rows, viewKind);
      }, 80));
      ro.observe(container);
    }

    marquee = attachMarquee({
      scrollEl: container,
      selBox: refs.selBox,
      count: function () { return rows.length; },
      rectOf: function (i) {
        return { x: 0, y: i * rowHeight(), w: container.scrollWidth || container.clientWidth || 600, h: rowHeight() };
      },
      order: function () { return XD.state.order(); }
    });
  }

  function init(options) {
    refs.container = options.container;
    refs.wrap = options.wrap || options.container.parentNode;
    refs.selBox = options.selBox;
    refs.content = options.content;
    handlers.onOpen = options.onOpen || null;
    handlers.onContextMenu = options.onContextMenu || null;
    handlers.onBackgroundContextMenu = options.onBackgroundContextMenu || null;
    bind();
  }

  function setViewKind(kind) {
    viewKind = kind || "files";
  }

  XD.listview = {
    init: init,
    render: render,
    paintSelection: paintSelection,
    scrollToPath: scrollToPath,
    setViewKind: setViewKind,
    iconFor: iconFor,
    iconClass: iconClass,
    iconHtml: iconHtml,
    compare: compare,
    sortEntries: sortEntries,
    rowHeight: rowHeight,
    marquee: attachMarquee,
    getRows: function () { return rows; }
  };
})(window);
