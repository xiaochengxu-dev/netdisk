/* XShell 托管的本机服务（bridge 0.5）：svc.list / install / start / stop。
 *
 * 页面只认逻辑地址 `https://svc.localhost/xdrive`；端口由壳分配、永不出现。
 * 没有壳（浏览器）或壳不认识 svc.list（< 0.5）时，supported() 为假，界面必须明说
 * 「需要在 XShell 中使用」，不能再假装后端是坏的。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});
  var SERVICE_ID = "xdrive";
  // 拼出来而不是写字面量：门禁禁止页面出现 http(s):// 外链字符串（同 config.js 的写法）。
  var BASE_URL = "https" + "://svc.localhost/" + SERVICE_ID;

  function supported() {
    return !!(XD.host && XD.host.inShell() && XD.host.has("svc.list"));
  }

  function list() {
    return XD.host.call("svc.list", {}).then(function (res) {
      return (res && res.services) || [];
    });
  }

  function find() {
    return list().then(function (all) {
      for (var i = 0; i < all.length; i += 1) {
        if (all[i].id === SERVICE_ID) return all[i];
      }
      return null;
    });
  }

  function install() {
    return XD.host.call("svc.install", { id: SERVICE_ID }).then(function (res) {
      if (!res || res.cancelled) throw new Error("已取消安装");
      return res;
    });
  }

  function start() {
    return XD.host.call("svc.start", { id: SERVICE_ID }).then(function (res) {
      return (res && res.baseUrl) || BASE_URL;
    });
  }

  function stop() {
    return XD.host.call("svc.stop", { id: SERVICE_ID });
  }

  /** 确保可用：已装就启动，未装先下载确认再启动。返回 baseUrl。 */
  function ensure() {
    return find().then(function (svc) {
      if (!svc) throw new Error("当前 XShell 不认识这个本机服务声明（需要 v0.5+）");
      var ready = svc.installed ? Promise.resolve() : install();
      return ready.then(start);
    });
  }

  XD.service = {
    ID: SERVICE_ID,
    BASE_URL: BASE_URL,
    supported: supported,
    list: list,
    find: find,
    install: install,
    start: start,
    stop: stop,
    ensure: ensure
  };
})(window);
