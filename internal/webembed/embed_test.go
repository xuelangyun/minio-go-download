package webembed

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSPAHandlerSecurityAndCacheHeaders(t *testing.T) {
	handler, err := NewSPAHandler()
	if err != nil {
		t.Fatalf("初始化 NewSPAHandler 失败: %v", err)
	}

	// 1. HTML 入口、SPA 路由回退及目录访问必须返回 no-cache（保留 bfcache、防止列目录）及基础安全头
	for _, reqPath := range []string{"/", "/downloads/run_123", "/assets", "/assets/"} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, reqPath, nil)
		handler.ServeHTTP(rec, req)

		if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Fatalf("%s 缺少安全头 X-Content-Type-Options=nosniff，实际=%q", reqPath, got)
		}
		if got := rec.Header().Get("Referrer-Policy"); got != "same-origin" {
			t.Fatalf("%s 缺少安全头 Referrer-Policy=same-origin，实际=%q", reqPath, got)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
			t.Fatalf("%s 缺少安全头 X-Frame-Options=SAMEORIGIN，实际=%q", reqPath, got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("%s 期望 Cache-Control=no-cache，实际=%q", reqPath, got)
		}
	}

	// 2. 若已同步构建产物，验证带内容哈希的 /assets/* 命中长效 immutable 缓存
	subFS, err := fs.Sub(embeddedFiles, "dist")
	if err != nil {
		t.Fatalf("读取内嵌 dist 失败: %v", err)
	}
	entries, err := fs.ReadDir(subFS, "assets")
	if err == nil && len(entries) > 0 {
		assetPath := "/assets/" + entries[0].Name()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, assetPath, nil)
		handler.ServeHTTP(rec, req)

		cc := rec.Header().Get("Cache-Control")
		if !strings.Contains(cc, "immutable") || !strings.Contains(cc, "max-age=31536000") {
			t.Fatalf("%s 期望长效 immutable 缓存头，实际=%q", assetPath, cc)
		}
	}
}
