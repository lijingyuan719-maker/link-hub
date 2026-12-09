package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxUploadBytes = 25 << 20 // 单个临时附件上限 25 MB
	uploadTTL      = 20 * time.Minute
)

// TempUpload 表示仅存在于云端 /tmp 的临时附件（图片或文档/二进制文件，不入历史库，用完即删）
type TempUpload struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Path     string `json:"path"`
	Kind     string `json:"kind"` // image | file
	MimeType string `json:"mimeType"`
	Size     int    `json:"size"`
}

// TempUploadStore 管理仅用于当前对话读取的临时附件文件
type TempUploadStore struct {
	dir string
}

// NewTempUploadStore 创建临时上传存储目录
func NewTempUploadStore(dir string) *TempUploadStore {
	clean := filepath.Clean(dir)
	_ = os.MkdirAll(clean, 0700)
	return &TempUploadStore{dir: clean}
}

func extFromMime(mime string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return ".png", true
	case "image/jpeg", "image/jpg":
		return ".jpg", true
	case "image/webp":
		return ".webp", true
	case "image/gif":
		return ".gif", true
	default:
		return "", false
	}
}

// sanitizeFileExt 从原始文件名中提取安全的纯字母数字扩展名（不含路径字符）
func sanitizeFileExt(name string) string {
	base := strings.TrimSpace(filepath.Base(name))
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(base), "."))
	if len(ext) == 0 || len(ext) > 10 {
		return ".bin"
	}
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
			return ".bin"
		}
	}
	return "." + ext
}

// SaveBase64 解码并保存前端粘贴/选择的附件到 /tmp/agenthub-uploads
func (s *TempUploadStore) SaveBase64(name, mimeType, b64 string) (*TempUpload, error) {
	raw := strings.TrimSpace(b64)
	if raw == "" {
		return nil, errors.New("附件内容为空")
	}
	if strings.HasPrefix(raw, "data:") {
		if idx := strings.Index(raw, ","); idx > 0 {
			meta := raw[5:idx]
			if semi := strings.Index(meta, ";"); semi > 0 && mimeType == "" {
				mimeType = meta[:semi]
			}
			raw = raw[idx+1:]
		}
	}
	decoded, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return nil, errors.New("附件 Base64 解码失败")
	}
	return s.SaveBytes(name, mimeType, decoded)
}

// SaveBytes 校验附件大小与类型后落盘到临时目录（支持常见图片及任意办公/数据/二进制文件）
func (s *TempUploadStore) SaveBytes(name, mimeType string, data []byte) (*TempUpload, error) {
	if len(data) == 0 {
		return nil, errors.New("附件内容为空")
	}
	if len(data) > maxUploadBytes {
		return nil, errors.New("单个附件不能超过 25 MB")
	}
	detected := http.DetectContentType(data)
	ext, isImg := extFromMime(detected)
	if !isImg && mimeType != "" {
		if mExt, ok := extFromMime(mimeType); ok {
			ext = mExt
			isImg = true
			detected = strings.TrimSpace(mimeType)
		}
	}
	kind := "image"
	if !isImg {
		kind = "file"
		ext = sanitizeFileExt(name)
		if strings.TrimSpace(mimeType) != "" {
			detected = strings.TrimSpace(mimeType)
		}
	}

	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, err
	}
	var rb [8]byte
	_, _ = rand.Read(rb[:])
	id := hex.EncodeToString(rb[:])
	target := filepath.Join(s.dir, id+ext)
	if err := os.WriteFile(target, data, 0600); err != nil {
		return nil, err
	}
	cleanName := strings.TrimSpace(filepath.Base(name))
	if cleanName == "" || cleanName == "." || cleanName == ".." {
		if kind == "image" {
			cleanName = "image" + ext
		} else {
			cleanName = "file" + ext
		}
	}
	return &TempUpload{
		ID:       id,
		Name:     cleanName,
		Path:     target,
		Kind:     kind,
		MimeType: detected,
		Size:     len(data),
	}, nil
}

// ValidatePath 确保路径严格位于临时上传目录内部且存在
func (s *TempUploadStore) ValidatePath(p string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(p))
	prefix := s.dir + string(filepath.Separator)
	if !strings.HasPrefix(clean, prefix) {
		return "", errors.New("非法的临时文件路径")
	}
	info, err := os.Stat(clean)
	if err != nil || info.IsDir() {
		return "", errors.New("临时附件已过期或不存在，请重新添加发送")
	}
	return clean, nil
}

// DeletePaths 仅清理位于临时上传目录内的图片文件
func (s *TempUploadStore) DeletePaths(paths []string) {
	prefix := s.dir + string(filepath.Separator)
	for _, p := range paths {
		clean := filepath.Clean(strings.TrimSpace(p))
		if strings.HasPrefix(clean, prefix) {
			_ = os.Remove(clean)
		}
	}
}

// StartCleaner 定期清扫超时未消费的临时图片文件
func (s *TempUploadStore) StartCleaner(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			entries, err := os.ReadDir(s.dir)
			if err != nil {
				continue
			}
			cutoff := time.Now().Add(-uploadTTL)
			for _, ent := range entries {
				if ent.IsDir() {
					continue
				}
				info, err := ent.Info()
				if err == nil && info.ModTime().Before(cutoff) {
					_ = os.Remove(filepath.Join(s.dir, ent.Name()))
				}
			}
		}
	}
}
