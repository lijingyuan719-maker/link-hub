package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTempUploadStore_ImageAndBinaryFiles(t *testing.T) {
	store := NewTempUploadStore(t.TempDir())

	// 1. 合法 PNG 图片应识别为 image 且保留 .png 后缀
	pngHeader := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d}
	imgItem, err := store.SaveBytes("shot.png", "image/png", pngHeader)
	if err != nil {
		t.Fatalf("保存图片失败: %v", err)
	}
	if imgItem.Kind != "image" {
		t.Fatalf("图片 kind 错误: got %q, want image", imgItem.Kind)
	}
	if filepath.Ext(imgItem.Path) != ".png" {
		t.Fatalf("图片扩展名错误: %s", imgItem.Path)
	}

	// 2. Excel (.xlsx) ZIP 二进制流应识别为 file 且完整无损落盘并保留 .xlsx 后缀
	xlsxPayload := []byte{'P', 'K', 0x03, 0x04, 0x14, 0x00, 0x06, 0x00, 0x00, 0x00, '[', 'C', 'o', 'n', 't', 'e', 'n', 't', '_', 'T', 'y', 'p', 'e', 's', ']', '.', 'x', 'm', 'l'}
	fileItem, err := store.SaveBytes("member_usage_20261209_135043.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", xlsxPayload)
	if err != nil {
		t.Fatalf("保存 xlsx 失败: %v", err)
	}
	if fileItem.Kind != "file" {
		t.Fatalf("文件 kind 错误: got %q, want file", fileItem.Kind)
	}
	if filepath.Ext(fileItem.Path) != ".xlsx" {
		t.Fatalf("文件扩展名错误: %s", fileItem.Path)
	}
	diskBytes, err := os.ReadFile(fileItem.Path)
	if err != nil {
		t.Fatalf("回读文件失败: %v", err)
	}
	if !bytes.Equal(diskBytes, xlsxPayload) {
		t.Fatalf("落盘字节与原始二进制不一致")
	}

	// 3. 异常或无后缀名文件应被消毒为 .bin 且仅保留安全文件名
	oddItem, err := store.SaveBytes("../../weird.x$y", "", []byte{0x01, 0x02, 0x03})
	if err != nil {
		t.Fatalf("保存异常后缀文件失败: %v", err)
	}
	if oddItem.Kind != "file" || !strings.HasSuffix(oddItem.Path, ".bin") {
		t.Fatalf("异常后缀消毒不符合预期: %+v", oddItem)
	}

	// 4. 校验路径穿越防护与清理
	if _, err := store.ValidatePath("/etc/passwd"); err == nil {
		t.Fatalf("应拒绝目录外路径")
	}
	if _, err := store.ValidatePath(fileItem.Path); err != nil {
		t.Fatalf("合法路径校验失败: %v", err)
	}
	store.DeletePaths([]string{imgItem.Path, fileItem.Path, oddItem.Path})
	if _, err := os.Stat(fileItem.Path); !os.IsNotExist(err) {
		t.Fatalf("DeletePaths 应已删除临时文件")
	}
}
