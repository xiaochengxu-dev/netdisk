/* XShell 能力探测与调用封装（参考 music-player 的 js/host.js）。
 *
 *   window.XSHELL（或旧名 window.__XSHELL__）.call(cap, args) 存在 → 壳内运行
 *   不存在 → 浏览器：能用标准 API 的自己实现（File System Access），其余显式降级
 *
 * 三条规则：
 *   1. 能力可探测：一切以 has(name) 判断，不按版本号猜；
 *   2. 无旁路：落盘只认 grant_id，页面拿不到绝对路径；
 *   3. 失败要响：不支持就抛 code=EUNSUPPORTED，让调用方降级。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});

  var CAPS = [
    { name: "net.download", label: "下载到本机", since: "0.3" },
    { name: "fs.dir.request", label: "申请保存目录", since: "0.2" },
    { name: "svc.list", label: "插件状态", since: "0.5" },
    { name: "svc.install", label: "安装插件", since: "0.5" },
    { name: "svc.start", label: "启动插件", since: "0.5" },
    { name: "svc.stop", label: "停止插件", since: "0.5" }
  ];

  /** 权限被拒时统一指路：壳面板 → 应用 → 权限与目录（比单说 EPERM 有用）。 */
  function permHint(cap) {
    return "请在 XShell 面板 → 云匣 XDrive → 权限与目录里允许「" + (cap || "所需权限") + "」";
  }

  function shellBridge() {
    return global.XSHELL || global.__XSHELL__ || null;
  }

  var shell = shellBridge();

  var state = {
    kind: shell ? "xshell" : (global.location.protocol === "file:" ? "file" : "browser"),
    shellVersion: shell && shell.version ? shell.version : null,
    bridgeVersion: null,
    caps: [],
    granted: [],
    info: null,
    error: null,
    downloadDir: null
  };

  var capIndex = Object.create(null);

  function makeError(code, message) {
    var err = new Error(message || code);
    err.code = code;
    return err;
  }

  function unsupported(message) {
    return makeError("EUNSUPPORTED", message || "当前宿主不支持这个能力（不在 XShell 中）");
  }

  function normalizeError(raw) {
    if (raw && raw.code) return makeError(raw.code, raw.message || raw.code);
    return makeError("EIO", raw && raw.message ? raw.message : String(raw));
  }

  function call(cap, args) {
    var bridge = shellBridge();
    if (!bridge || typeof bridge.call !== "function") {
      return Promise.reject(unsupported("当前宿主没有能力桥（不在 XShell 中）"));
    }
    return Promise.resolve(bridge.call(cap, args || {})).catch(function (raw) {
      throw normalizeError(raw);
    });
  }

  function setCaps(list) {
    capIndex = Object.create(null);
    state.caps = Array.isArray(list) ? list : [];
    state.caps.forEach(function (cap) {
      if (cap && cap.name) capIndex[cap.name] = { name: cap.name, since: cap.since || "" };
    });
  }

  function has(name) {
    return !!capIndex[name];
  }

  function hasPerm(name) {
    return state.granted.indexOf(name) !== -1;
  }

  function inShell() {
    return state.kind === "xshell";
  }

  function capabilities() {
    return CAPS.map(function (cap) {
      return { name: cap.name, label: cap.label, since: cap.since, available: has(cap.name) };
    });
  }

  /* ---------------- 下载目录 ---------------- */

  function pickGrantFromInfo() {
    var dirs = (state.info && state.info.dirs) || [];
    for (var i = 0; i < dirs.length; i += 1) {
      if (dirs[i] && (dirs[i].source === "own" || dirs[i].mode === "rw")) return dirs[i].grant_id;
    }
    return null;
  }

  function ensureDownloadDir() {
    if (state.downloadDir) return Promise.resolve(state.downloadDir);
    if (!has("fs.dir.request")) {
      var fromInfo = pickGrantFromInfo();
      if (fromInfo) {
        state.downloadDir = fromInfo;
        return Promise.resolve(fromInfo);
      }
      return Promise.reject(unsupported(permHint("申请保存目录")));
    }
    /* 壳的契约（docs/xshell-v0.2-能力契约.md §5.3）：`fs.dir.request` 要的是 **slug**，
     * 壳据此在 `<DataRoot>/shared/<slug>/` 下建目录再授权；传 `label` 会被判 EINVAL
     * （「缺少 slug」）。slug 只允许小写字母/数字/连字符。 */
    return call("fs.dir.request", { slug: "xdrive-download", mode: "rw" }).then(function (res) {
      var id = res && (res.grant_id || res.dir || res.id);
      if (!id) throw unsupported("没有拿到保存目录");
      state.downloadDir = id;
      return id;
    });
  }

  /**
   * 批量/单个下载交给壳（页面里的 a[download] 在壳内会被拦截）。
   * @param {{url:string, filename:string}} opts
   */
  function download(opts) {
    var o = opts || {};
    if (!inShell()) {
      return Promise.reject(unsupported("不在 XShell 中，应该走页面下载"));
    }
    if (!has("net.download")) {
      return Promise.reject(unsupported("XShell 版本太旧：需要 v0.3 的 net.download"));
    }
    return ensureDownloadDir().then(function (dir) {
      return call("net.download", {
        url: o.url,
        dir: dir,
        rel: o.filename || "xdrive-download",
        resume: true,
        threads: 4,
        overwrite: "replace"
      });
    }).then(function (res) {
      return { ok: true, rel: res && res.rel, size: res && res.size };
    }).catch(function (err) {
      if (err && err.code === "EPERM") {
        throw makeError("EPERM", permHint("下载到本机"));
      }
      throw err;
    });
  }

  /* ---------------- 事件 / 通知 ---------------- */

  /** 订阅壳推来的事件：壳调用 window.__XSHELL_EV__(topic, data)。 */
  function onEvent(handler) {
    var previous = global.__XSHELL_EV__;
    global.__XSHELL_EV__ = function (topic, data) {
      try {
        if (typeof previous === "function") previous(topic, data);
      } catch (err) {
        /* 前一个订阅者出错不影响后来者 */
      }
      try {
        handler(topic, data);
      } catch (err) {
        global.console.error("[host] 事件处理失败：", err);
      }
    };
    return function unsubscribe() {
      global.__XSHELL_EV__ = previous;
    };
  }


  function describe() {
    if (state.kind === "xshell") {
      return "XShell " + (state.shellVersion || "（版本未知）");
    }
    if (state.kind === "file") return "本地文件（file://）";
    return "浏览器";
  }

  function publish() {
    try {
      global.dispatchEvent(new global.CustomEvent("xdrive:host", { detail: state }));
    } catch (err) {
      /* 忽略 */
    }
  }

  var ready = (function bootstrap() {
    var bridge = shellBridge();
    if (!bridge) {
      publish();
      return Promise.resolve(state);
    }
    state.kind = "xshell";
    return call("sys.info", {}).then(function (info) {
      state.info = info;
      state.shellVersion = info.shell_version || info.version || state.shellVersion;
      state.bridgeVersion = info.bridge_version || null;
      setCaps(info.caps || []);
      state.granted = Array.isArray(info.granted_perms) ? info.granted_perms.slice() : [];
      publish();
      return state;
    }).catch(function (err) {
      state.error = { code: err.code, message: err.message };
      publish();
      return state;
    });
  })();

  XD.host = {
    CAPS: CAPS,
    state: state,
    ready: ready,
    call: call,
    has: has,
    hasPerm: hasPerm,
    inShell: inShell,
    capabilities: capabilities,
    describe: describe,
    download: download,
    ensureDownloadDir: ensureDownloadDir,
    permHint: permHint,
    onEvent: onEvent
  };
})(window);
