/* 云匣 XDrive · Service Worker
 *
 * 版本口径（与 webhook 流水线 lib/inject-build-id.sh 一致）：
 *   build-id 形如 20261202T061233Z-8c447db；发布时替换下面 VERSION 行，
 *   缓存名 = xdrive-<build-id>，换版本即换缓存，旧的 activate 时清掉。
 *   该行必须顶格、格式固定（流水线用 sed 按 ^const VERSION = "..." 匹配）。
 *
 * 缓存策略（针对「香港入口 → frp → mf01」一跳一个 RTT 的链路）：
 *   导航 HTML     network-first（在线永远拿到最新壳），断网回落缓存
 *   静态资源      cache-first + 后台更新；**同一构建内 10 分钟内不重复回源**
 *                 （资源在同一 build-id 下不会变，每次开页都给 30+ 个文件各打一跳纯属白烧；
 *                   本地开发 VERSION 不是 build-id 形状，行为保持原样，改文件立刻生效）
 *   /api/         一律直连，绝不缓存（会话 / Range / 流式 ZIP）
 *   build.json    一律直连（发布版本探针，被缓存住就永远读不到新版本）
 *
 * 预缓存必须给单项超时：香港链路抽风时单个请求可能挂很久，没有超时 install 永远不完成，
 * 新 worker 停在 installing，页面既没有 controller 也拿不到新缓存。
 */
const VERSION = "dev";

const CACHE = "xdrive-" + VERSION;
const PRECACHE_TIMEOUT = 15000;
const REVALIDATE_AFTER_MS = 10 * 60 * 1000;
const STAMP_HEADER = "x-sw-cached-at";

/* 发布构建（流水线注入的 build-id）才节流；本地开发每次回源 */
const IS_RELEASE_BUILD = /^\d{8}T\d{6}Z-/.test(VERSION);

const PRECACHE = [
  "./",
  "index.html",
  "manifest.webmanifest",
  "css/app.css",
  "css/navfx.css",
  "vendor/xui/css/tokens.css",
  "vendor/xui/css/reset.css",
  "vendor/xui/css/motion.css",
  "vendor/xui/css/layout.css",
  "vendor/xui/css/components.css",
  "vendor/xui/css/responsive.css",
  "vendor/xui/js/theme.js",
  "vendor/xui/js/i18n.js",
  "vendor/xui/js/icons.js",
  "vendor/xui/js/components.js",
  "vendor/xui/js/xui.js",
  "js/config.js",
  "js/util.js",
  "js/format.js",
  "js/api.js",
  "js/state.js",
  "js/selection.js",
  "js/host.js",
  "js/service.js",
  "js/fileicons.js",
  "js/listview.js",
  "js/gridview.js",
  "js/menus.js",
  "js/dnd.js",
  "js/upload.js",
  "js/clipboard.js",
  "js/download.js",
  "js/share.js",
  "js/localcache.js",
  "js/preview.js",
  "js/keys.js",
  "js/app.js",
  "js/navfx.js",
  "js/pwa.js",
  "icons/favicon.svg",
  "icons/icon-192.png",
  "icons/icon-512.png",
  "icons/icon-maskable-512.png"
];

/* ---------------- 工具 ---------------- */

function fetchWithTimeout(request, timeoutMs) {
  var controller = new AbortController();
  var timer = setTimeout(function () { controller.abort(); }, timeoutMs);
  return fetch(request, { signal: controller.signal }).then(function (res) {
    clearTimeout(timer);
    return res;
  }, function (err) {
    clearTimeout(timer);
    throw err;
  });
}

/**
 * 写缓存前打一个「缓存时间」戳（同一构建内据此跳过回源校验）。
 * 响应体读出来再包一层，原响应留给页面用。
 */
function putStamped(cache, key, response) {
  return response.blob().then(function (body) {
    var headers = new Headers(response.headers);
    headers.set(STAMP_HEADER, String(Date.now()));
    return cache.put(key, new Response(body, {
      status: response.status,
      statusText: response.statusText,
      headers: headers
    }));
  });
}

/** 同一构建内、10 分钟内的缓存直接用（不打回源）；返回 true 表示可跳过回源。 */
function freshEnough(hit) {
  if (!IS_RELEASE_BUILD) return false;
  var at = Number(hit.headers.get(STAMP_HEADER) || 0);
  return !!at && Date.now() - at < REVALIDATE_AFTER_MS;
}

/* ---------------- 安装 / 激活 ---------------- */

