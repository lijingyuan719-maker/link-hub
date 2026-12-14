package main

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebFSEmbedsKatexAssets(t *testing.T) {
	sub, err := fs.Sub(webFS, "web")
	if err != nil {
		t.Fatalf("加载内嵌 webFS 失败: %v", err)
	}
	required := []string{
		"katex/katex.min.js",
		"katex/katex.min.css",
		"katex/fonts/KaTeX_Main-Regular.woff2",
		"katex/fonts/KaTeX_Math-Italic.woff2",
		"katex/fonts/KaTeX_Size2-Regular.woff2",
	}
	for _, name := range required {
		b, err := fs.ReadFile(sub, name)
		if err != nil || len(b) == 0 {
			t.Fatalf("内嵌 KaTeX 资源缺失或为空 (%s): err=%v len=%d", name, err, len(b))
		}
	}
	entries, err := fs.ReadDir(sub, "katex/fonts")
	if err != nil {
		t.Fatalf("读取内嵌 KaTeX 字体目录失败: %v", err)
	}
	woff2Count := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".woff2") {
			woff2Count++
		}
	}
	if woff2Count < 20 {
		t.Fatalf("预期至少内嵌 20 个 woff2 字体文件，实际 %d", woff2Count)
	}
}

func TestGzipMiddlewareSkipsWoff2(t *testing.T) {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("woff2-bytes"))
	})
	handler := gzipMiddleware(inner)
	req := httptest.NewRequest(http.MethodGet, "/katex/fonts/KaTeX_Main-Regular.woff2", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if enc := rec.Header().Get("Content-Encoding"); enc != "" {
		t.Fatalf("woff2 字体不应被二次 gzip 压缩，实际 Content-Encoding=%q", enc)
	}
}
