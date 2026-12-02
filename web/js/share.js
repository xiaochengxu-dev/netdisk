/* 分享链接（只读）：创建 / 复制 / 撤销。
 *
 * 契约：docs/API.md §6。
 *  - 创建走 POST /api/share（需要会话），返回公开地址 https://<host>/s/<token>；
 *  - 公开页由**服务端**渲染（/s/<token>/），前端只负责把链接给用户；
 *  - 撤销走 DELETE /api/share?token=…，立刻生效（公开端点 404）。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var U = XD.util;

  var EXPIRY = [
    { label: "1 小时", hours: 1 },
    { label: "1 天", hours: 24 },
    { label: "7 天", hours: 168 },
    { label: "永久", hours: 0 }
  ];

  function esc(text) {
    return U.escapeHtml(String(text == null ? "" : text));
  }

  function toast(message, opts) {
    if (global.XUI && global.XUI.ui) global.XUI.ui.toast(message, opts || {});
  }

  function copyText(text) {
    return XD.menus.copyText(text);
  }

  function fmtExpiry(share) {
    if (!share.expiresAt) return "永久";
    var t = new Date(share.expiresAt).getTime();
    if (!isFinite(t)) return "—";
    if (t <= Date.now()) return "已过期";
    return XD.format.dateTime(share.expiresAt);
  }

  /** 分享创建成功后的结果页：链接 + 复制 + 说明。 */
  function showResult(share) {
    var html =
      '<div class="xd-share-result">' +
      '<p class="xd-share-name">' + esc(share.name || share.path) + "</p>" +
      '<div class="xd-share-url">' +
      '<input id="xdShareUrl" type="text" readonly value="' + esc(share.url) + '">' +
      '<button class="xui-btn is-sm" type="button" id="xdShareCopy">复制</button>' +
      "</div>" +
      '<p class="xd-share-meta">' +
      (share.hasPassword ? "需要密码 · " : "") +
      "有效期：" + esc(fmtExpiry(share)) +
      "</p>" +
      '<p class="xd-share-note">拿到链接的人都能<b>只读</b>访问；撤销后链接立刻失效。文件本身不会被复制。</p>' +
      "</div>";

    var dlg = global.XUI.ui.dialog({
      title: "分享链接已创建",
      body: html,
      actions: [{ label: "完成", variant: "primary" }]
    });

    var input = dlg.element.querySelector("#xdShareUrl");
    var btn = dlg.element.querySelector("#xdShareCopy");
    if (btn) {
      btn.addEventListener("click", function () {
        copyText(share.url).then(function (ok) {
          toast(ok ? "链接已复制" : "复制失败：浏览器不允许访问剪贴板", { type: ok ? "success" : "warn" });
          if (ok) btn.textContent = "已复制";
        });
      });
    }
    if (input) {
      input.addEventListener("focus", function () { input.select(); });
    }
    return dlg;
  }

  /** 创建分享：选有效期 + 可选密码。 */
  function createShare(entry) {
    if (!entry || !entry.path) return;
    var options = EXPIRY.map(function (item, idx) {
      return '<option value="' + item.hours + '"' + (idx === 2 ? " selected" : "") + ">" + item.label + "</option>";
    }).join("");

    var html =
      '<div class="xd-share-form">' +
      '<p class="xd-share-name">' + esc(entry.name || U.basename(entry.path)) + "</p>" +
      '<label class="xd-share-field"><span>有效期</span><select id="xdShareExp">' + options + "</select></label>" +
      '<label class="xd-share-field"><span>访问密码（可选）</span>' +
      '<input id="xdSharePass" type="text" maxlength="64" autocomplete="off" placeholder="留空 = 不需要密码"></label>' +
      '<p class="xd-share-note">分享是<b>只读</b>的：对方能看、能下载，不能改你的文件。</p>' +
      "</div>";

    var busy = false;
    var dlg = global.XUI.ui.dialog({
      title: entry.isDir ? "分享这个文件夹" : "分享这个文件",
      body: html,
      actions: [
        { label: "取消" },
        {
          label: "创建链接",
          variant: "primary",
          onClick: function () {
            if (busy) return false;
            busy = true;
            var expEl = dlg.element.querySelector("#xdShareExp");
            var passEl = dlg.element.querySelector("#xdSharePass");
            var hours = expEl ? Number(expEl.value) : 168;
            var password = passEl ? String(passEl.value || "").trim() : "";
            if (password && (password.length < 4 || password.length > 64)) {
              busy = false;
              toast("密码长度需要 4–64 个字符", { type: "warn" });
              return false;
            }
            API.shareCreate(entry.path, { expiresInHours: hours, password: password || null }).then(function (res) {
              busy = false;
              dlg.close();
              if (res && res.share) showResult(res.share);
              else toast("创建成功，但没有拿到链接", { type: "warn" });
            }).catch(function (err) {
              busy = false;
              API.reportError(err, "创建分享失败");
            });
            return false; // 自己控制关闭时机
          }
        }
      ]
    });
    var passEl = dlg.element.querySelector("#xdSharePass");
    if (passEl) passEl.focus();
  }

  /** 分享管理：列出全部分享，可复制/撤销。 */
  function manageShares() {
    var html =
      '<div class="xd-share-manage">' +
      '<p class="xd-share-loading" id="xdShareLoading">正在读取…</p>' +
      '<div id="xdShareList"></div>' +
      "</div>";
    var dlg = global.XUI.ui.dialog({
      title: "分享管理",
      size: "lg",
      body: html,
      actions: [{ label: "关闭", variant: "primary" }]
    });

    var listEl = dlg.element.querySelector("#xdShareList");
    var loadingEl = dlg.element.querySelector("#xdShareLoading");

    function paint(shares) {
      if (loadingEl) loadingEl.hidden = true;
      if (!listEl) return;
      if (!shares.length) {
        listEl.innerHTML = '<p class="xd-share-empty">还没有分享链接。在文件上右键 →「创建分享链接…」。</p>';
        return;
      }
      listEl.innerHTML = shares
        .map(function (share) {
          var expired = share.expiresAt && new Date(share.expiresAt).getTime() <= Date.now();
          return (
            '<div class="xd-share-row" data-token="' + esc(share.token) + '">' +
            '<div class="xd-share-row-main">' +
            '<div class="xd-share-row-name">' + esc(share.name || share.path) + "</div>" +
            '<div class="xd-share-row-sub">' + esc(share.path) + " · " +
            (share.hasPassword ? "有密码 · " : "") +
            "有效期：" + esc(fmtExpiry(share)) +
            (expired ? ' · <span class="xd-share-expired">已过期</span>' : "") +
            "</div>" +
            "</div>" +
            '<div class="xd-share-row-actions">' +
            '<button class="xui-btn is-sm" type="button" data-act="copy">复制链接</button>' +
            '<button class="xui-btn is-sm" type="button" data-act="expiry">改期</button>' +
            '<button class="xui-btn is-sm" type="button" data-act="password">' +
            (share.hasPassword ? "改密码" : "加密码") +
            "</button>" +
            '<button class="xui-btn is-sm is-danger" type="button" data-act="revoke">撤销</button>' +
            "</div>" +
            "</div>"
          );
        })
        .join("");

      function reload() {
        return API.shareList().then(function (res) { paint((res && res.shares) || []); });
      }

      listEl.addEventListener("click", function (ev) {
        var btn = ev.target;
        while (btn && btn !== listEl && !btn.getAttribute("data-act")) btn = btn.parentNode;
        if (!btn || btn === listEl) return;
        var row = btn;
        while (row && row !== listEl && !row.getAttribute("data-token")) row = row.parentNode;
        if (!row || row === listEl) return;
        var token = row.getAttribute("data-token");
        var act = btn.getAttribute("data-act");
        var share = shares.filter(function (s) { return s.token === token; })[0];
        if (!share) return;

        if (act === "copy") {
          copyText(share.url).then(function (ok) {
            toast(ok ? "链接已复制" : "复制失败", { type: ok ? "success" : "warn" });
          });
          return;
        }

        if (act === "expiry") {
          var opts = EXPIRY.map(function (item) {
            return '<option value="' + item.hours + '">' + item.label + "</option>";
          }).join("");
          var el = global.XUI.ui.dialog({
            title: "修改有效期",
            body: '<div class="xd-share-form"><p class="xd-share-name">' + esc(share.name || share.path) +
              '</p><label class="xd-share-field"><span>新的有效期</span><select id="xdShareExp2">' + opts +
              '</select></label><p class="xd-share-note">当前：' + esc(fmtExpiry(share)) +
              "。改成更长时间会立刻生效；缩短到已过期也会立刻失效。</p></div>",
            actions: [
              { label: "取消" },
              {
                label: "保存",
                variant: "primary",
                onClick: function () {
                  var sel = el.element.querySelector("#xdShareExp2");
                  var hours = sel ? Number(sel.value) : 168;
                  API.shareUpdate(token, { expiresInHours: hours }).then(function () {
                    toast("有效期已更新", { type: "success" });
                    el.close();
                    return reload();
                  }).catch(function (err) { API.reportError(err, "修改失败"); });
                  return false;
                }
              }
            ]
          });
          return;
        }

        if (act === "password") {
          var dlg = global.XUI.ui.dialog({
            title: share.hasPassword ? "修改访问密码" : "添加访问密码",
            body: '<div class="xd-share-form"><p class="xd-share-name">' + esc(share.name || share.path) +
              '</p><label class="xd-share-field"><span>新密码（4–64 个字符）</span>' +
              '<input id="xdSharePass2" type="text" maxlength="64" autocomplete="off" placeholder="留空则清除密码"></label>' +
              '<p class="xd-share-note">改密码后，已经解锁过的人仍可继续访问到解锁 Cookie 过期（≤1 小时）。' +
              "要立刻踢掉所有人，请撤销后重建。</p></div>",
            actions: [
              { label: "取消" },
              {
                label: "保存",
                variant: "primary",
                onClick: function () {
                  var input = dlg.element.querySelector("#xdSharePass2");
                  var value = input ? String(input.value || "").trim() : "";
                  if (value && (value.length < 4 || value.length > 64)) {
                    toast("密码长度需要 4–64 个字符", { type: "warn" });
                    return false;
                  }
                  API.shareUpdate(token, { password: value }).then(function () {
                    toast(value ? "密码已更新" : "密码已清除", { type: "success" });
                    dlg.close();
                    return reload();
                  }).catch(function (err) { API.reportError(err, "修改失败"); });
                  return false;
                }
              }
            ]
          });
          var passEl = dlg.element.querySelector("#xdSharePass2");
          if (passEl) passEl.focus();
          return;
        }

        if (act === "revoke") {
          global.XUI.ui
            .confirm({ title: "撤销分享", message: "撤销后这个链接立刻失效，已发出去的也打不开。", danger: true })
            .then(function (yes) {
              if (!yes) return;
              API.shareRevoke(token).then(function () {
                toast("已撤销", { type: "success" });
                return reload();
              }).catch(function (err) { API.reportError(err, "撤销失败"); });
            });
        }
      });
    }

    API.shareList().then(function (res) {
      paint((res && res.shares) || []);
    }).catch(function (err) {
      if (loadingEl) {
        loadingEl.hidden = false;
        loadingEl.textContent = "读取失败：" + API.describe(err);
      }
    });
  }

  XD.share = {
    createShare: createShare,
    manageShares: manageShares
  };
})(window);
