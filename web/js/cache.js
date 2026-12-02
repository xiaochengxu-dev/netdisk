/* 目录列表缓存：只给「离线时还能看见上次浏览的内容」用，不是离线编辑。
 *
 * 边界（刻意保守）：
 *   - 只缓存 /api/list 的成功结果，按 path 存；最多 40 个目录、每个目录最多 3000 条；
 *   - 只读：离线时点击/下载/预览会走 API 并得到 EOFFLINE，界面提示需要联网；
 *   - 失效：登录/退出、切换账号、`?api=` 换后端时清空（见 app.js 的 clear 调用点）。
 * 存储用 localStorage（配额小、但足够缓存列表；大文件永远不进缓存）。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});

  var KEY = "xdrive.cache.list.v1";
  var MAX_DIRS = 40;
  var MAX_ENTRIES = 3000;

  var memo = null;

  function trimEntry(entry) {
    if (!entry || typeof entry !== "object") return null;
    return {
      name: entry.name,
      path: entry.path,
      isDir: !!entry.isDir,
      size: entry.size || 0,
      mtime: entry.mtime || "",
      ext: entry.ext || "",
      mime: entry.mime || "",
      kind: entry.kind || (entry.isDir ? "folder" : "other")
    };
  }

  function read() {
    if (memo) return memo;
    memo = {};
    try {
      var raw = global.localStorage.getItem(KEY);
      if (raw) {
        var parsed = JSON.parse(raw);
        if (parsed && typeof parsed === "object") memo = parsed;
      }
    } catch (err) {
      memo = {};
    }
    return memo;
  }

  function persist(map) {
    var paths = Object.keys(map);
    if (paths.length > MAX_DIRS) {
      paths
        .sort(function (a, b) { return (map[a].at || 0) - (map[b].at || 0); })
        .slice(0, paths.length - MAX_DIRS)
        .forEach(function (p) { delete map[p]; });
    }
    var text;
    try {
      text = JSON.stringify(map);
    } catch (err) {
      memo = {};
      return false;
    }
    try {
      global.localStorage.setItem(KEY, text);
      return true;
    } catch (err) {
      // 配额满：砍掉最旧的一半再试一次；仍失败就放弃缓存（不影响在线功能）
      var keep = Object.keys(map)
        .sort(function (a, b) { return (map[b].at || 0) - (map[a].at || 0); })
        .slice(0, Math.max(1, Math.floor(Object.keys(map).length / 2)));
      var next = {};
      keep.forEach(function (p) { next[p] = map[p]; });
      memo = next;
      try {
        global.localStorage.setItem(KEY, JSON.stringify(next));
        return true;
      } catch (err2) {
        return false;
      }
    }
  }

  function saveList(path, entries, truncated) {
    if (!path || !Array.isArray(entries)) return false;
    var list = [];
    for (var i = 0; i < entries.length && list.length < MAX_ENTRIES; i += 1) {
      var e = trimEntry(entries[i]);
      if (e) list.push(e);
    }
    var map = read();
    map[path] = { at: Date.now(), truncated: !!truncated, entries: list };
    return persist(map);
  }

  /** @returns {{at:number, truncated:boolean, entries:Array}|null} */
  function loadList(path) {
    var map = read();
    var hit = map[path || "/"];
    if (!hit || !Array.isArray(hit.entries)) return null;
    return { at: hit.at || 0, truncated: !!hit.truncated, entries: hit.entries };
  }

  function drop(path) {
    var map = read();
    if (map[path]) {
      delete map[path];
      persist(map);
    }
  }

  function clear() {
    memo = {};
    try {
      global.localStorage.removeItem(KEY);
    } catch (err) {
      /* 忽略 */
    }
  }

  function stats() {
    var map = read();
    var dirs = Object.keys(map).length;
    var items = 0;
    Object.keys(map).forEach(function (p) { items += (map[p].entries || []).length; });
    return { dirs: dirs, items: items };
  }

  XD.cache = {
    KEY: KEY,
    saveList: saveList,
    loadList: loadList,
    drop: drop,
    clear: clear,
    stats: stats
  };
})(window);
