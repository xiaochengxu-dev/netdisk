/* 云匣 XDrive · Service Worker
 *
 * 缓存名 = xdrive-<VERSION>：发布流水线把下面这行替换成本次 build-id，换版本即换缓存，
 * 不会留下「文件换了但 SW 还供旧壳」的中间态。
 * 该行必须顶格、格式固定（流水线用 sed 按 ^const VERSION = "..." 匹配）。
 */
const VERSION = "dev";

const CACHE = "xdrive-" + VERSION;
const PRECACHE = [
  "./",
  "index.html",
  "manifest.webmanifest",
  "css/app.css",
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
  "js/listview.js",
  "js/gridview.js",
  "js/menus.js",
  "js/dnd.js",
  "js/upload.js",
  "js/clipboard.js",
  "js/download.js",
  "js/preview.js",
  "js/keys.js",
  "js/app.js",
  "js/pwa.js",
  "icons/favicon.svg",
  "icons/icon-192.png",
  "icons/icon-512.png",
  "icons/icon-maskable-512.png"
];

self.addEventListener("install", function (event) {
  event.waitUntil(
    caches.open(CACHE).then(function (cache) {
      /* 单项失败不阻断安装：少一个图标也要能离线打开空壳 */
      return Promise.all(PRECACHE.map(function (url) {
        return cache.add(new Request(url, { cache: "reload" })).catch(function () {
          return null;
        });
      }));
    }).then(function () {
      return null;
    })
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

function isApi(url) {
  return url.pathname.indexOf("/api/") === 0 || url.pathname === "/api";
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

  /* /api/ 一律直连：网盘的数据不能被缓存（会话、Range、流式 ZIP 都是） */
  if (isApi(url)) return;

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

  /* 静态资源：cache-first + 后台更新 */
  event.respondWith(
    caches.match(request).then(function (hit) {
      if (hit) {
        fetch(request).then(function (response) {
          if (response && response.ok) {
            caches.open(CACHE).then(function (cache) { cache.put(request, response.clone()); });
          }
        }).catch(function () { /* 离线：保留缓存 */ });
        return hit;
      }
      return fetch(request).then(function (response) {
        if (response && response.ok) {
          var copy = response.clone();
          caches.open(CACHE).then(function (cache) { cache.put(request, copy); });
        }
        return response;
      });
    })
  );
});
