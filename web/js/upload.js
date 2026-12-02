/* 分片上传队列：8 MiB/片、3 文件并发、每个文件 begin → part… → finish。
 *
 * 断点续传：begin 返回的 received 或 part 的 409 都当作「从这里接着传」，
 * offset 永远等于服务端已收字节数（docs/API.md §4）。
 * 名字冲突：EEXIST → 询问「替换 / 跳过 / 保留两者」。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var CFG = XD.config;
  var U = XD.util;
  var F = XD.format;
  var API = XD.api;

  var running = 0;
  var panelBound = false;

  /* ==========================================================================
   * 1. 分片数学（自检台断言这里）
   * ========================================================================== */

  function chunkCount(size) {
    var n = Number(size) || 0;
    if (n <= 0) return 0;
    return Math.ceil(n / CFG.CHUNK_SIZE);
  }

  function offsets(size) {
    var n = chunkCount(size);
    var out = [];
    for (var i = 0; i < n; i += 1) out.push(i * CFG.CHUNK_SIZE);
    return out;
  }

  function partLength(size, index) {
    var n = Number(size) || 0;
    var start = index * CFG.CHUNK_SIZE;
    if (start >= n) return 0;
    return Math.min(CFG.CHUNK_SIZE, n - start);
  }

  /** 下一次该从哪继续：服务端已收多少就从多少开始（offset 必须严格相等）。 */
  function resumeOffset(received, size) {
    var n = Math.min(Number(received) || 0, Number(size) || 0);
    return Math.max(0, n);
  }

  /* ==========================================================================
   * 2. 任务生命周期
   * ========================================================================== */

  function nowIso(ms) {
    var d = new Date(Number(ms) || Date.now());
    return d.toISOString().replace(/\.\d{3}Z$/, "Z");
  }

  function createTask(item, destDir) {
    var target = U.join(destDir || "/", item.relPath || item.name);
    return {
      id: U.uid("up"),
      name: item.name || U.basename(target),
      relPath: item.relPath || item.name,
      destDir: U.normalizePath(destDir || "/", true),
      target: target,
      size: Number(item.size != null ? item.size : item.file && item.file.size) || 0,
      loaded: 0,
      status: "queued",          // queued | begin | uploading | done | error | skipped | canceled
      error: "",
      uploadId: null,
      offset: 0,
      speed: 0,
      attempts: 0,
      file: item.file || null,
      startedAt: 0,
      finishedAt: 0,
      lastLoaded: 0,
      lastTick: 0
    };
  }

  function setTask(task, patch) {
    XD.state.patchUpload(task.id, patch);
    for (var key in patch) {
      if (Object.prototype.hasOwnProperty.call(patch, key)) task[key] = patch[key];
    }
  }

  /* ---------------- 目录准备 ---------------- */

  function dirsOfPlan(plan) {
    var map = Object.create(null);
    plan.forEach(function (item) {
      var dir = U.parent(U.join("/", item.relPath || item.name));
      var segs = U.split(dir);
      var acc = "";
      for (var i = 0; i < segs.length; i += 1) {
        acc += "/" + segs[i];
        map[acc + "/"] = true;
      }
    });
    return Object.keys(map).sort(function (a, b) {
      return U.split(a).length - U.split(b).length;
    });
  }

  function ensureDirs(destDir, plan) {
    var dirs = dirsOfPlan(plan);
    var chain = Promise.resolve();
    dirs.forEach(function (dir) {
      chain = chain.then(function () {
        var full = U.join(destDir || "/", dir.replace(/^\//, ""));
        if (full === "/") return null;
        return API.mkdir(full).catch(function (err) {
          if (err && err.code === "EEXIST") return null;
          throw err;
        });
      });
    });
    return chain;
  }

  /* ---------------- 冲突处理 ---------------- */

  function takenNamesIn(dir) {
    var state = XD.state.get();
    if (dir === state.path) {
      return state.entries.map(function (entry) { return entry.name; });
    }
    return API.list(dir).then(function (res) {
      return ((res && res.entries) || []).map(function (entry) { return entry.name; });
    }).catch(function () {
      return [];
    });
  }

  /** 返回 { action: "replace"|"skip"|"keep", name } 或 null（用户关了对话框）。 */
  function resolveConflict(task) {
    var dir = U.parent(task.target);
    return XD.menus.askConflict(task.name).then(function (choice) {
      if (choice === "keep") {
        return Promise.resolve(takenNamesIn(dir)).then(function (names) {
          var nextName = U.uniqueName(task.name, names, false);
          var nextTarget = U.join(dir, nextName);
          setTask(task, { name: nextName, target: nextTarget });
          return { action: "keep", name: nextName };
        });
      }
      if (choice === "replace") return { action: "replace", name: task.name };
      return { action: "skip", name: task.name };
    });
  }

  /* ---------------- 单片上传（带 409 续传与重试） ---------------- */

  function uploadOnePart(task) {
    var offset = task.offset;
    var chunk = task.file.slice(offset, offset + CFG.CHUNK_SIZE);
    return API.uploadPart(task.uploadId, offset, chunk).then(function (res) {
      var received = res && res.received != null ? Number(res.received) : offset + chunk.size;
      XD.state.patchUpload(task.id, { loaded: received, offset: received });
      task.loaded = received;
      task.offset = received;
      return received;
    }, function (err) {
      if (err && err.code === "EEXIST") {
        /* 服务端已收到的字节数比本地认为的多，从实际位置续传 */
        return API.uploadStatus(task.uploadId).then(function (status) {
          var received = resumeOffset(status && status.received, task.size);
          task.offset = received;
          XD.state.patchUpload(task.id, { loaded: received, offset: received });
          return received;
        });
      }
      throw err;
    });
  }

  function pumpFile(task) {
    if (task.status === "canceled") return Promise.resolve("canceled");
    if (task.offset >= task.size && task.size > 0) return startFinish(task);
    if (task.size === 0) return startFinish(task);

    task.lastTick = Date.now();
    return uploadOnePart(task).then(function (received) {
      var delta = Math.max(0, received - task.lastLoaded);
      var dt = Math.max(1, Date.now() - task.lastTick) / 1000;
      task.speed = task.speed ? task.speed * 0.6 + (delta / dt) * 0.4 : delta / dt;
      task.lastLoaded = received;
      task.lastTick = Date.now();
      XD.state.patchUpload(task.id, { speed: task.speed, loaded: received, offset: received });
      if (task.status === "canceled") return "canceled";
      return pumpFile(task);
    });
  }

  function startFinish(task) {
    setTask(task, { status: "uploading" });
    return API.uploadFinish(task.uploadId).then(function (res) {
      setTask(task, {
        status: "done",
        loaded: task.size,
        speed: 0,
        finishedAt: Date.now(),
        entry: res && res.entry
      });
      return "done";
    });
  }

  function retryable(err) {
    if (!err) return true;
    return err.code !== "EINVAL" && err.code !== "ELIMIT" && err.code !== "EFORBIDDEN" && err.code !== "ENOTFOUND";
  }

  function beginUpload(task) {
    setTask(task, { status: "begin", error: "" });
    var payload = {
      path: U.parent(task.target),
      name: task.name,
      size: task.size,
      mtime: nowIso(task.file && task.file.lastModified)
    };
    if (task.overwrite) payload.overwrite = true;

    return API.uploadBegin(payload).then(function (res) {
      var received = resumeOffset(res && res.received, task.size);
      setTask(task, {
        uploadId: res && res.uploadId,
        offset: received,
        loaded: received,
        lastLoaded: received,
        lastTick: Date.now(),
        status: "uploading",
        startedAt: Date.now()
      });
      task.uploadId = res && res.uploadId;
      task.offset = received;
      task.loaded = received;
      return pumpFile(task);
    }).catch(function (err) {
      if (err && err.code === "EEXIST") {
        return resolveConflict(task).then(function (choice) {
          if (!choice || choice.action === "skip") {
            setTask(task, { status: "skipped", error: "同名文件已存在，已跳过" });
            return "skipped";
          }
          task.overwrite = choice.action === "replace";
          return beginUpload(task);
        });
      }
      throw err;
    });
  }

  function runTask(task) {
    if (task.status === "canceled") return Promise.resolve("canceled");
    return beginUpload(task).then(function (result) {
      return result;
    }).catch(function (err) {
      if (err && err.name === "AbortError") {
        setTask(task, { status: "canceled", error: "" });
        return "canceled";
      }
      if (task.attempts < 3 && retryable(err)) {
        task.attempts += 1;
        setTask(task, { status: "queued", error: API.describe(err) });
        return wait(task.attempts * 700).then(function () { return runTask(task); });
      }
      setTask(task, { status: "error", error: API.describe(err), speed: 0 });
      return "error";
    });
  }

  function wait(ms) {
    return new Promise(function (resolve) { global.setTimeout(resolve, ms); });
  }

  /* ---------------- 调度 ---------------- */

  function nextQueued() {
    var tasks = XD.state.get().uploads;
    for (var i = tasks.length - 1; i >= 0; i -= 1) {
      if (tasks[i].status === "queued") return tasks[i];
    }
    return null;
  }

  function pump() {
    while (running < CFG.UPLOAD_CONCURRENCY) {
      var task = nextQueued();
      if (!task) break;
      running += 1;
      setTask(task, { status: "begin" });
      /* 让出一次事件循环，避免并发任务在同一帧里扎堆发请求 */
      global.setTimeout(function (t) {
        runTask(t).then(function () {
          running = Math.max(0, running - 1);
          bumpTransfer();
          pump();
          maybeRefresh(t);
        });
      }, 0, task);
    }
    bumpTransfer();
  }

  function maybeRefresh(task) {
    if (!task) return;
    var state = XD.state.get();
    var targetDir = U.parent(task.target);
    if (task.status === "done" && targetDir === state.path) {
      XD.app.refreshQuiet();
    }
  }

  /* ---------------- 速度聚合 ---------------- */

  function bumpTransfer() {
    var summary = XD.state.uploadsSummary();
    XD.state.setTransfer({
      active: summary.active,
      speed: summary.speed,
      eta: summary.speed > 0 ? Math.max(0, (summary.total - summary.loaded) / summary.speed) : 0
    });
    /* 面板可见时才持续重绘，避免后台任务把 DOM 打满 */
    renderPanel();
  }

  /* ---------------- 对外：入队 / 取消 / 重试 ---------------- */

  function enqueue(plan, destDir) {
    if (!plan || !plan.length) return Promise.resolve([]);
    var tasks = plan.map(function (item) { return createTask(item, destDir); });
    XD.state.addUploads(tasks);
    showPanel(true);

    var dirs = dirsOfPlan(plan);
    return ensureDirs(destDir, plan).then(function () {
      tasks.forEach(function (task) {
        task.status = "queued";
        XD.state.patchUpload(task.id, { status: "queued" });
      });
      pump();
      return tasks;
    }).catch(function (err) {
      tasks.forEach(function (task) {
        setTask(task, { status: "error", error: "无法创建目录：" + API.describe(err) });
      });
      API.reportError(err, "上传前创建目录失败");
      return tasks;
    }).then(function (list) {
      void dirs;
      return list;
    });
  }

  function cancel(id) {
    var task = null;
    XD.state.get().uploads.forEach(function (item) {
      if (item.id === id) task = item;
    });
    if (!task) return;
    if (task.status === "done" || task.status === "skipped") return;
    setTask(task, { status: "canceled", speed: 0 });
    if (task.uploadId) {
      API.uploadCancel(task.uploadId).catch(function () { /* 清理失败不打扰用户 */ });
    }
    bumpTransfer();
  }

  function retry(id) {
    var task = null;
    XD.state.get().uploads.forEach(function (item) {
      if (item.id === id) task = item;
    });
    if (!task) return;
    setTask(task, {
      status: "queued",
      error: "",
      attempts: 0,
      uploadId: null,
      offset: 0,
      loaded: 0,
      lastLoaded: 0,
      speed: 0
    });
    pump();
  }

  function retryFailed() {
    XD.state.get().uploads.forEach(function (task) {
      if (task.status === "error") retry(task.id);
    });
  }

  function clearFinished() {
    var keep = XD.state.get().uploads.filter(function (task) {
      return task.status !== "done" && task.status !== "skipped" && task.status !== "canceled";
    });
    XD.state.set({ uploads: keep }, "uploads");
    bumpTransfer();
  }

  function showPanel(visible) {
    var panel = U.byId("uploadPanel");
    if (!panel) return;
    panel.hidden = !visible;
    if (visible) renderPanel();
  }

  function togglePanel() {
    var panel = U.byId("uploadPanel");
    if (!panel) return;
    showPanel(panel.hidden);
  }

  /* ---------------- 面板渲染 ---------------- */

  /** 一行的第二行提示：大小 / 已传 / 速度 / 剩余时间。 */
  function detailText(task) {
    if (task.status === "uploading") {
      var bits = [F.size(task.loaded) + " / " + F.size(task.size)];
      if (task.speed > 0) {
        bits.push(F.speed(task.speed));
        var eta = (task.size - task.loaded) / task.speed;
        if (eta > 0 && eta < 86400) bits.push("剩余 " + F.duration(eta));
      }
      bits.push(F.progress(task.loaded, task.size) + "%");
      return bits.join(" · ");
    }
    if (task.status === "done") return "已完成 · " + F.size(task.size);
    if (task.status === "error") return task.error || "失败";
    if (task.status === "skipped") return "已跳过 · 同名文件已存在";
    if (task.status === "canceled") return "已取消 · " + F.size(task.size);
    if (task.status === "queued") return "排队中 · " + F.size(task.size);
    return "准备中 · " + F.size(task.size);
  }

  function itemHtml(task) {
    var pct = F.progress(task.loaded, task.size);
    var cls = "xd-upload-item";
    if (task.status === "error") cls += " is-error";
    if (task.status === "done") cls += " is-done";
    var actions = "";
    if (task.status === "uploading" || task.status === "queued" || task.status === "begin") {
      actions = '<button class="xui-icon-btn is-sm" type="button" data-act="cancel" data-id="' +
        U.escapeAttr(task.id) + '" title="取消" aria-label="取消上传">' + U.icon("close", 14) + "</button>";
    } else if (task.status === "error" || task.status === "skipped" || task.status === "canceled") {
      actions = '<button class="xui-icon-btn is-sm" type="button" data-act="retry" data-id="' +
        U.escapeAttr(task.id) + '" title="重试" aria-label="重试">' + U.icon("refresh", 14) + "</button>";
    } else {
      actions = '<span class="xd-ico is-folder">' + U.icon("check", 14) + "</span>";
    }

    return '<div class="' + cls + '" data-id="' + U.escapeAttr(task.id) + '">' +
      '<div class="xd-upload-name">' +
      '<span class="xd-ico">' + U.icon("upload", 14) + "</span>" +
      '<span class="xd-trunc" title="' + U.escapeAttr(task.target) + '">' + U.escapeHtml(task.name) + "</span>" +
      "</div>" +
      '<div class="xd-upload-actions">' + actions + "</div>" +
      '<div class="xd-upload-meta">' + U.escapeHtml(detailText(task)) + "</div>" +
      '<div class="xui-progress' + (task.status === "error" ? " is-danger" : task.status === "done" ? " is-success" : "") +
      '" role="progressbar" aria-valuenow="' + pct + '" aria-valuemin="0" aria-valuemax="100">' +
      '<div class="xui-progress-fill" style="width:' + pct + '%"></div></div>' +
      "</div>";
  }

  function renderPanel() {
    var panel = U.byId("uploadPanel");
    if (!panel || panel.hidden) return;
    var list = U.byId("uploadList");
    var summaryEl = U.byId("uploadSummary");
    if (!list) return;
    var state = XD.state.get();
    var tasks = state.uploads;
    var summary = XD.state.uploadsSummary();

    if (summaryEl) {
      var parts = [];
      if (summary.active) parts.push(summary.active + " 个进行中");
      if (summary.done) parts.push(summary.done + " 个完成");
      if (summary.failed) parts.push(summary.failed + " 个失败");
      if (summary.speed > 0) parts.push(F.speed(summary.speed));
      summaryEl.textContent = parts.length ? parts.join(" · ") : "空闲";
    }

    if (!tasks.length) {
      list.innerHTML = '<p class="xd-upload-empty">还没有上传任务。把文件或文件夹拖进窗口即可。</p>';
      return;
    }
    list.innerHTML = tasks.map(itemHtml).join("");
  }

  function bindPanel() {
    if (panelBound) return;
    panelBound = true;

    var list = U.byId("uploadList");
    if (list) {
      list.addEventListener("click", function (ev) {
        var btn = ev.target.closest ? ev.target.closest("[data-act]") : null;
        if (!btn) return;
        var act = btn.getAttribute("data-act");
        var id = btn.getAttribute("data-id");
        if (act === "cancel") cancel(id);
        else if (act === "retry") retry(id);
      });
    }

    var closeBtn = U.byId("uploadClose");
    if (closeBtn) closeBtn.addEventListener("click", function () { showPanel(false); });
    var retryBtn = U.byId("uploadRetryFailed");
    if (retryBtn) retryBtn.addEventListener("click", retryFailed);
    var clearBtn = U.byId("uploadClearDone");
    if (clearBtn) clearBtn.addEventListener("click", clearFinished);
    var navBtn = U.byId("navUploads");
    if (navBtn) navBtn.addEventListener("click", togglePanel);

    /* 速度与进度只在面板打开时刷新，降低空闲开销 */
    global.setInterval(function () {
      var panel = U.byId("uploadPanel");
      if (!panel || panel.hidden) return;
      if (!XD.state.get().uploads.length) return;
      var summary = XD.state.uploadsSummary();
      XD.state.setTransfer({ active: summary.active, speed: summary.speed });
      renderPanel();
    }, 500);
  }

  /* ---------------- 本地文件选择框 ---------------- */

  function pick() {
    var input = global.document.createElement("input");
    input.type = "file";
    input.multiple = true;
    input.style.position = "fixed";
    input.style.left = "-10000px";
    global.document.body.appendChild(input);
    input.addEventListener("change", function () {
      var files = input.files;
      var plan = [];
      for (var i = 0; i < (files ? files.length : 0); i += 1) {
        var file = files[i];
        plan.push({ file: file, relPath: file.name, name: file.name, size: file.size });
      }
      if (plan.length) enqueue(plan, XD.state.get().path);
      if (input.parentNode) input.parentNode.removeChild(input);
    });
    input.click();
  }

  function init() {
    bindPanel();
    XD.state.subscribe(function (state, reason) {
      if (reason === "uploads" || reason === "transfer") {
        var navMeta = U.byId("navCountUploads");
        if (navMeta) {
          var summary = XD.state.uploadsSummary();
          navMeta.textContent = summary.count ? String(summary.count) : "";
        }
      }
    });
  }

  XD.upload = {
    init: init,
    enqueue: enqueue,
    cancel: cancel,
    retry: retry,
    retryFailed: retryFailed,
    clearFinished: clearFinished,
    pick: pick,
    showPanel: showPanel,
    togglePanel: togglePanel,
    renderPanel: renderPanel,
    math: {
      chunkCount: chunkCount,
      offsets: offsets,
      partLength: partLength,
      resumeOffset: resumeOffset
    }
  };
})(window);
