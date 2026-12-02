/* 全局快捷键。
 *
 *   Enter          打开（文件夹进入 / 文件预览）
 *   F2             重命名
 *   Delete         删除（进回收站；回收站视图里是彻底删除）
 *   Backspace      上一级
 *   Ctrl+A         全选
 *   Ctrl+C / X / V 复制 / 剪切 / 粘贴
 *   Ctrl+Shift+N   新建文件夹
 *   F5             刷新
 *   Ctrl+F         聚焦搜索
 *   Shift+F10      打开右键菜单（等同鼠标右键）
 *   Esc            关闭浮层（预览优先）
 *   Alt+← / →      后退 / 前进
 *
 * 输入框、对话框、预览器里各有自己的按键语义：这里先让它们消费，再兜底。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});

  function isTypingTarget(node) {
    if (!node || !node.tagName) return false;
    var tag = node.tagName.toLowerCase();
    if (tag === "input" || tag === "textarea" || tag === "select") return true;
    if (node.isContentEditable) return true;
    return false;
  }

  function hasDialog() {
    return !!global.document.querySelector(".xui-dialog-backdrop.is-open, .xui-cmdk-backdrop.is-open");
  }

  function meta(ev) {
    return ev.ctrlKey || ev.metaKey;
  }

  function onKeyDown(ev) {
    /* 预览器优先（Esc / ← / → / 缩放） */
    if (XD.preview && XD.preview.isOpen()) {
      if (XD.preview.handleKey(ev)) {
        ev.preventDefault();
        return;
      }
    }

    if (ev.key === "Escape") {
      if (hasDialog()) return;   // 交给 XUI 的焦点陷阱
      if (XD.preview && XD.preview.isOpen()) {
        XD.preview.close();
        ev.preventDefault();
        return;
      }
      var panel = XD.util.byId("uploadPanel");
      if (panel && !panel.hidden) {
        panel.hidden = true;
        ev.preventDefault();
      }
      return;
    }

    if (hasDialog()) return;

    var typing = isTypingTarget(ev.target);
    var state = XD.state.get();
    if (!state.authed) return;

    /* 搜索框里的按键不抢 */
    if (typing) {
      if (ev.key === "Escape" && ev.target.id === "searchInput") {
        ev.target.value = "";
        XD.app.search("");
        ev.target.blur();
      }
      return;
    }

    if (meta(ev) && ev.shiftKey && (ev.key === "N" || ev.key === "n")) {
      ev.preventDefault();
      XD.app.newFolder();
      return;
    }
    if (meta(ev) && !ev.shiftKey && (ev.key === "a" || ev.key === "A")) {
      ev.preventDefault();
      XD.app.selectAll();
      return;
    }
    if (meta(ev) && (ev.key === "c" || ev.key === "C")) {
      if (!state.selection.length) return;
      ev.preventDefault();
      XD.app.copyPaths(state.selection, "copy");
      return;
    }
    if (meta(ev) && (ev.key === "x" || ev.key === "X")) {
      if (!state.selection.length) return;
      ev.preventDefault();
      XD.app.copyPaths(state.selection, "cut");
      return;
    }
    if (meta(ev) && (ev.key === "v" || ev.key === "V")) {
      ev.preventDefault();
      XD.app.paste();
      return;
    }
    if (meta(ev) && (ev.key === "f" || ev.key === "F")) {
      ev.preventDefault();
      XD.app.focusSearch();
      return;
    }

    if (ev.altKey && ev.key === "ArrowLeft") {
      ev.preventDefault();
      XD.app.back();
      return;
    }
    if (ev.altKey && ev.key === "ArrowRight") {
      ev.preventDefault();
      XD.app.forward();
      return;
    }

    if (ev.key === "Enter") {
      if (state.view === "trash") {
        if (state.selection.length) {
          ev.preventDefault();
          XD.app.restoreTrash(state.selection.slice());
        }
        return;
      }
      var entry = XD.app.currentEntry();
      if (entry) {
        ev.preventDefault();
        XD.app.open(entry);
      }
      return;
    }

    if (ev.key === "F2") {
      ev.preventDefault();
      XD.app.renameCurrent();
      return;
    }

    /* Shift+F10 / 菜单键：资源管理器里等价于右键 */
    if ((ev.key === "F10" && ev.shiftKey) || ev.key === "ContextMenu") {
      ev.preventDefault();
      XD.app.openContextMenu();
      return;
    }

    if (ev.key === "Delete") {
      if (!state.selection.length) return;
      ev.preventDefault();
      if (state.view === "trash") XD.app.purgeTrash(state.selection.slice());
      else XD.app.deletePaths(state.selection.slice());
      return;
    }

    if (ev.key === "Backspace") {
      if (state.view === "search") {
        ev.preventDefault();
        XD.app.search("");
        return;
      }
      if (state.view === "trash") return;
      ev.preventDefault();
      XD.app.up();
      return;
    }

    if (ev.key === "F5") {
      ev.preventDefault();
      XD.app.refresh();
    }
  }

  function init() {
    global.document.addEventListener("keydown", onKeyDown);
  }

  XD.keys = {
    init: init,
    isTypingTarget: isTypingTarget
  };
})(window);
