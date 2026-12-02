/* 目录切换：加载态 + 渐入淡出 + 误点击防护。
 *
 * 为什么需要：网盘目录切换通常在几十毫秒内完成，双击文件夹的第三下（或手快的第二下）
 * 很容易落在**刚换上来**的新内容上（比如「..」行下面第一个文件夹），误开/误选。
 *
 * 做法（不改 app.js，只订阅 state）：
 *   1. state.loading 由 false→true：压暗旧内容（渐出）+ 顶部 2px 加载条 + 保护层挡住点击；
 *   2. loading 由 true→false（数据已进 state、视图已重绘下一拍）：至少停 160ms 再揭盖，
 *      去掉压暗让新内容淡入 —— 换页的瞬间被压暗遮住，看起来就是「渐出→渐入」；
 *   3. 揭盖后的 180ms 内忽略鼠标；450ms 内「续击」（detail>=2 / dblclick）继续忽略，
 *      这样双击/三击不会落到新内容上，而用户主动的单次点击仍然立刻可用。
 *
 * 尊重 data-motion：reduced 时 --d-fast/--d-switch 近似 0，动画自动退化；加载条改为静态。
 */
(function (global) {
  "use strict";

  var XD = (global.XD = global.XD || {});

  var MIN_LOAD_MS = 160;   /* 压暗至少停留这么久，切换看得见、也不至于拖慢 */
  var SETTLE_MS = 180;     /* 揭盖后这段时间忽略所有鼠标事件 */
  var MULTI_MS = 500;      /* 续击（双击/三击）的抑制窗口，覆盖系统双击间隔 */

  var wrap = null;
  var guard = null;
  var state = {
    epoch: 0,
    startedAt: 0,
    revealTimer: 0,
    settleUntil: 0,
    multiUntil: 0,
    loading: false
  };

  /* ---------------- DOM ---------------- */

  function ensureDom() {
    if (wrap && guard) return true;
    wrap = global.document.getElementById("listWrap");
    var host = global.document.getElementById("content");
    if (!wrap || !host) return false;
    guard = global.document.createElement("div");
    guard.className = "xd-navguard";
    guard.id = "navGuard";
    guard.hidden = true;
    guard.setAttribute("aria-hidden", "true");
    var bar = global.document.createElement("div");
    bar.className = "xd-navbar";
    bar.appendChild(global.document.createElement("i"));
    guard.appendChild(bar);
    /* 盖在「列头 + 列表」整块上：加载条贴在工具条下沿，点击连列头排序一起挡掉 */
    host.appendChild(guard);
    return true;
  }

  /* ---------------- 过渡 ---------------- */

  function begin() {
    state.epoch += 1;
    state.startedAt = Date.now();
    state.loading = true;
    if (state.revealTimer) {
      global.clearTimeout(state.revealTimer);
      state.revealTimer = 0;
    }
    if (wrap) wrap.classList.add("is-nav-loading");
    if (guard) guard.hidden = false;
  }

  function reveal() {
    if (guard) guard.hidden = true;
    if (wrap) wrap.classList.remove("is-nav-loading");
    var now = Date.now();
    state.settleUntil = now + SETTLE_MS;
    state.multiUntil = now + MULTI_MS;
  }

  function end() {
    state.loading = false;
    var epoch = state.epoch;
    var elapsed = Date.now() - state.startedAt;
    var wait = Math.max(0, MIN_LOAD_MS - elapsed);
    if (state.revealTimer) global.clearTimeout(state.revealTimer);
    state.revealTimer = global.setTimeout(function () {
      state.revealTimer = 0;
      /* 期间又开始了新的一次切换：交给新的一次去揭盖 */
      if (epoch !== state.epoch || state.loading) return;
      reveal();
    }, wait);
  }

  /* ---------------- 误点击防护 ---------------- */

  function isBlocked(ev) {
    var now = Date.now();
    if (now < state.settleUntil) return true;
    if (now < state.multiUntil && ev.detail >= 2) return true;
    if (ev.type === "dblclick" && now < state.multiUntil) return true;
    return false;
  }

  function installGuard() {
    if (!wrap) return;
    var types = ["mousedown", "click", "dblclick", "contextmenu"];
    types.forEach(function (type) {
      wrap.addEventListener(type, function (ev) {
        if (!isBlocked(ev)) return;
        ev.stopPropagation();
        ev.preventDefault();
      }, true);
    });
  }

  /* ---------------- 订阅 state.loading ---------------- */

  function watch() {
    if (!XD.state || typeof XD.state.subscribe !== "function") return;
    var last = !!XD.state.get().loading;
    XD.state.subscribe(function (snapshot) {
      if (!snapshot) return;
      if (!snapshot.authed) {
        last = false;
        return;
      }
      var loading = !!snapshot.loading;
      if (loading === last) return;
      last = loading;
      if (loading) begin();
      else end();
    });
  }

  function init() {
    if (!ensureDom()) return;
    installGuard();
    watch();
  }

  if (global.document.readyState === "loading") {
    global.document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }

  XD.navfx = {
    state: state,
    begin: begin,
    end: end,
    reveal: reveal,
    isBlocked: isBlocked
  };
})(window);