self.addEventListener("install", function (event) {
  event.waitUntil(
    caches.open(CACHE).then(function (cache) {
      /* 单项失败不阻断安装：少一个图标也要能离线打开空壳 */
      return Promise.all(PRECACHE.map(function (url) {
        return fetchWithTimeout(new Request(url, { cache: "reload" }), PRECACHE_TIMEOUT)
          .then(function (res) {
            if (!res || !res.ok) return null;
            return putStamped(cache, url, res).catch(function () { return null; });
          })
          .catch(function () { return null; });
      }));
    }).then(function () { return null; })
  );
});

self.addEventListener("activate", function (event) {
  event.waitUntil(
    caches.keys().then(function (keys) {
      return Promise.all(keys.map(function (key) {
        if (key !== CACHE && key.indexOf("xdrive-") === 0) return caches.delete(key);
        return null;
      }));
    }).then(function () {
      return self.clients.claim();
    })
  );
});

self.addEventListener("message", function (event) {
  var data = event.data || {};
  if (data.type === "SKIP_WAITING") self.skipWaiting();
});

/* ---------------- 路由 ---------------- */

function isApi(url) {
  return url.pathname.indexOf("/api/") === 0 || url.pathname === "/api";
}

/* 公开分享页/下载一律直连：它们可能带密码、会过期、可能是 Range 大文件，
 * 一律不能进 SW 缓存（否则撤销/过期后仍能从缓存打开）。 */
function isShare(url) {
  return url.pathname === "/s" || url.pathname.indexOf("/s/") === 0;
}

function isNavigation(request, url) {
  if (request.mode === "navigate") return true;
  return request.destination === "document" && !isApi(url);
}

self.addEventListener("fetch", function (event) {
  var request = event.request;
  if (request.method !== "GET") return;

  var url;
  try {
    url = new URL(request.url);
  } catch (err) {
    return;
  }

  /* 跨源请求一律原样放行：SW 只替「本应用自己的静态资源」做缓存。
   * 必须挡在 isApi/isNavigation 之前——插件形态的 API 基址是
   * `https://svc.localhost/<id>/…`，pathname 不以 `/api/` 开头，一旦被当成静态资源
   * 走进下面的「cache-first + 离线兜底」，壳的 svc.localhost 转发就没机会接管，
   * 页面只会收到 503「离线且没有缓存」，表现为「连不上插件：存储服务出错」。
   * music-player 的 sw.js 同样在 fetch 开头挡了这一条。 */
  if (url.origin !== self.location.origin) return;

  /* /api/ 一律直连：网盘的数据不能被缓存（会话、Range、流式 ZIP 都是） */
  if (isApi(url)) return;

  /* /s/ 同样直连：分享页有有效期与密码，下载可能是 Range 大文件 */
  if (isShare(url)) return;

  /* build.json 永远回源，否则「换版本自动刷新」会被自己缓存住 */
  if (url.pathname.replace(/^.*\//, "") === "build.json") return;

  /* 导航：network-first；断网回落到缓存的壳 */
  if (isNavigation(request, url)) {
    event.respondWith(
      fetch(request).then(function (response) {
        var copy = response.clone();
        caches.open(CACHE).then(function (cache) { cache.put("index.html", copy); });
        return response;
      }).catch(function () {
        return caches.match("index.html").then(function (hit) {
          return hit || caches.match("./") || new Response(
            "<!doctype html><meta charset=utf-8><title>离线</title>" +
            "<body style=\"font-family:system-ui;padding:48px\">" +
            "<h1>离线</h1><p>云匣的壳还没缓存好，连上网络后刷新一次即可。</p>",
            { headers: { "Content-Type": "text/html; charset=utf-8" } }
          );
        });
      })
    );
    return;
  }

  /* 静态资源：cache-first + 后台更新（同一构建内 10 分钟不重复回源） */
  event.respondWith(
    caches.match(request).then(function (hit) {
      if (hit && freshEnough(hit)) return hit;

      var refresh = fetch(request).then(function (response) {
        if (response && response.ok) {
          var copy = response.clone();
          caches.open(CACHE).then(function (cache) {
            return putStamped(cache, request, copy).catch(function () { return null; });
          });
        }
        return response;
      }).catch(function () {
        return null;   /* 离线：保留缓存 */
      });

      if (hit) {
        /* 后台刷新不阻塞本次响应；不用 waitUntil：它在 respondWith 的 then 里已经不在派发期，
         * 调用会抛 InvalidStateError。浏览器会在本次响应结束后按需延长 worker 生命周期。 */
        return hit;
      }

      return refresh.then(function (response) {
        if (response) return response;
        return new Response("离线且没有缓存：" + url.pathname, {
          status: 503,
          headers: { "Content-Type": "text/plain; charset=utf-8" }
        });
      });
    })
  );
});
