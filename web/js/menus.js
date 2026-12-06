/* 右键菜单与对话框：空白处 / 条目 / 回收站、重命名、新建文件夹、属性、
 * 删除确认、同名冲突（替换 / 跳过 / 保留两者）。
 *
 * 菜单与对话框统一用 XUI.ui.menu / XUI.ui.dialog / XUI.ui.confirm，
 * 不自绘、不引外部资源。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var U = XD.util;
  var F = XD.format;

  function toast(message, opts) {
    if (global.XUI && global.XUI.ui) global.XUI.ui.toast(message, opts || {});
  }

  /* ---------------- 输入类对话框 ---------------- */

  /**
   * 通用文本输入对话框。
   * @returns {Promise<string|null>} 取消 → null
   */
  function askName(opts) {
    var o = opts || {};
    return new Promise(function (resolve) {
      var body = U.el("div", "xd-dialog-form");
      if (o.hint) {
        var hint = U.el("p", "xd-dialog-hint", o.hint);
        body.appendChild(hint);
      }
      var label = U.el("label", "xui-field-label", o.label || "名称");
      var wrap = U.el("div", "xui-input-wrap");
      var input = U.el("input", "xui-input");
      input.type = "text";
      input.value = o.value || "";
      input.placeholder = o.placeholder || "";
      input.setAttribute("autocomplete", "off");
      input.setAttribute("spellcheck", "false");
      wrap.appendChild(input);
      body.appendChild(label);
      body.appendChild(wrap);

      var error = U.el("p", "xd-dialog-error");
      error.hidden = true;
      body.appendChild(error);

      var settled = false;
      function finish(value) {
        if (settled) return;
        settled = true;
        resolve(value);
      }

      var handle = global.XUI.ui.dialog({
        title: o.title || "重命名",
        body: body,
        onClose: function () { finish(null); },
        actions: [
          { label: "取消", variant: "ghost", onClick: function () { finish(null); } },
          {
            label: o.confirmLabel || "确定",
            variant: "primary",
            onClick: function () {
              var value = input.value.trim();
              var problem = o.validate ? o.validate(value) : null;
              if (problem) {
                error.textContent = problem;
                error.hidden = false;
                input.focus();
                return false;
              }
              finish(value);
              return true;
            }
          }
        ]
      });

      setTimeout(function () {
        input.focus();
        var dot = input.value.lastIndexOf(".");
        if (!o.selectAll && dot > 0) input.setSelectionRange(0, dot);
        else input.select();
      }, 30);

      input.addEventListener("keydown", function (ev) {
        if (ev.key === "Enter") {
          ev.preventDefault();
          var btns = handle.element.querySelectorAll(".xui-dialog-foot .xui-btn");
          if (btns.length) btns[btns.length - 1].click();
        }
      });
    });
  }

  function validateName(value) {
    if (!value) return "名称不能为空";
    if (value === "." || value === "..") return "不能用 . 或 .. 作为名称";
    if (value.indexOf("/") >= 0) return "名称里不能包含 /";
    if (value.length > 255) return "名称最多 255 个字符";
    return null;
  }

  /** 同名冲突：替换 / 跳过 / 保留两者。 */
  function askConflict(name) {
    return new Promise(function (resolve) {
      var body = U.el("div", "xd-dialog-form");
      body.appendChild(U.el("p", "xd-dialog-text", "当前目录里已经有一个叫「" + name + "」的项目。"));
      body.appendChild(U.el("p", "xd-dialog-hint", "替换会覆盖同名文件；保留两者会自动改名（例如「" +
        U.stripExt(name) + " (1)" + (U.ext(name) ? "." + U.ext(name) : "") + "」）。"));

      var settled = false;
      function finish(value) {
        if (settled) return;
        settled = true;
        resolve(value);
      }

      global.XUI.ui.dialog({
        title: "同名冲突",
        body: body,
        onClose: function () { finish("skip"); },
        actions: [
          { label: "跳过", variant: "ghost", onClick: function () { finish("skip"); } },
          { label: "保留两者", variant: "default", onClick: function () { finish("keep"); } },
          { label: "替换", variant: "primary", onClick: function () { finish("replace"); } }
        ]
      });
    });
  }

  /* v0.4.0 存储设置：只改「存哪儿」（driver/桶/地域/endpoint）。
   * 凭据不在这里：它由 XShell 的凭据档案在启动插件时经 stdin 注入，页面永远看不到值。 */
  function askStorage() {
    return Promise.all([
      XD.api.storage().catch(function () { return {}; }),
      XD.api.storageBuckets().catch(function () { return { buckets: [] }; })
    ]).then(function (res) {
      var cur = res[0] || {};
      var buckets = (res[1] && res[1].buckets) || [];
      var body = U.el("div", "xd-dialog-form");

      var driverSel = U.el("select");
      [["local", "本地磁盘"], ["cos", "云对象存储（COS）"]].forEach(function (o) {
        var opt = U.el("option", null, o[1]);
        opt.value = o[0];
        driverSel.appendChild(opt);
      });
      driverSel.value = cur.driver === "local" ? "local" : "cos";

      var bucketInput = U.el("input");
      bucketInput.type = "text";
      bucketInput.value = cur.bucket || "";
      bucketInput.placeholder = "桶名（如 xiaochengxu-netdisk-1251407851）";

      var bucketSel = U.el("select");
      if (!buckets.length) {
        var none = U.el("option", null, "（没有可选的桶：子账号可能没有列桶权限）");
        none.value = "";
        bucketSel.appendChild(none);
        bucketSel.disabled = true;
      } else {
        buckets.forEach(function (b) {
          var opt = U.el("option", null, b.name + (b.location ? " · " + b.location : ""));
          opt.value = b.name;
          opt.setAttribute("data-loc", b.location || "");
          bucketSel.appendChild(opt);
        });
      }

      var regionInput = U.el("input");
      regionInput.type = "text";
      regionInput.value = cur.region || "";
      regionInput.placeholder = "地域（选桶后自动填）";

      var endpointInput = U.el("input");
      endpointInput.type = "text";
      endpointInput.value = cur.endpoint || "";
      endpointInput.placeholder = "留空 = 按地域自动拼（cos.<region>.myqcloud.com）";

      function syncBucket(name, loc) {
        bucketInput.value = name || bucketInput.value;
        var r = loc || regionInput.value;
        if (!r) return;
        regionInput.value = r;
        endpointInput.value = "https:" + "//cos." + r + ".myqcloud.com";
      }
      bucketSel.addEventListener("change", function () {
        var o = bucketSel.options[bucketSel.selectedIndex];
        syncBucket(bucketSel.value, o && o.getAttribute("data-loc"));
      });
      if (buckets.length && regionInput.value) {
        for (var i = 0; i < bucketSel.options.length; i++) {
          if (bucketSel.options[i].value === bucketInput.value) { bucketSel.selectedIndex = i; break; }
        }
      }

      function field(label, el, hint) {
        var wrap = U.el("div", "xd-dialog-field");
        wrap.appendChild(U.el("label", "xd-dialog-label", label));
        wrap.appendChild(el);
        if (hint) wrap.appendChild(U.el("p", "xd-dialog-hint", hint));
        body.appendChild(wrap);
        return wrap;
      }
      field("存储", driverSel, "本地 = 数据留在本机；COS = 走对象存储（不会迁移已有文件）。");
      if (buckets.length) field("选择桶", bucketSel, "桶来自当前凭据能列出的范围；地域自动带出。");
      field("桶名", bucketInput, "没有可选桶时手填；建议名字 xiaochengxu-netdisk-<APPID>。");
      field("地域", regionInput, "一般是 ap-guangzhou 这类；选桶后自动填。");
      field("Endpoint", endpointInput, "留空则按地域自动拼（cos.<region>.myqcloud.com）。");
      var credHint = { shell: "密钥由 XShell 注入（凭据档案）", config: "密钥来自本机 config.json",
                       cred_target: "密钥来自 Windows 凭据管理器（旧配置）", none: "还没有可用凭据" }[cur.credMode] || "未知";
      body.appendChild(U.el("p", "xd-dialog-hint", "当前凭据来源：" + credHint));

      var settled = false;
      function finish(value) { if (!settled) { settled = true; return value; } }
      global.XUI.ui.dialog({
        title: "存储设置",
        body: body,
        onClose: function () { finish(null); },
        actions: [
          { label: "取消", variant: "ghost", onClick: function () { finish(null); } },
          { label: "恢复本地", variant: "ghost", onClick: function () {
              return XD.api.saveStorage({ driver: "local" }).then(function () { return finish({ local: true }); });
            } },
          { label: "保存并重启插件", variant: "primary", onClick: function () {
              var driver = driverSel.value;
              // 注意：保存成功后要在这里就发起重启。对话框关闭会先触发 onClose -> finish(null)，
              // 把返回给菜单回调的值覆盖掉（2026-12-06 踩过：PUT 成功但重启没跑）。
              return XD.api.saveStorage({
                driver: driver,
                bucket: bucketInput.value.trim(),
                region: regionInput.value.trim(),
                endpoint: endpointInput.value.trim(),
                pathStyle: false
              }).then(function () {
                if (!XD.service || !XD.service.supported()) {
                  toast("已保存，请重启插件生效", { type: "info" });
                  return null;
                }
                toast("已保存；正在重启插件…", { type: "info" });
                return XD.service.stop()
                  .then(function () { return XD.service.start(); })
                  .then(function () { toast("插件已重启，新配置生效", { type: "success" }); })
                  .catch(function (e) {
                    toast("已保存，但重启失败：" + (XD.api.describe ? XD.api.describe(e) : e), { type: "error" });
                  });
              }).catch(function (e) {
                toast("保存失败：" + (XD.api.describe ? XD.api.describe(e) : e), { type: "error" });
              }).then(function () { return finish({ saved: true }); });
            } }
        ]
      });
    });
  }
  /* ---------------- 属性 ---------------- */

  function propertyRows(entry) {
    return [
      ["名称", entry.name || U.basename(entry.path)],
      ["位置", entry.originalDir || U.parent(entry.path || "")],
      ["类型", F.typeName(entry)],
      ["大小", entry.isDir ? "—" : F.sizeDetail(entry.size)],
      ["修改时间", F.dateTime(entry.mtime)],
      ["路径", entry.path || ""]
    ];
  }

  function showProperties(entries) {
    var list = (entries || []).filter(Boolean);
    if (!list.length) return;
    if (list.length > 1) {
      var total = 0;
      var dirs = 0;
      list.forEach(function (item) {
        if (item.isDir) dirs += 1;
        else total += Number(item.size) || 0;
      });
      var body = U.el("div", "xd-props");
      var rows = [
        ["已选择", list.length + " 项"],
        ["文件夹", dirs + " 项"],
        ["文件", list.length - dirs + " 项"],
        ["合计大小", F.sizeDetail(total)]
      ];
      rows.forEach(function (row) {
        body.appendChild(propRow(row[0], row[1]));
      });
      global.XUI.ui.dialog({
        title: "属性",
        body: body,
        actions: [{ label: "关闭", variant: "ghost" }]
      });
      return;
    }

    var entry = list[0];
    var node = U.el("div", "xd-props");
    propertyRows(entry).forEach(function (row) {
      node.appendChild(propRow(row[0], row[1]));
    });
    global.XUI.ui.dialog({
      title: "属性",
      body: node,
      actions: [
        {
          label: "复制路径",
          variant: "ghost",
          onClick: function () {
            copyText(entry.path || "");
            toast("已复制路径", { type: "success" });
          }
        },
        { label: "关闭", variant: "primary" }
      ]
    });
  }

  function propRow(label, value) {
    var row = U.el("div", "xd-prop-row");
    row.appendChild(U.el("span", "xd-prop-label", label));
    var val = U.el("span", "xd-prop-value", String(value == null ? "—" : value));
    row.appendChild(val);
    return row;
  }

  function copyText(text) {
    try {
      if (global.navigator.clipboard && global.navigator.clipboard.writeText) {
        return global.navigator.clipboard.writeText(text).catch(function () {
          return fallbackCopy(text);
        });
      }
    } catch (err) {
      /* 忽略 */
    }
    return Promise.resolve(fallbackCopy(text));
  }

  function fallbackCopy(text) {
    try {
      var area = global.document.createElement("textarea");
      area.value = text;
      area.setAttribute("readonly", "");
      area.style.position = "fixed";
      area.style.top = "-1000px";
      global.document.body.appendChild(area);
      area.select();
      global.document.execCommand("copy");
      global.document.body.removeChild(area);
      return true;
    } catch (err) {
      return false;
    }
  }

  /* ---------------- 菜单 ---------------- */

  function menu(items, x, y, onClose) {
    global.XUI.ui.menu(items, x, y, onClose);
  }

  /** 右上角「⋯」：账户 / 本机缓存 / 关于。生命周期里最容易缺的就是「退出」和「清缓存」。 */
  function moreMenu(x, y) {
    var st = XD.state.get();
    var meta = st.meta || {};
    var shell = XD.host.inShell() ? " · XShell" : "";
    menu([
      { labelOnly: "账户" + (meta.user ? "：" + meta.user : "") },
      { label: "退出登录", danger: true, onClick: function () { XD.app.logout(); } },
      { separator: true },
      { labelOnly: "本机" },
      {
        label: "清空本机缓存",
        icon: "trash",
        onClick: function () { XD.app.clearLocalCache(); }
      },
      { separator: true },
      {
        label: "分享管理…",
        icon: "send",
        onClick: function () { XD.share.manageShares(); }
      },
      XD.localcache && XD.localcache.supported()
        ? {
            label: "本机缓存" + (XD.localcache.available() ? "（已启用）" : "") + "…",
            icon: "layers",
            onClick: function () { XD.localcache.settings(); }
          }
        : null,
      { separator: true },
      {
        label: "存储设置…",
        icon: "server",
        onClick: function () {
          askStorage().then(function (r) {
            if (!r) return;
            if (r.local) { toast("已切回本地存储（重启插件后生效）", { type: "info" }); }
            // 保存/重启已经在对话框里做完了（onClose 会覆盖回调值），这里不再重复动作。
          }).catch(function (e) { toast("保存失败：" + (XD.api && XD.api.describe ? XD.api.describe(e) : e), { type: "error" }); });
        }
      },
      {
        label: "后端服务…",
        icon: "cloud",
        onClick: function () { showBackend(); }
      },
      { label: "关于云匣" + shell, icon: "info", onClick: function () { showAbout(); } }
    ].filter(Boolean), x, y);
  }

  /* ==========================================================================
   * 后端服务（插件形态）
   *
   * 云端静态站没有 /api 代理，前端必须连「本机插件」：
   *   1) 直接打开插件地址 http://127.0.0.1:13002/（插件顺带发前端，同源，最省事）
   *   2) 或在本页把后端地址指到 http://127.0.0.1:13002（需要插件允许跨源，默认不推荐）
   * 地址存 localStorage，`?api=` 优先级更高（调试用）。
   * ========================================================================== */

  function showBackend() {
    var cfg = XD.config || {};
    var current = (cfg.resolveApiBase && cfg.resolveApiBase()) || "/api";
    var src = (cfg.apiBaseSource && cfg.apiBaseSource()) || "default";
    var srcText = src === "query" ? "地址栏参数 ?api="
      : src === "stored" ? "已保存（本机）"
      : "默认：同源 /api";
    var rows = [
      ["当前地址", current],
      ["来源", srcText],
      ["运行环境", XD.host.describe()]
    ];
    var html = '<table class="xd-about">' + rows.map(function (r) {
      return "<tr><th>" + XD.util.escapeHtml(r[0]) + "</th><td>" +
        XD.util.escapeHtml(String(r[1])) + "</td></tr>";
    }).join("") + "</table>" +
      '<p class="xd-about-note">插件由 <b>XShell</b> 托管：在 XShell 里打开本应用，点登录页的「启用插件」即可'
      + '（下载、校验、启动都由壳负责，端口也由壳分配）。下面只是高级用法：手动填写另一个后端地址（例如本地调试的 '
      + '<code>127.0.0.1:8791</code>）。</p>' +
      '<div class="xd-backend-form">' +
      '<input id="xdBackendInput" class="xui-input" type="url" spellcheck="false" ' +
      'placeholder="127.0.0.1:13002" value="' +
      XD.util.escapeHtml(src === "default" ? "" : current.replace(/\/api$/, "")) + '">' +
      '<p id="xdBackendMsg" class="xd-about-note" hidden></p></div>';
    global.XUI.ui.dialog({
      title: "后端服务",
      body: html,
      actions: [
        {
          // 返回 false = 不关对话框，才能看到连接结果
          label: "测试连接", variant: "ghost",
          onClick: function () { testBackend(); return false; }
        },
        {
          label: "恢复默认（同源）", variant: "ghost",
          onClick: function () {
            if (cfg.clearApiBase) cfg.clearApiBase();
            reloadApp("已恢复同源 /api");
          }
        },
        {
          label: "保存并重连", variant: "primary",
          onClick: function () {
            var input = global.document.getElementById("xdBackendInput");
            var value = input ? String(input.value || "").trim() : "";
            if (!value) { backendMsg("请填服务器地址，或点「恢复默认（同源）」"); return; }
            // 接受三种写法：完整 URL、同源前缀 /、以及「host:port」（本机插件最常见）
            var looksOk = /^https?:\/\//i.test(value) || value.charAt(0) === "/" ||
              /^[a-z0-9.\-]+(:\d+)?$/i.test(value);
            if (!looksOk) {
              backendMsg("地址要像 127.0.0.1:13002（本机插件）或以 https 开头的完整网址");
              return;
            }
            var saved = cfg.setApiBase ? cfg.setApiBase(value) : value;
            backendMsg("已保存：" + saved + "（正在重连…）", true);
            reloadApp("后端地址已更新", 1400);
          }
        }
      ]
    });
    // 回车 = 测试连接，少一次移动鼠标
    var box = global.document.getElementById("xdBackendInput");
    if (box) {
      box.addEventListener("keydown", function (e) {
        if (e.key === "Enter") { e.preventDefault(); testBackend(); }
      });
    }
  }

  function backendMsg(text, ok) {
    var el = global.document.getElementById("xdBackendMsg");
    if (!el) return;
    el.textContent = text;
    el.hidden = !text;
    el.classList.toggle("is-ok", !!ok);
  }

  /** 用正在输入框里的地址试一次 healthz（不保存）。 */
  function testBackend() {
    var input = global.document.getElementById("xdBackendInput");
    var raw = input ? String(input.value || "").trim() : "";
    var base = (XD.config.normalizeApiBase ? XD.config.normalizeApiBase(raw) : "/api");
    backendMsg("正在连接 " + base + " …", true);
    global.fetch(base + "/healthz", { cache: "no-store" }).then(function (res) {
      return res.json().then(function (data) {
        if (!res.ok) throw new Error("HTTP " + res.status);
        var driver = data && data.driver === "s3" ? "对象存储（S3）" : "本地磁盘";
        backendMsg("连上了：版本 " + (data.version || "?") + " · 存储 " + driver, true);
      });
    }).catch(function (e) {
      backendMsg("连不上： " + (e && e.message ? e.message : e) +
        "（404 表示这个地址上没有服务；浏览器的 https 页面也不能访问本机 http 端口）");
    });
  }

  function reloadApp(message, delayMs) {
    if (XD.menus && XD.menus.toast) XD.menus.toast(message, { type: "success" });
    global.setTimeout(function () { global.location.reload(); }, delayMs || 350);
  }

  function showAbout() {
    var st = XD.state.get();
    var meta = st.meta || {};
    var cache = XD.cache ? XD.cache.stats() : { dirs: 0, items: 0 };
    // 构建号优先取页面 meta（流水线注入），/api/me 不带它
    var metaTag = global.document.querySelector('meta[name="build-id"]');
    var buildId = (metaTag && metaTag.content) || meta.buildId || "";
    if (buildId === "dev" || buildId === "__BUILD_ID__") buildId = "本地开发（未注入）";
    var rows = [
      ["应用", "云匣 XDrive " + (global.XD && XD.config ? XD.config.APP_VERSION : "")],
      ["运行环境", XD.host.describe()],
      ["存储后端", meta.driver ? (meta.driver === "s3" ? "对象存储（S3）" : "本地磁盘") : "—"],
      ["线上构建", buildId || "（未知）"],
      ["本机目录缓存", cache.dirs + " 个目录 / " + cache.items + " 条目"]
    ];
    var html = '<table class="xd-about">' + rows
      .map(function (r) {
        return "<tr><th>" + XD.util.escapeHtml(r[0]) + "</th><td>" + XD.util.escapeHtml(String(r[1])) + "</td></tr>";
      })
      .join("") + "</table>" +
      '<p class="xd-about-note">文件保存在你自己的服务器上：清空本机缓存、卸载应用都不会删除文件。</p>';
    global.XUI.ui.dialog({
      title: "关于 云匣 XDrive",
      body: html,
      actions: [{ label: "好", variant: "primary" }]
    });
  }

  function backgroundMenu(x, y) {
    var state = XD.state.get();
    var inTrash = state.view === "trash";
    if (inTrash) {
      menu([
        {
          label: "清空回收站",
          icon: "trash",
          danger: true,
          disabled: !state.trash.items.length,
          onClick: function () { XD.app.purgeTrash(null); }
        },
        { separator: true },
        { label: "刷新", icon: "refresh", shortcut: "F5", onClick: function () { XD.app.refresh(); } }
      ], x, y);
      return;
    }
    menu([
      {
        label: "新建文件夹",
        icon: "folderPlus",
        shortcut: "Ctrl+Shift+N",
        onClick: function () { XD.app.newFolder(); }
      },
      { label: "上传文件", icon: "upload", onClick: function () { XD.app.pickUpload(); } },
      {
        label: state.clipboard ? "粘贴（" + state.clipboard.count + " 项）" : "粘贴",
        icon: "paperclip",
        shortcut: "Ctrl+V",
        disabled: !state.clipboard,
        onClick: function () { XD.app.paste(); }
      },
      { separator: true },
      { label: "全选", icon: "check", shortcut: "Ctrl+A", onClick: function () { XD.app.selectAll(); } },
      { label: "刷新", icon: "refresh", shortcut: "F5", onClick: function () { XD.app.refresh(); } },
      { separator: true },
      {
        label: "属性",
        icon: "info",
        onClick: function () {
          var entry = {
            name: U.basename(state.path) || "根目录",
            path: state.path,
            isDir: true,
            mtime: "",
            size: 0,
            kind: "folder"
          };
          showProperties([entry]);
        }
      }
    ], x, y);
  }

  function entryMenu(entries, x, y) {
    var list = entries || [];
    var state = XD.state.get();
    if (!list.length) return;
    var inTrash = state.view === "trash";
    var single = list.length === 1 ? list[0] : null;
    var items = [];

    if (inTrash) {
      items.push({
        label: single ? "恢复" : "恢复所选 " + list.length + " 项",
        icon: "restore",
        onClick: function () { XD.app.restoreTrash(list.map(function (i) { return i.trashPath; })); }
      });
      items.push({
        label: single ? "彻底删除" : "彻底删除所选 " + list.length + " 项",
        icon: "trash",
        danger: true,
        onClick: function () { XD.app.purgeTrash(list.map(function (i) { return i.trashPath; })); }
      });
      items.push({ separator: true });
      items.push({ label: "属性", icon: "info", onClick: function () { showProperties(list); } });
      menu(items, x, y);
      return;
    }

    items.push({
      label: single && single.isDir ? "打开" : single ? "预览" : "打开所选第一项",
      icon: single && single.isDir ? "folder" : "image",
      shortcut: "Enter",
      onClick: function () { XD.app.open(list[0]); }
    });

    items.push({
      label: single ? "下载" : "下载所选 " + list.length + " 项",
      icon: "download",
      onClick: function () { XD.app.downloadSelection(list.map(function (i) { return i.path; })); }
    });

    items.push({
      label: "复制下载链接",
      icon: "globe",
      onClick: function () {
        XD.app.copyDownloadLinks(list.map(function (i) { return i.path; }));
      }
    });

    items.push({
      label: "创建分享链接…",
      icon: "send",
      disabled: !single,
      onClick: function () {
        if (single) XD.share.createShare(single);
      }
    });

    items.push({ separator: true });
    items.push({
      label: single ? "复制" : "复制所选 " + list.length + " 项",
      icon: "copy",
      shortcut: "Ctrl+C",
      onClick: function () {
        XD.app.copyPaths(list.map(function (i) { return i.path; }), "copy");
      }
    });
    items.push({
      label: single ? "剪切" : "剪切所选 " + list.length + " 项",
      icon: "scissors",
      shortcut: "Ctrl+X",
      onClick: function () {
        XD.app.copyPaths(list.map(function (i) { return i.path; }), "cut");
      }
    });
    items.push({
      label: state.clipboard ? "粘贴到此处" : "粘贴",
      icon: "paperclip",
      shortcut: "Ctrl+V",
      disabled: !state.clipboard,
      onClick: function () {
        if (single && single.isDir) XD.app.pasteInto(single.path);
        else XD.app.paste();
      }
    });

    items.push({ separator: true });
    items.push({
      label: "重命名",
      icon: "edit",
      shortcut: "F2",
      disabled: !single,
      onClick: function () { XD.app.rename(single); }
    });
    items.push({
      label: single ? "删除" : "删除所选 " + list.length + " 项",
      icon: "trash",
      shortcut: "Delete",
      danger: true,
      onClick: function () { XD.app.deletePaths(list.map(function (i) { return i.path; })); }
    });

    items.push({ separator: true });
    items.push({ label: "属性", icon: "info", onClick: function () { showProperties(list); } });

    menu(items, x, y);
  }

  /* ---------------- 系统托盘式确认 ---------------- */

  function confirmDelete(list, opts) {
    var o = opts || {};
    var n = list.length;
    var first = list[0];
    var name = n === 1 ? U.basename(first) : n + " 项";
    var message = o.permanent
      ? "「" + name + "」将被永久删除，无法从回收站恢复。"
      : "「" + name + "」将被移到回收站，可以随时恢复。";
    return new Promise(function (resolve) {
      global.XUI.ui.confirm({
        title: o.permanent ? "永久删除" : "删除",
        message: message,
        confirmLabel: o.permanent ? "永久删除" : "移到回收站",
        danger: true
      }).then(resolve, function () { resolve(false); });
    });
  }

  XD.menus = {
    askName: askName,
    askConflict: askConflict,
    askStorage: askStorage,
    validateName: validateName,
    showProperties: showProperties,
    backgroundMenu: backgroundMenu,
    entryMenu: entryMenu,
    moreMenu: moreMenu,
    showAbout: showAbout,
    showBackend: showBackend,
    confirmDelete: confirmDelete,
    copyText: copyText,
    toast: toast
  };
})(window);
