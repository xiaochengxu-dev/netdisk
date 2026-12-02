/* 拖拽：
 *   a) 系统资源管理器 → 页面（webkitGetAsEntry 递归目录，保持相对路径，入队上传到当前目录）
 *   b) 页面内条目 → 文件夹行 / 面包屑 / 侧栏（调 /api/move）
 *
 * 目录遍历展开成「上传计划」的部分是纯异步逻辑（只依赖 FileSystemEntry 契约），
 * 自检台用 mock entry 树直接断言展开顺序与目标路径。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var U = XD.util;

  var INTERNAL_MIME = "application/x-xdrive+json";
  var dragDepth = 0;
  var dragActive = false;
  var currentTarget = null;

  /* ==========================================================================
   * 1. 系统拖入 → 上传计划
   * ========================================================================== */

  function readAllEntries(dirEntry) {
    return new Promise(function (resolve) {
      var reader = dirEntry.createReader();
      var all = [];
      function step() {
        reader.readEntries(function (batch) {
          if (!batch || !batch.length) {
            resolve(all);
            return;
          }
          all = all.concat(Array.prototype.slice.call(batch));
          step();
        }, function () { resolve(all); });
      }
      step();
    });
  }

  function readFile(entry) {
    return new Promise(function (resolve) {
      entry.file(function (file) { resolve(file); }, function () { resolve(null); });
    });
  }

  /** 目录内先目录后文件、同级按名称排序，保证每次展开顺序一致。 */
  function sortNodes(nodes) {
    return nodes.slice().sort(function (a, b) {
      var ad = a && a.isDirectory === true;
      var bd = b && b.isDirectory === true;
      if (ad !== bd) return ad ? -1 : 1;
      return String(a.name || "").localeCompare(String(b.name || ""), "zh-Hans-CN", { numeric: true });
    });
  }

  /**
   * 把一批 FileSystemEntry 展开成上传计划。
   * @returns {Promise<Array<{file:File, relPath:string, name:string, size:number}>>}
   *   relPath 是相对「拖入根」的路径，例如 "资料/2026/报告.pdf"。
   */
  function expandEntries(roots) {
    var plan = [];

    function walkDir(dirEntry, prefix) {
      return readAllEntries(dirEntry).then(function (children) {
        return sortNodes(children).reduce(function (chain, child) {
          return chain.then(function () {
            var rel = prefix + child.name;
            if (child.isDirectory === true) return walkDir(child, rel + "/");
            return readFile(child).then(function (file) {
              if (!file) return null;
              plan.push({ file: file, relPath: rel, name: child.name, size: file.size || 0 });
              return null;
            });
          });
        }, Promise.resolve());
      });
    }

    return (roots || []).reduce(function (chain, entry) {
      return chain.then(function () {
        if (!entry) return null;
        if (entry.isDirectory === true) return walkDir(entry, entry.name + "/");
        return readFile(entry).then(function (file) {
          if (file) plan.push({ file: file, relPath: entry.name, name: entry.name, size: file.size || 0 });
          return null;
        });
      });
    }, Promise.resolve()).then(function () {
      return plan;
    });
  }

  /** 从 DataTransfer 里取 FileSystemEntry（Chromium 只有 items 能拿到目录）。 */
  function entriesFromDataTransfer(dt) {
    var roots = [];
    if (dt && dt.items && dt.items.length) {
      for (var i = 0; i < dt.items.length; i += 1) {
        var item = dt.items[i];
        if (!item || item.kind !== "file") continue;
        var entry = null;
        if (typeof item.webkitGetAsEntry === "function") entry = item.webkitGetAsEntry();
        if (entry) roots.push(entry);
      }
    }
    return roots;
  }

  /** 兜底：拿不到 entry（Firefox/旧内核）时只能展开平铺文件。 */
  function filesFromDataTransfer(dt) {
    var out = [];
    var files = (dt && dt.files) || [];
    for (var i = 0; i < files.length; i += 1) {
      var file = files[i];
      if (!file) continue;
      out.push({ file: file, relPath: file.name, name: file.name, size: file.size || 0 });
    }
    return out;
  }

  function planFromDataTransfer(dt) {
    var roots = entriesFromDataTransfer(dt);
    if (!roots.length) return Promise.resolve(filesFromDataTransfer(dt));
    return expandEntries(roots).then(function (plan) {
      return plan.length ? plan : filesFromDataTransfer(dt);
    });
  }

  /** 上传计划的最终落点：destDir + 相对路径（目录结构原样保留）。 */
  function planTargets(plan, destDir) {
    return (plan || []).map(function (item) {
      return {
        relPath: item.relPath,
        name: item.name,
        path: U.join(destDir || "/", item.relPath),
        dir: U.parent(U.join(destDir || "/", item.relPath)),
        size: item.size
      };
    });
  }

  function hasInternal(dt) {
    if (!dt) return false;
    var types = dt.types || [];
    for (var i = 0; i < types.length; i += 1) {
      if (types[i] === INTERNAL_MIME) return true;
    }
    return false;
  }

  function hasFiles(dt) {
    if (!dt) return false;
    var types = dt.types || [];
    for (var i = 0; i < types.length; i += 1) {
      if (types[i] === "Files") return true;
    }
    /* 有的内核 types 是空数组，只能退回 items / files 探测 */
    if (dt.items && dt.items.length) {
      for (var j = 0; j < dt.items.length; j += 1) {
        if (dt.items[j] && dt.items[j].kind === "file") return true;
      }
    }
    return false;
  }

  /* ==========================================================================
   * 2. 页面内拖拽 → 移动
   * ========================================================================== */

  var dragPaths = [];

  /** 内部拖拽的载荷（自检台直接断言这个字符串）。 */
  function dragPayload(paths) {
    return JSON.stringify({ op: "move", paths: (paths || []).slice() });
  }

  /** 目标目录能否接收这些路径；不能则给出原因（用于提示与无效光标）。 */
  function canDrop(paths, destDir) {
    var dest = U.normalizePath(destDir, true);
    var list = paths || [];
    if (!list.length) return { ok: false, reason: "没有可移动的项目" };
    if (!U.isDirPath(dest) && dest !== "/") return { ok: false, reason: "目标不是文件夹" };
    for (var i = 0; i < list.length; i += 1) {
      var p = list[i];
      if (U.isDirPath(p) && U.isAncestor(p, dest)) {
        return { ok: false, reason: "不能把文件夹移动到它自己或它的子目录里" };
      }
      if (U.parent(p) === dest) {
        return { ok: false, reason: "已经在该目录中" };
      }
      if (dest === p) return { ok: false, reason: "不能移动到自身" };
    }
    return { ok: true, reason: "" };
  }

  function clearHighlight() {
    var nodes = global.document.querySelectorAll(".is-drop-target, .is-drop-invalid");
    for (var i = 0; i < nodes.length; i += 1) {
      nodes[i].classList.remove("is-drop-target", "is-drop-invalid");
    }
    currentTarget = null;
  }

  function findDropTarget(node) {
    if (!node || !node.closest) return null;
    return node.closest("[data-drop]");
  }

  function onDocDragStart(ev) {
    var row = ev.target.closest ? ev.target.closest("[data-path]") : null;
    if (!row) return;
    var path = row.getAttribute("data-path");
    if (!path) return;
    var state = XD.state.get();
    if (!XD.state.isSelected(path)) {
      XD.state.applySelection(XD.selection.click(
        { paths: state.selection, anchor: state.anchor },
        XD.state.order(),
        path,
        {}
      ));
    }
    var paths = XD.state.get().selection.slice();
    dragPaths = paths;
    try {
      ev.dataTransfer.setData(INTERNAL_MIME, dragPayload(paths));
      ev.dataTransfer.setData("text/plain", paths.join("\n"));
      ev.dataTransfer.effectAllowed = "move";
    } catch (err) {
      /* 某些环境（壳内）禁止 setData，拖拽降级为「无载荷」但仍可高亮 */
    }
    row.classList.add("is-dragging");
  }

  function onDocDragEnd() {
    dragPaths = [];
    clearHighlight();
    var nodes = global.document.querySelectorAll(".is-dragging");
    for (var i = 0; i < nodes.length; i += 1) nodes[i].classList.remove("is-dragging");
    hideMask();
  }

  function onDocDragOver(ev) {
    var dt = ev.dataTransfer;

    /* 外部文件：整屏遮罩 */
    if (!hasInternal(dt) && hasFiles(dt)) {
      ev.preventDefault();
      if (dt.dropEffect !== "copy") dt.dropEffect = "copy";
      showMask();
      return;
    }

    if (!hasInternal(dt)) return;
    var target = findDropTarget(ev.target);
    if (!target) {
      if (currentTarget) clearHighlight();
      return;
    }
    var dest = target.getAttribute("data-drop");
    if (!dest) return;
    ev.preventDefault();
    ev.stopPropagation();
    if (dt) dt.dropEffect = "move";

    if (currentTarget && currentTarget !== target) {
      currentTarget.classList.remove("is-drop-target", "is-drop-invalid");
    }
    currentTarget = target;
    var check = canDrop(dragPaths, dest);
    target.classList.toggle("is-drop-target", check.ok);
    target.classList.toggle("is-drop-invalid", !check.ok);
    if (dt) dt.dropEffect = check.ok ? "move" : "none";
  }

  function onDocDrop(ev) {
    var dt = ev.dataTransfer;

    /* 外部文件 → 上传 */
    if (!hasInternal(dt) && hasFiles(dt)) {
      ev.preventDefault();
      ev.stopPropagation();
      hideMask();
      dragActive = false;
      dragDepth = 0;
      if (XD.state.get().view === "trash") {
        XD.menus.toast("回收站里不能上传，请先回到「我的云盘」", { type: "warn" });
        return;
      }
      var planPromise = planFromDataTransfer(dt);
      planPromise.then(function (plan) {
        if (!plan.length) {
          XD.menus.toast("没有读到可上传的文件", { type: "warn" });
          return;
        }
        XD.app.addUploadPlan(plan, XD.state.get().path);
      });
      return;
    }

    if (!hasInternal(dt)) return;
    var target = findDropTarget(ev.target);
    clearHighlight();
    if (!target) return;
    ev.preventDefault();
    ev.stopPropagation();

    var dest = target.getAttribute("data-drop");
    var payload = dragPaths.slice();
    dragPaths = [];
    if (!payload.length) {
      try {
        var raw = dt.getData(INTERNAL_MIME);
        if (raw) payload = (JSON.parse(raw) || {}).paths || [];
      } catch (err) {
        payload = [];
      }
    }
    if (!payload.length) return;
    if (!dest) return;
    XD.app.movePaths(payload, dest);
  }

  /* ==========================================================================
   * 3. 外部拖入遮罩
   * ========================================================================== */

  function maskEl() {
    return U.byId("dropMask");
  }

  function showMask() {
    var mask = maskEl();
    if (!mask) return;
    if (!dragActive) {
      dragActive = true;
      var pathEl = U.byId("dropMaskPath");
      if (pathEl) pathEl.textContent = XD.state.get().path;
      mask.hidden = false;
    }
  }

  function hideMask() {
    var mask = maskEl();
    if (mask) mask.hidden = true;
    dragActive = false;
    dragDepth = 0;
  }

  function onWindowDragEnter(ev) {
    if (!hasFiles(ev.dataTransfer) || hasInternal(ev.dataTransfer)) return;
    dragDepth += 1;
    ev.preventDefault();
    showMask();
  }

  function onWindowDragLeave(ev) {
    if (!hasFiles(ev.dataTransfer) || hasInternal(ev.dataTransfer)) return;
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) hideMask();
  }

  function onWindowDragOver(ev) {
    if (!hasFiles(ev.dataTransfer) || hasInternal(ev.dataTransfer)) return;
    ev.preventDefault();
    if (ev.dataTransfer) ev.dataTransfer.dropEffect = "copy";
    showMask();
  }

  function init() {
    global.document.addEventListener("dragstart", onDocDragStart);
    global.document.addEventListener("dragend", onDocDragEnd);
    global.document.addEventListener("dragover", onDocDragOver, true);
    global.document.addEventListener("drop", onDocDrop, true);
    global.document.addEventListener("dragenter", onWindowDragEnter);
    global.document.addEventListener("dragleave", onWindowDragLeave);
    global.document.addEventListener("dragover", onWindowDragOver);

    /* 拖到窗口外（dragend 之外的兜底）：失焦或鼠标离开文档时收遮罩 */
    global.addEventListener("blur", hideMask);
    global.document.addEventListener("mouseleave", function () {
      if (!dragActive) return;
      /* 只有确实在拖文件时才收，避免普通移动鼠标误收 */
      hideMask();
    });
  }

  XD.dnd = {
    INTERNAL_MIME: INTERNAL_MIME,
    init: init,
    expandEntries: expandEntries,
    planFromDataTransfer: planFromDataTransfer,
    planTargets: planTargets,
    dragPayload: dragPayload,
    sortNodes: sortNodes,
    canDrop: canDrop,
    hasFiles: hasFiles,
    hasInternal: hasInternal,
    hideMask: hideMask
  };
})(window);
