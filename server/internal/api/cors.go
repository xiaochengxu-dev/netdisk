package api

import (
	"net"
	"net/http"
	"strings"
)

// CORS：只有「本机来源」默认放行，其余要在 config 的 http.cors_origins 里显式列。
//
// 为什么需要：插件形态下前端可能是另一个源（例如本地调试页 http://127.0.0.1:8787
// 指向 http://127.0.0.1:13002 的插件）。同端口不同源也要 CORS。
// 云端 https 页面指向本机 http 仍会被浏览器的混合内容策略拦掉，那不是 CORS 能解决的。
//
// 安全：CORS 只决定「浏览器能不能读响应」，不放宽鉴权——会话 cookie 与密码照样要过。
func (s *Server) corsAllows(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return false
	}
	for _, allowed := range s.cfg.HTTP.CORSOrigins {
		allowed = strings.TrimSpace(allowed)
		if allowed == "" {
			continue
		}
		if allowed == "*" {
			return true
		}
		if strings.EqualFold(allowed, origin) {
			return true
		}
	}
	return isLoopbackOrigin(origin)
}

// isLoopbackOrigin 判断 http(s)://127.0.0.1:port / localhost / [::1] 这类本机来源。
func isLoopbackOrigin(origin string) bool {
	lower := strings.ToLower(origin)
	var rest string
	switch {
	case strings.HasPrefix(lower, "http://"):
		rest = origin[len("http://"):]
	case strings.HasPrefix(lower, "https://"):
		rest = origin[len("https://"):]
	default:
		return false
	}
	host, _, err := net.SplitHostPort(rest)
	if err != nil {
		host = rest // 没写端口
	}
	host = strings.Trim(host, "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && s.corsAllows(origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Expose-Headers", "Content-Range, Content-Disposition, Content-Length, ETag, Accept-Ranges, Last-Modified")
			w.Header().Add("Vary", "Origin")
		}
		// 预检：/api/* 的写请求带 X-XD-Request，上传还带 X-XD-Chunk，跨站要带 Authorization。
		if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
			if origin != "" && s.corsAllows(origin) {
				w.Header().Set("Access-Control-Allow-Methods", "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-XD-Request, X-XD-Chunk, Authorization, Range, If-Range")
				w.Header().Set("Access-Control-Max-Age", "600")
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}
