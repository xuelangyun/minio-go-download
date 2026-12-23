package webembed

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed all:dist
var embeddedFiles embed.FS

// NewSPAHandler 返回支持前端 History 路由回退的内嵌静态资源处理器。
func NewSPAHandler() (http.Handler, error) {
	subFS, err := fs.Sub(embeddedFiles, "dist")
	if err != nil {
		return nil, err
	}
	fileServer := http.FileServer(http.FS(subFS))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 基础安全响应头（遵循 Modern Web Guidance Security 基线）
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")

		cleanPath := strings.TrimPrefix(r.URL.Path, "/")
		if cleanPath == "" {
			cleanPath = "index.html"
		}
		isFallback := false
		if info, statErr := fs.Stat(subFS, cleanPath); statErr != nil || info.IsDir() {
			r.URL.Path = "/"
			isFallback = true
		}

		// 分层缓存策略：带哈希的构建产物长效不可变缓存；HTML 入口用 no-cache（保留 bfcache）
		if !isFallback && strings.HasPrefix(cleanPath, "assets/") {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fileServer.ServeHTTP(w, r)
	}), nil
}
