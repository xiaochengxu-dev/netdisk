/* 本机缓存加速器（xdrive-locald）：只读读穿缓存，纯本地、零凭据。
 *
 * 契约见 docs/LOCALCACHE.md。
 *   - 由 XShell v0.4 的 svc.* 托管：svc.install 选 exe → svc.start 拿 baseUrl（https://svc.localhost/<id>）；
 *   - 页面只做两件事：命中就本地出；回源成功后 ≤32 MiB 的文本/图片/PDF 顺手回填；
 *   - 没有壳 / 没装扩展 → available() 为假，所有调用方保持原行为（远程）。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var U = XD.util;

  var KEY = "xdrive:localcache";       // { exe: "<路径>", baseUrl: "<逻辑地址>" }
  var SERVICE_ID = "localcache";
  var FILL_MAX_BYTES = 32 * 1024 * 1024;

  /* 壳把 args 原样传给进程，所以 -data 用 %LOCALAPPDATA%（locald 自己展开环境变量）。 */
  var SERVICE_ARGS = [
    "-p", "{port}",
    "-data", "%LOCALAPPDATA%\\XDrive\\cache",
    "-max-bytes", "2147483648",
    "-max-file", "268435456"
  ];

  var state = {
    exe: "",
    baseUrl: "",
    health: null,
    devMode: false,
    lastError: ""
  };

  function toast(message, opts) {
    if (global.XUI && global.XUI.ui) global.XUI.ui.toast(message, opts || {});
  }

  function supported() {
    // 暂不接入：bridge 0.5 的 svc.install 只接受 manifest 声明，locald 还没按新契约声明。
    // 见 docs/XSHELL-LOCAL-APP.md §3「不做什么」；接入时再打开这里。
    return false;
  }

  function load() {
    try {
      var raw = U.storageGet(KEY);
      if (!raw) return;
      var cfg = JSON.parse(raw);
      state.exe = cfg.exe || "";
      state.baseUrl = cfg.baseUrl || "";
    } catch (err) {
      /* 坏配置当没装 */
    }
  }

  function save() {
    U.storageSet(KEY, JSON.stringify({ exe: state.exe, baseUrl: state.baseUrl }));
  }

  /** 扩展是否在跑（有 baseUrl 且上次 status 说 running）。 */
  function available() {
    return !!(state.baseUrl && (state.devMode || (XD.host && XD.host.inShell && XD.host.inShell())));
  }

  function baseUrl() {
    return state.baseUrl;
  }

  function join(path) {
    var base = state.baseUrl.replace(/\/+$/, "");
    return base + "/file?path=" + encodeURIComponent(path);
  }

  function req(method, urlSuffix, body, contentType) {
    if (!state.baseUrl) return Promise.reject(new Error("本机缓存未启动"));
    var init = { method: method, cache: "no-store" };
    if (body !== undefined && body !== null) {
      init.body = body;
      if (contentType) init.headers = { "Content-Type": contentType };
    }
    return global.fetch(state.baseUrl.replace(/\/+$/, "") + urlSuffix, init);
  }

  /* ---------------- 安装 / 启停（壳的 svc.*） ---------------- */

  function install() {
    if (!supported()) return Promise.reject(new Error("当前 XShell 版本不支持插件（本机进程）（需要 v0.4+）"));
    return XD.host.call("svc.install", {
      id: SERVICE_ID,
      args: SERVICE_ARGS,
      health: "/health"
    }).then(function (res) {
      if (!res || res.cancelled) return false;
      state.exe = res.exe || "";
      save();
      return true;
    });
  }

  function start() {
    if (!supported()) return Promise.reject(new Error("当前 XShell 版本不支持插件（本机进程）"));
    if (!state.exe) return Promise.reject(new Error("先安装本机缓存程序"));
    return XD.host.call("svc.start", {
      id: SERVICE_ID,
      exe: state.exe,
      args: SERVICE_ARGS,
      health: "/health"
    }).then(function (res) {
      state.baseUrl = (res && res.baseUrl) || "";
      save();
      return refreshHealth();
    });
  }

  function stop() {
    if (!supported()) return Promise.resolve(false);
    return XD.host.call("svc.stop", { id: SERVICE_ID }).then(function () {
      state.health = null;
      return true;
    });
  }

  function forget() {
    if (!supported()) return Promise.resolve(false);
    return XD.host.call("svc.forget", { id: SERVICE_ID }).then(function () {
      state.baseUrl = "";
      state.exe = "";
      state.health = null;
      save();
      return true;
    });
  }

  function refreshHealth() {
    if (!state.baseUrl) return Promise.resolve(null);
    return global.fetch(state.baseUrl.replace(/\/+$/, "") + "/health", { cache: "no-store" })
      .then(function (res) {
        if (!res.ok) throw new Error("HTTP " + res.status);
        return res.json();
      })
      .then(function (health) {
        state.health = health;
        state.lastError = "";
        return health;
      })
      .catch(function (err) {
        state.health = null;
        state.lastError = (err && err.message) || String(err);
        return null;
      });
  }

  /* ---------------- 读穿 / 回填 ---------------- */

  /** 命中返回 Blob，未命中/不可用返回 null（不抛错，调用方按远程处理）。 */
  function get(path) {
    if (!available()) return Promise.resolve(null);
    return global.fetch(join(path), { cache: "no-store" }).then(function (res) {
      if (!res.ok) return null;
      return res.blob();
    }).catch(function () { return null; });
  }

  function put(path, bytes, mtime) {
    if (!available() || !bytes) return Promise.resolve(false);
    if (bytes.size !== undefined && bytes.size > FILL_MAX_BYTES) return Promise.resolve(false);
    var q = "/file?path=" + encodeURIComponent(path) + "&mtime=" + encodeURIComponent(mtime || "");
    return global.fetch(state.baseUrl.replace(/\/+$/, "") + q, {
      method: "PUT",
      body: bytes,
      cache: "no-store"
    }).then(function (res) { return res.ok; }).catch(function () { return false; });
  }

  /** 文本：缓存的是「服务端转码后的 UTF-8 文本」，命中直接当 utf-8 解。 */
  function getText(path) {
    return get(path).then(function (blob) {
      if (!blob) return null;
      return blob.text();
    }).catch(function () { return null; });
  }

  function putText(path, text, mtime) {
    if (!available() || typeof text !== "string") return Promise.resolve(false);
    var bytes = new global.Blob([text], { type: "text/plain; charset=utf-8" });
    if (bytes.size > FILL_MAX_BYTES) return Promise.resolve(false);
    return put(path, bytes, mtime);
  }

  /** 回源成功后异步回填（仅小文件；失败静默，别打扰用户）。 */
  function fillFromUrl(path, url, entry) {
    if (!available() || !entry) return Promise.resolve(false);
    var size = Number(entry.size) || 0;
    if (size > FILL_MAX_BYTES) return Promise.resolve(false);
    return global.fetch(url, { cache: "no-store" }).then(function (res) {
      if (!res.ok) return false;
      return res.blob();
    }).then(function (blob) {
      return put(path, blob, entry.mtime);
    }).catch(function () { return false; });
  }

  function purge() {
    if (!state.baseUrl) return Promise.resolve(false);
    return req("POST", "/purge").then(function (res) { return res.ok; }).catch(function () { return false; });
  }

  function status() {
    return refreshHealth();
  }

  load();

  // 开发/验收用：?localcache=/localcache（同源反代）或 http://127.0.0.1:18760
  try {
    var devBase = new global.URLSearchParams(global.location.search).get("localcache");
    if (devBase) { state.baseUrl = devBase; state.devMode = true; }
  } catch (err) { /* 忽略 */ }

  function humanBytes(n) {
    var v = Number(n) || 0;
    var unit = ["B", "KB", "MB", "GB", "TB"];
    var i = 0;
    while (v >= 1024 && i < unit.length - 1) { v /= 1024; i += 1; }
    return (i === 0 ? v : v.toFixed(1)) + " " + unit[i];
  }

  /** 设置页：安装 / 启动 / 停止 / 清空缓存 / 卸载登记。 */
  function settings() {
    var dlg = global.XUI.ui.dialog({
      title: "本机缓存加速器",
      body: '<div id="xdLocalCacheBox" class="xd-localcache">正在读取状态…</div>',
      actions: [{ label: "关闭", variant: "primary" }]
    });
    var box = dlg.element.querySelector("#xdLocalCacheBox");
    if (!box) return dlg;

    function paint() {
      var health = state.health;
      var installed = !!state.exe;
      var running = !!(health && health.ok);
      var rows = [
        ["能力", supported() ? "XShell 支持插件（本机进程）（svc.*）" : "当前壳不支持（需要 v0.4+）"],
        ["状态", running ? "运行中" : installed ? "已安装，未启动" : "未安装"],
        ["缓存位置", state.exe ? "由扩展自己管理（LOCALAPPDATA）" : "—"],
        ["缓存内容", health ? health.entries + " 项 / " + humanBytes(health.bytes) + "（上限 " + humanBytes(health.maxBytes) + "）" : "—"]
      ];
      var html = '<table class="xd-about">' + rows.map(function (r) {
        return "<tr><th>" + r[0] + "</th><td>" + U.escapeHtml(String(r[1])) + "</td></tr>";
      }).join("") + "</table>" +
        '<p class="xd-about-note">本机缓存只在这台电脑上保存<b>你看过的</b>小文件（文本/图片/PDF，单文件 ≤ 32 MiB），' +
        "不会上传、不持有密码；清空它不影响服务器上的文件。</p>" +
        '<div class="xd-localcache-actions">' +
        '<button class="xui-btn is-sm" id="xdLcInstall" type="button">' + (installed ? "重新选择程序…" : "安装…") + "</button>" +
        '<button class="xui-btn is-sm is-primary" id="xdLcStart" type="button"' + (installed && !running ? "" : " disabled") + ">启动</button>" +
        '<button class="xui-btn is-sm" id="xdLcStop" type="button"' + (running ? "" : " disabled") + ">停止</button>" +
        '<button class="xui-btn is-sm" id="xdLcPurge" type="button"' + (running ? "" : " disabled") + ">清空缓存</button>" +
        '<button class="xui-btn is-sm is-danger" id="xdLcForget" type="button"' + (installed ? "" : " disabled") + ">卸载登记</button>" +
        "</div>" +
        (state.lastError ? '<p class="xd-share-meta">最近一次错误：' + U.escapeHtml(state.lastError) + "</p>" : "");
      box.innerHTML = html;

      var bind = function (id, fn) {
        var el = box.querySelector(id);
        if (el) el.addEventListener("click", fn);
      };
      bind("#xdLcInstall", function () {
        install().then(function (ok) {
          if (ok) toast("已选择本机缓存程序，点「启动」开始使用", { type: "success" });
          return refreshHealth();
        }).then(paint, function (err) {
          toast("安装失败：" + ((err && err.message) || err), { type: "error" });
        });
      });
      bind("#xdLcStart", function () {
        start().then(function () {
          toast("本机缓存已启动", { type: "success" });
          paint();
        }, function (err) {
          toast("启动失败：" + ((err && err.message) || err), { type: "error" });
        });
      });
      bind("#xdLcStop", function () {
        stop().then(function () { toast("已停止", { type: "success" }); paint(); },
          function (err) { toast("停止失败：" + ((err && err.message) || err), { type: "error" }); });
      });
      bind("#xdLcPurge", function () {
        global.XUI.ui.confirm({ title: "清空本机缓存", message: "只删除这台电脑上的缓存，服务器文件不受影响。", danger: true })
          .then(function (yes) {
            if (!yes) return;
            purge().then(function (ok) {
              toast(ok ? "已清空" : "清空失败", { type: ok ? "success" : "warn" });
              return refreshHealth();
            }).then(paint);
          });
      });
      bind("#xdLcForget", function () {
        global.XUI.ui.confirm({ title: "卸载本机缓存", message: "停止进程并删除壳里的确认记录（不会删除缓存目录里的文件）。", danger: true })
          .then(function (yes) {
            if (!yes) return;
            forget().then(function () { toast("已卸载登记", { type: "success" }); paint(); });
          });
      });
    }

    refreshHealth().then(paint, paint);
    return dlg;
  }

  XD.localcache = {
    SERVICE_ID: SERVICE_ID,
    supported: supported,
    available: available,
    state: state,
    install: install,
    start: start,
    stop: stop,
    forget: forget,
    status: status,
    get: get,
    put: put,
    getText: getText,
    putText: putText,
    fillFromUrl: fillFromUrl,
    purge: purge,
    settings: settings,
    toast: toast
  };
})(window);
