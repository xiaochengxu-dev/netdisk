/* PWA 装配：Service Worker 注册、安装提示、build.json 版本轮询、离线兜底。
 *
 * 版本口径（与发布流水线一致）：
 *   页面 <meta name="build-id">  ← 流水线注入，代表「这份 HTML 是哪次构建」
 *   build.json                  ← 线上当前构建（本地没有时静默跳过）
 * 两者不一致 = 有新版本：前台弹 3 秒倒计时（可取消），后台标签页直接刷新。
 * 轮询 build.json 必须绕过 SW 缓存（cache: no-store + 时间戳）。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var U = XD.util;
  var CFG = XD.config;

  var POLL_MS = 5 * 60 * 1000;       /* build.json 轮询：只在页面可见时跑，5 分钟一次 */
  var SW_UPDATE_MS = 5 * 60 * 1000;  /* 重新拉 sw.js 的最小间隔 */
  var GRACE_MS = 3000;
  var DISMISS_KEY = CFG.STORAGE.installDismissed;

  var state = {
    swSupported: false,
    registered: false,
    standalone: false,
    canInstall: false,
    updateReady: false,
    buildId: null
  };

  var installPrompt = null;
  var banner = null;
  var countdown = null;      // { timer, id, left }
  var reloading = false;
  var pendingBuild = null;   // 有新版本但当前忙（上传中/对话框/预览）：等空闲再倒计时
  var lastSwUpdate = 0;

  function isLocalhost() {
    var h = global.location.hostname;
    return h === "localhost" || h === "127.0.0.1" || h === "[::1]" || h === "::1";
  }

  function secureEnough() {
    return global.location.protocol === "https:" || isLocalhost() || global.location.protocol === "file:";
  }

  /* ---------------- 提示条 ---------------- */

  function ensureBanner() {
    if (banner && global.document.body.contains(banner)) return banner;
    banner = U.byId("pwaBanner");
    if (!banner) {
      banner = U.el("div", "xd-banner");
      banner.id = "pwaBanner";
      banner.setAttribute("role", "status");
      banner.setAttribute("aria-live", "polite");
      global.document.body.appendChild(banner);
    }
    banner.hidden = true;
    return banner;
  }

  function hideBanner() {
    if (banner) banner.hidden = true;
  }

  /** actions: [{ label, primary, onClick }] */
  function showBanner(message, actions) {
    var bar = ensureBanner();
    bar.textContent = "";
    bar.appendChild(U.el("span", "", message));
    (actions || []).forEach(function (action) {
      var btn = U.el("button", "xui-btn is-sm" + (action.primary ? " is-primary" : " is-ghost"), action.label);
      btn.type = "button";
      btn.addEventListener("click", function () {
        hideBanner();
        if (typeof action.onClick === "function") action.onClick();
      });
      bar.appendChild(btn);
    });
    bar.hidden = false;
  }

  /* ---------------- 安装 ---------------- */

  function setupInstall() {
    state.standalone =
      (global.matchMedia && global.matchMedia("(display-mode: standalone)").matches) ||
      global.navigator.standalone === true;

    if (state.standalone) global.document.documentElement.setAttribute("data-display-mode", "standalone");
    if (XD.host.inShell() || state.standalone) return;

    global.addEventListener("beforeinstallprompt", function (event) {
      event.preventDefault();
      installPrompt = event;
      state.canInstall = true;
      if (global.localStorage && U.storageGet(DISMISS_KEY) === "1") return;
      showBanner("把云匣装到桌面：独立窗口运行，离线也能打开。", [
        { label: "安装", primary: true, onClick: promptInstall },
        { label: "不再提示", onClick: function () { U.storageSet(DISMISS_KEY, "1"); } }
      ]);
    });

    global.addEventListener("appinstalled", function () {
      installPrompt = null;
      state.canInstall = false;
      state.standalone = true;
      global.document.documentElement.setAttribute("data-display-mode", "standalone");
      showBanner("已装到桌面，之后可以从开始菜单启动云匣。", []);
    });
  }

  function promptInstall() {
    if (!installPrompt) return Promise.resolve("unavailable");
    var pending = installPrompt;
    return pending.prompt().then(function () {
      return pending.userChoice;
    }).then(function (choice) {
      installPrompt = null;
      state.canInstall = false;
      if (choice && choice.outcome === "dismissed") U.storageSet(DISMISS_KEY, "1");
      return choice ? choice.outcome : "unknown";
    }).catch(function () {
      installPrompt = null;
      state.canInstall = false;
      return "error";
    });
  }

  /* ---------------- 注册 ---------------- */

  function register() {
    if (!("serviceWorker" in global.navigator) || !secureEnough()) return;
    state.swSupported = true;
    if (global.location.protocol === "file:") return;

    var hadController = !!global.navigator.serviceWorker.controller;
    global.navigator.serviceWorker.addEventListener("controllerchange", function () {
      if (!hadController) {
        hadController = true;
        return;
      }
      if (reloading) return;
      reloading = true;
      global.location.reload();
    });

    global.setTimeout(function () {
      global.navigator.serviceWorker.register("sw.js", { scope: "./", updateViaCache: "none" })
        .then(function (reg) {
          state.registered = true;
          if (reg.waiting && global.navigator.serviceWorker.controller) markUpdateReady();
          reg.addEventListener("updatefound", function () {
            var installing = reg.installing;
            if (!installing) return;
            installing.addEventListener("statechange", function () {
              if (installing.state === "installed" && global.navigator.serviceWorker.controller) {
                markUpdateReady();
              }
            });
          });
        })
        .catch(function (err) {
          global.console.warn("[pwa] Service Worker 注册失败：", err);
        });
    }, 1200);

    global.document.addEventListener("visibilitychange", function () {
      if (global.document.visibilityState !== "visible") return;
      /* 每次切回标签页都拉一遍 sw.js 也是一跳白烧：5 分钟内只查一次 */
      var now = Date.now();
      if (now - lastSwUpdate < SW_UPDATE_MS) return;
      lastSwUpdate = now;
      global.navigator.serviceWorker.getRegistration().then(function (reg) {
        if (reg) reg.update();
      });
    });
  }

  function applyUpdate() {
    return global.navigator.serviceWorker.getRegistration().then(function (reg) {
      var target = reg && (reg.waiting || reg.installing);
      if (target) target.postMessage({ type: "SKIP_WAITING" });
      global.setTimeout(function () {
        if (!reloading) global.location.reload();
      }, 1800);
    }).catch(function () {
      global.location.reload();
    });
  }

  function markUpdateReady() {
    state.updateReady = true;
    showBanner("新版本已就绪。", [
      { label: "重新载入", primary: true, onClick: applyUpdate },
      { label: "继续用旧版", onClick: function () { state.updateReady = false; } }
    ]);
  }

  /* ---------------- 版本轮询 ---------------- */

  function pageBuildId() {
    var meta = global.document.querySelector('meta[name="build-id"]');
    var id = meta && meta.getAttribute("content");
    /* 本地开发没有注入：dev / __PLACEHOLDER__ 都跳过，避免自刷新风暴 */
    if (!id || id === "dev" || id.indexOf("__") === 0) return null;
    return id;
  }

  /** 当前是否「不适合立刻刷新」：上传进行中 / 对话框 / 预览。返回原因文案，空串表示空闲。 */
  function busyReason() {
    var snapshot = XD.state && typeof XD.state.get === "function" ? XD.state.get() : null;
    if (snapshot && snapshot.uploads) {
      for (var i = 0; i < snapshot.uploads.length; i += 1) {
        var status = snapshot.uploads[i] && snapshot.uploads[i].status;
        if (status === "uploading" || status === "queued" || status === "begin") return "正在上传";
      }
    }
    if (global.document.querySelector(".xui-dialog-backdrop.is-open, .xui-cmdk-backdrop.is-open")) {
      return "有对话框打开";
    }
    if (XD.preview && typeof XD.preview.isOpen === "function" && XD.preview.isOpen()) return "正在预览";
    return "";
  }

  /** 忙的时候只提示、不强制刷新，等空闲再走 3 秒倒计时。 */
  function showDeferred(id, reason) {
    pendingBuild = id;
    state.updateReady = true;
    showBanner("新版本已发布（" + reason + "），完成后再刷新。", [
      { label: "立刻刷新", primary: true, onClick: function () { pendingBuild = null; reloadForBuild(id); } },
      { label: "稍后", onClick: function () { pendingBuild = null; } }
    ]);
  }

  /** 忙完（state 变更且不再忙）→ 接回正常的 3 秒倒计时。 */
  function watchIdle() {
    if (!XD.state || typeof XD.state.subscribe !== "function") return;
    XD.state.subscribe(function () {
      if (!pendingBuild) return;
      if (busyReason()) return;
      var id = pendingBuild;
      pendingBuild = null;
      hideBanner();
      startCountdown(id);
    });
  }

  function cancelCountdown() {
    if (countdown && countdown.timer) global.clearInterval(countdown.timer);
    countdown = null;
  }

  function renderCountdown(seconds) {
    var bar = ensureBanner();
    bar.textContent = "";
    bar.appendChild(U.el("span", "", "新版本已发布，" + seconds + " 秒后自动刷新。"));
    var now = U.el("button", "xui-btn is-sm is-primary", "立刻刷新");
    now.type = "button";
    now.addEventListener("click", function () {
      cancelCountdown();
      hideBanner();
      reloadForBuild(state.buildId);
    });
    var later = U.el("button", "xui-btn is-sm is-ghost", "稍后");
    later.type = "button";
    later.addEventListener("click", function () {
      cancelCountdown();
      hideBanner();
    });
    bar.appendChild(now);
    bar.appendChild(later);
    bar.hidden = false;
  }

  function startCountdown(id) {
    cancelCountdown();
    var left = Math.max(1, Math.round(GRACE_MS / 1000));
    countdown = { id: id, left: left, timer: null };
    renderCountdown(left);
    countdown.timer = global.setInterval(function () {
      left -= 1;
      if (left <= 0) {
        cancelCountdown();
        reloadForBuild(id);
        return;
      }
      renderCountdown(left);
    }, 1000);
  }

  function reloadForBuild(id) {
    /* 正在上传/弹窗/预览时不刷新：倒计时刚好落在上传中途会把分片连接直接掐断 */
    var reason = busyReason();
    if (reason) {
      showDeferred(id, reason);
      return;
    }
    var key = "xdrive:reload-for:" + id;
    var seen = 0;
    try {
      seen = Number(global.sessionStorage.getItem(key) || 0);
    } catch (err) {
      seen = 0;
    }
    if (seen >= 2) {
      showBanner("有新版本，但本页仍是旧缓存，请手动刷新一次。", [
        { label: "刷新", primary: true, onClick: function () { global.location.reload(); } }
      ]);
      return;
    }
    try {
      global.sessionStorage.setItem(key, String(seen + 1));
    } catch (err) {
      /* 隐私模式：退化成不限次数（applyUpdate 里有 1.8s 兜底） */
    }
    state.updateReady = true;
    if (!("serviceWorker" in global.navigator)) {
      global.location.reload();
      return;
    }
    applyUpdate();
  }

  function checkBuild() {
    var current = pageBuildId();
    if (!current) return;
    if (global.document.visibilityState === "hidden") return;   /* 后台标签页别烧流量 */
    XD.api.fetchBuildInfo().then(function (info) {
      var next = info && info.buildId;
      if (!next || next === current) return;
      if (countdown && countdown.id === next) return;
      if (pendingBuild === next) return;
      state.buildId = next;
      var reason = busyReason();
      if (reason) {
        showDeferred(next, reason);
        return;
      }
      startCountdown(next);
    });
  }

  function startBuildWatch() {
    state.buildId = pageBuildId();
    if (!state.buildId) return;
    checkBuild();
    global.setInterval(checkBuild, POLL_MS);
    global.addEventListener("focus", checkBuild);
    global.document.addEventListener("visibilitychange", function () {
      if (global.document.visibilityState === "visible") checkBuild();
    });
  }

  /* ---------------- 启动 ---------------- */

  state.standalone =
    (global.matchMedia && global.matchMedia("(display-mode: standalone)").matches) ||
    global.navigator.standalone === true;

  setupInstall();
  register();
  startBuildWatch();
  watchIdle();

  XD.pwa = Object.freeze({
    state: state,
    install: promptInstall,
    applyUpdate: applyUpdate,
    hideBanner: hideBanner,
    buildId: pageBuildId,
    checkBuild: checkBuild
  });

  global.XDrivePWA = XD.pwa;
})(window);
