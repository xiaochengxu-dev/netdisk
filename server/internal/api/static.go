// 插件形态的静态站：`xdrive-server -web ../web` 时，同一个二进制既服务 /api、/s，也服务前端。
//
// 为什么需要它：云端静态站（香港）没有 /api 代理，浏览器/壳里的前端必须连「本机插件」；
// 而 https 页面 fetch http://127.0.0.1 会被混合内容拦掉、跨源还要 CORS + SameSite=None。
// 让插件自己把前端也发出来（同源 http://127.0.0.1:13002/）就没有这些问题。
package api

import (
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// 这些文件必须每次回源校验：它们带版本号/清单，缓存住就会「发布成功但页面还是旧的」。
var noCacheFiles = map[string]bool{
	"/index.html":           true,
	"/sw.js":                true,
	"/build.json":           true,
	"/manifest.webmanifest": true,
}

// staticHandler 提供「文件系统 + 首屏回退」的静态站。
//
//   - 存在的文件原样返回；
//   - 不存在的「无扩展名」路径回退 index.html（将来若加前端路由也不 404）；
//   - 不存在的 .js/.css 等**不**回退（否则浏览器把 HTML 当脚本，报错更难查）。
func staticHandler(dir string) http.Handler {
	root := http.Dir(dir)
	fileServer := http.FileServer(root)
	indexPath := filepath.Join(dir, "index.html")

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		urlPath := r.URL.Path
		// 统一按清理后的路径查盘，避免 index.html 之外的地方读到根外。
		clean := path.Clean("/" + urlPath)
		full := filepath.Join(dir, filepath.FromSlash(clean))

		// 首屏：/ 与 /index.html 都直接 200（http.ServeFile 会把 /index.html 301 到 /，这里不需要那次跳转）。
		if clean == "/" || clean == "/index.html" {
			if _, err := os.Stat(indexPath); err == nil {
				setStaticCache(w, "/index.html")
				r2 := r.Clone(r.Context())
				r2.URL.Path = "/"
				http.ServeFile(w, r2, indexPath)
				return
			}
		}

		if st, err := os.Stat(full); err == nil && !st.IsDir() {
			setStaticCache(w, clean)
			fileServer.ServeHTTP(w, r)
			return
		}
		if path.Ext(clean) != "" {
			http.NotFound(w, r)
			return
		}
		if _, err := os.Stat(indexPath); err != nil {
			http.Error(w, "静态站未就绪（缺少 index.html）", http.StatusServiceUnavailable)
			return
		}
		setStaticCache(w, "/index.html")
		// 直接用 ServeFile：FileServer 会把 /index.html 301 到 /，首屏回退要的是 200。
		http.ServeFile(w, r, indexPath)
	})
}

func setStaticCache(w http.ResponseWriter, urlPath string) {
	if noCacheFiles[urlPath] {
		w.Header().Set("Cache-Control", "no-cache")
		return
	}
	// 图标/字体这类带内容不变语义的资源给 1 小时；换图标时脚本会随 build-id 更新。
	if strings.HasPrefix(urlPath, "/icons/") || strings.HasPrefix(urlPath, "/vendor/") {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
}
