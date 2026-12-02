/* 选择模型：单击 / Ctrl 加选 / Shift 区间 / Ctrl+A / 矩形框选。
 *
 * 全部是纯函数（给定顺序数组与修饰键，返回新的选择集），
 * 视图只负责把结果画出来 —— 这样自检台可以在没有 DOM 的情况下断言每一类操作。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});

  function empty() {
    return { paths: [], anchor: null, cursor: null };
  }

  function sameList(a, b) {
    if (a === b) return true;
    if (!a || !b || a.length !== b.length) return false;
    for (var i = 0; i < a.length; i += 1) {
      if (a[i] !== b[i]) return false;
    }
    return true;
  }

  function indexOf(order, path) {
    for (var i = 0; i < order.length; i += 1) {
      if (order[i] === path) return i;
    }
    return -1;
  }

  /** 闭区间 [from, to] 的路径数组，保持显示顺序。 */
  function range(order, from, to) {
    var a = indexOf(order, from);
    var b = indexOf(order, to);
    if (a < 0 || b < 0) return b >= 0 ? [order[b]] : [];
    var lo = Math.min(a, b);
    var hi = Math.max(a, b);
    return order.slice(lo, hi + 1);
  }

  /**
   * 一次点击之后的完整选择状态。
   * order  : 当前视图的路径顺序（排序后的可见顺序）
   * path   : 被点中的路径
   * mods   : { ctrl, shift }
   * model  : { paths, anchor }
   */
  function click(model, order, path, mods) {
    var m = model || empty();
    var mod = mods || {};
    var current = (m.paths || []).slice();

    if (mod.shift && m.anchor) {
      var span = range(order, m.anchor, path);
      var next = mod.ctrl ? mergeUnique(current, span) : span;
      return { paths: next, anchor: m.anchor, cursor: path };
    }
    if (mod.shift && !m.anchor) {
      return { paths: [path], anchor: path, cursor: path };
    }
    if (mod.ctrl) {
      var idx = current.indexOf(path);
      var toggled;
      if (idx >= 0) {
        toggled = current.slice(0, idx).concat(current.slice(idx + 1));
      } else {
        toggled = current.concat([path]);
      }
      return { paths: toggled, anchor: path, cursor: path };
    }
    return { paths: [path], anchor: path, cursor: path };
  }

  function mergeUnique(a, b) {
    var out = a.slice();
    for (var i = 0; i < b.length; i += 1) {
      if (out.indexOf(b[i]) < 0) out.push(b[i]);
    }
    return out;
  }

  function toggle(model, order, path) {
    return click(model, order, path, { ctrl: true });
  }

  function selectAll(order) {
    return { paths: order.slice(), anchor: order.length ? order[0] : null, cursor: order.length ? order[order.length - 1] : null };
  }

  function clear() {
    return empty();
  }

  /* ---------------- 框选 ---------------- */

  /** 两个点 → 左上角 + 宽高的规范矩形。 */
  function rectFromPoints(x1, y1, x2, y2) {
    return {
      x: Math.min(x1, x2),
      y: Math.min(y1, y2),
      w: Math.abs(x2 - x1),
      h: Math.abs(y2 - y1)
    };
  }

  function intersects(a, b) {
    return a.x < b.x + b.w && a.x + a.w > b.x && a.y < b.y + b.h && a.y + a.h > b.y;
  }

  /**
   * 矩形命中的行下标。rectOf(i) 返回该行的 {x,y,w,h}（内容坐标系）。
   * 传入 range 可只检测可视区附近的行（万级列表用它避免全量遍历）。
   */
  function hitTest(count, rect, rectOf, span) {
    var out = [];
    var from = 0;
    var to = count;
    if (span) {
      from = Math.max(0, span.from);
      to = Math.min(count, span.to);
    }
    for (var i = from; i < to; i += 1) {
      if (intersects(rectOf(i), rect)) out.push(i);
    }
    return out;
  }

  /** 框选结束：把命中的下标映射回路径，并保留框选前的选择（Ctrl 拖选是加选）。 */
  function fromIndices(order, indices, mods) {
    var paths = indices.map(function (i) { return order[i]; }).filter(Boolean);
    if (mods && mods.ctrl) {
      return { paths: mergeUnique((mods.base || []).slice(), paths), anchor: paths.length ? paths[0] : (mods.base && mods.base[0]) || null, cursor: paths.length ? paths[paths.length - 1] : null };
    }
    return { paths: paths, anchor: paths.length ? paths[0] : null, cursor: paths.length ? paths[paths.length - 1] : null };
  }

  /* ---------------- 选择集 → 摘要 ---------------- */

  function summary(entries, paths) {
    var chosen = [];
    var totalSize = 0;
    var dirCount = 0;
    var fileCount = 0;
    for (var i = 0; i < entries.length; i += 1) {
      var item = entries[i];
      if (!item || paths.indexOf(item.path) < 0) continue;
      chosen.push(item);
      if (item.isDir) dirCount += 1;
      else {
        fileCount += 1;
        totalSize += Number(item.size) || 0;
      }
    }
    return {
      count: chosen.length,
      dirs: dirCount,
      files: fileCount,
      size: totalSize,
      entries: chosen,
      single: chosen.length === 1 ? chosen[0] : null
    };
  }

  XD.selection = {
    empty: empty,
    click: click,
    toggle: toggle,
    selectAll: selectAll,
    clear: clear,
    range: range,
    rectFromPoints: rectFromPoints,
    intersects: intersects,
    hitTest: hitTest,
    fromIndices: fromIndices,
    summary: summary,
    sameList: sameList,
    indexOf: indexOf
  };
})(window);
