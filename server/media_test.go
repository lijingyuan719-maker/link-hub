package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestMediaStore_SaveExpireQuotaAndRateLimit(t *testing.T) {
	store := NewMediaStore(t.TempDir(), 2*1024*1024, 3*1024*1024, 256*1024)

	// 1. 保存一张 PNG 图片
	pngData := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d}
	img, err := store.Save("桌面截图.png", "image/png", pngData, time.Hour)
	if err != nil {
		t.Fatalf("保存图片失败: %v", err)
	}
	if !img.IsImage || !strings.HasPrefix(img.Markdown, "![桌面截图.png](/hub/api/media/") {
		t.Fatalf("图片元数据不符合预期: %+v", img)
	}

	// 2. 保存一份 Word 文档 (.docx)
	docxData := append([]byte{'P', 'K', 0x03, 0x04}, bytes.Repeat([]byte("A"), 2048)...)
	doc, err := store.Save("周报整理.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", docxData, 24*time.Hour)
	if err != nil {
		t.Fatalf("保存 docx 失败: %v", err)
	}
	if doc.IsImage || !strings.Contains(doc.DownloadURL, "?download=1") || !strings.HasPrefix(doc.Markdown, "[下载 周报整理.docx") {
		t.Fatalf("文档元数据不符合预期: %+v", doc)
	}

	// 3. 超过单文件限制应明确拒绝
	if _, err := store.Save("huge.bin", "", make([]byte, 2*1024*1024+1), time.Hour); err == nil {
		t.Fatalf("超限文件应被拒绝")
	}

	// 4. 验证过期文件自动清理并标记 expired=true
	store.mu.Lock()
	it, err := store.loadMetaLocked(img.ID)
	if err != nil {
		store.mu.Unlock()
		t.Fatalf("读取图片元数据失败: %v", err)
	}
	it.ExpiresAt = time.Now().Add(-time.Second).UnixMilli()
	rawMeta, _ := json.Marshal(it)
	if err := os.WriteFile(store.metaPath(img.ID), rawMeta, 0600); err != nil {
		store.mu.Unlock()
		t.Fatalf("写回过期元数据失败: %v", err)
	}
	store.mu.Unlock()

	if _, f, expired, err := store.GetOpen(img.ID); !expired || err == nil || f != nil {
		t.Fatalf("过期图片应返回 expired=true 并拒绝打开: err=%v expired=%v f=%v", err, expired, f)
	}
	if _, err := os.Stat(store.dataPath(img.ID, img.Ext)); !os.IsNotExist(err) {
		t.Fatalf("过期图片二进制应已被清理: err=%v", err)
	}

	_, f, expired, err := store.GetOpen(doc.ID)
	if err != nil || expired || f == nil {
		t.Fatalf("未过期文档打开失败: err=%v expired=%v", err, expired)
	}
	_ = f.Close()

	// 5. 验证令牌桶独立限速生效（突发 16KB，速率 64KB/s，传输 48KB 应耗时 >= 400ms）
	payload := bytes.Repeat([]byte("x"), 48*1024)
	var out bytes.Buffer
	start := time.Now()
	n, err := copyWithRateLimit(context.Background(), &out, bytes.NewReader(payload), 64*1024, 16*1024)
	elapsed := time.Since(start)
	if err != nil || n != int64(len(payload)) || !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("限速复制结果异常: n=%d err=%v", n, err)
	}
	if elapsed < 380*time.Millisecond {
		t.Fatalf("限速未生效，耗时过短: %v", elapsed)
	}
}

func TestResolveMediaContentType_UTF8TextTypes(t *testing.T) {
	store := NewMediaStore(t.TempDir(), 2*1024*1024, 3*1024*1024, 256*1024)
	mdData := []byte("# 天工部署手册\n\n中文内容测试\n")
	mdItem, err := store.Save("部署手册.md", "", mdData, time.Hour)
	if err != nil {
		t.Fatalf("保存 md 失败: %v", err)
	}
	if mdItem.MimeType != "text/markdown; charset=utf-8" {
		t.Fatalf("md MIME 类型未包含 UTF-8: got=%q", mdItem.MimeType)
	}

	// 验证历史已落盘的无 charset 旧元数据也能在响应时自动补齐 UTF-8
	cases := []struct {
		mime string
		ext  string
		want string
	}{
		{"text/markdown", ".md", "text/markdown; charset=utf-8"},
		{"text/plain", ".txt", "text/plain; charset=utf-8"},
		{"application/json", ".json", "application/json; charset=utf-8"},
		{"text/csv", ".csv", "text/csv; charset=utf-8"},
		{"image/png", ".png", "image/png"},
		{"application/octet-stream", ".docx", "application/octet-stream"},
	}
	for _, tc := range cases {
		if got := resolveMediaContentType(tc.mime, tc.ext); got != tc.want {
			t.Errorf("resolveMediaContentType(%q, %q) = %q, want %q", tc.mime, tc.ext, got, tc.want)
		}
	}
}
