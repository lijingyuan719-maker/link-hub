package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultMediaMaxBytes        = 15 << 20  // 单文件默认上限 15 MB（保护云端磁盘与小带宽）
	defaultMediaMaxTotalBytes   = 200 << 20 // 临时对象存储总容量上限 200 MB（超出按最先过期 LRU 清理）
	defaultMediaTTL             = 24 * time.Hour
	minMediaTTL                 = 5 * time.Minute
	maxMediaTTL                 = 7 * 24 * time.Hour
	defaultMediaRateBytesPerSec = 512 * 1024 // 独立下载限速默认 512 KB/s（~4 Mbps），不挤爆服务器带宽
	mediaRateBurstBytes         = 256 * 1024 // 首包突发 256 KB，保证小截图瞬间呈现
)

var validMediaIDRe = regexp.MustCompile(`^med_[0-9]+_[0-9a-f]{12}$`)

// MediaItem 表示云端轻量临时对象存储中的单条图片或可下载文档元数据
type MediaItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Ext         string `json:"ext"`
	MimeType    string `json:"mimeType"`
	Size        int64  `json:"size"`
	IsImage     bool   `json:"isImage"`
	URL         string `json:"url"`
	DownloadURL string `json:"downloadUrl"`
	Markdown    string `json:"markdown"`
	CreatedAt   int64  `json:"createdAt"`
	ExpiresAt   int64  `json:"expiresAt"`
	TTLSeconds  int64  `json:"ttlSeconds"`
}

// MediaStore 管理带单文件限额、过期时间、总容量 LRU 淘汰和独立限速下载的云端临时对象存储
type MediaStore struct {
	dir           string
	maxFileBytes  int64
	maxTotalBytes int64
	rateBytesSec  int64
	mu            sync.Mutex
}

// NewMediaStore 初始化临时对象存储目录
func NewMediaStore(dir string, maxFileBytes, maxTotalBytes, rateBytesSec int64) *MediaStore {
	if maxFileBytes <= 0 {
		maxFileBytes = defaultMediaMaxBytes
	}
	if maxTotalBytes <= 0 {
		maxTotalBytes = defaultMediaMaxTotalBytes
	}
	if rateBytesSec <= 0 {
		rateBytesSec = defaultMediaRateBytesPerSec
	}
	clean := filepath.Clean(dir)
	_ = os.MkdirAll(clean, 0700)
	return &MediaStore{
		dir:           clean,
		maxFileBytes:  maxFileBytes,
		maxTotalBytes: maxTotalBytes,
		rateBytesSec:  rateBytesSec,
	}
}

// ParseMediaTTL 解析如 "30m" / "6h" / "24h" / "3d" / "7d" 或秒数字符串
func ParseMediaTTL(raw string) (time.Duration, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return defaultMediaTTL, nil
	}
	var d time.Duration
	var err error
	if strings.HasSuffix(s, "d") {
		days, perr := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if perr != nil || days <= 0 {
			return 0, fmt.Errorf("无效的过期时间: %s", raw)
		}
		d = time.Duration(days * float64(24*time.Hour))
	} else if secs, serr := strconv.ParseInt(s, 10, 64); serr == nil {
		d = time.Duration(secs) * time.Second
	} else {
		d, err = time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("无效的过期时间: %s（示例：30m / 6h / 24h / 3d）", raw)
		}
	}
	if d < minMediaTTL {
		return 0, fmt.Errorf("过期时间不能短于 %s", minMediaTTL)
	}
	if d > maxMediaTTL {
		return 0, fmt.Errorf("过期时间不能超过 7 天（168h）")
	}
	return d, nil
}

func formatMediaBytes(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	if n < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024.0)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1024.0*1024.0))
}

func formatTTLBadge(d time.Duration) string {
	if d >= 24*time.Hour && d%(24*time.Hour) == 0 {
		return fmt.Sprintf("%d天", int(d/(24*time.Hour)))
	}
	if d >= time.Hour && d%time.Hour == 0 {
		return fmt.Sprintf("%d小时", int(d/time.Hour))
	}
	mins := int(d.Minutes())
	if mins < 1 {
		mins = 1
	}
	return fmt.Sprintf("%d分钟", mins)
}

func isInlineSafeImageMime(m string) bool {
	switch strings.ToLower(strings.TrimSpace(strings.Split(m, ";")[0])) {
	case "image/png", "image/jpeg", "image/jpg", "image/webp", "image/gif":
		return true
	default:
		return false
	}
}

// resolveMediaContentType 为文本/Markdown/JSON 等类型显式补齐 charset=utf-8，避免浏览器或桌面端 WebView 中文乱码
func resolveMediaContentType(mimeType, ext string) string {
	extLower := strings.ToLower(strings.TrimSpace(ext))
	raw := strings.TrimSpace(mimeType)
	base := strings.ToLower(strings.TrimSpace(strings.Split(raw, ";")[0]))
	hasCharset := strings.Contains(strings.ToLower(raw), "charset=")

	switch extLower {
	case ".md", ".markdown":
		return "text/markdown; charset=utf-8"
	case ".txt", ".log", ".ini", ".conf", ".env", ".sh", ".bash", ".zsh", ".py", ".go", ".rs", ".java", ".c", ".cc", ".cpp", ".h", ".hpp", ".sql", ".toml":
		return "text/plain; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".csv":
		return "text/csv; charset=utf-8"
	case ".yaml", ".yml":
		return "text/yaml; charset=utf-8"
	case ".xml":
		return "application/xml; charset=utf-8"
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs", ".cjs":
		return "application/javascript; charset=utf-8"
	case ".ts", ".tsx":
		return "text/plain; charset=utf-8"
	case ".svg":
		return "image/svg+xml; charset=utf-8"
	}

	if base == "" {
		return "application/octet-stream"
	}
	if !hasCharset && (strings.HasPrefix(base, "text/") || base == "application/json" || base == "application/xml" || base == "application/javascript") {
		return base + "; charset=utf-8"
	}
	if hasCharset {
		return raw
	}
	return base
}

func (s *MediaStore) dataPath(id, ext string) string {
	return filepath.Join(s.dir, id+ext)
}

func (s *MediaStore) metaPath(id string) string {
	return filepath.Join(s.dir, id+".meta.json")
}

func newMediaID() string {
	var rb [6]byte
	_, _ = rand.Read(rb[:])
	return fmt.Sprintf("med_%d_%s", time.Now().UnixMilli(), hex.EncodeToString(rb[:]))
}

func decorateMediaURLs(it *MediaItem, ttl time.Duration) {
	encodedName := url.PathEscape(it.Name)
	it.URL = fmt.Sprintf("/hub/api/media/%s/%s", it.ID, encodedName)
	it.DownloadURL = it.URL + "?download=1"
	if it.IsImage {
		it.Markdown = fmt.Sprintf("![%s](%s)", strings.ReplaceAll(it.Name, "]", ""), it.URL)
	} else {
		it.Markdown = fmt.Sprintf("[下载 %s (%s · %s内有效)](%s)", strings.ReplaceAll(it.Name, "]", ""), formatMediaBytes(it.Size), formatTTLBadge(ttl), it.DownloadURL)
	}
}

// Save 保存单个文件到临时对象存储（带大小校验、过期时间与总容量自动淘汰）
func (s *MediaStore) Save(name, mimeType string, data []byte, ttl time.Duration) (*MediaItem, error) {
	if len(data) == 0 {
		return nil, errors.New("文件内容为空")
	}
	if int64(len(data)) > s.maxFileBytes {
		return nil, fmt.Errorf("单文件不能超过 %s（当前 %s）", formatMediaBytes(s.maxFileBytes), formatMediaBytes(int64(len(data))))
	}
	if ttl <= 0 {
		ttl = defaultMediaTTL
	}
	if ttl < minMediaTTL || ttl > maxMediaTTL {
		return nil, errors.New("过期时间需在 5 分钟至 7 天之间")
	}

	detected := strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0])
	ext, isImg := extFromMime(detected)
	if !isImg && mimeType != "" {
		if mExt, ok := extFromMime(mimeType); ok {
			ext = mExt
			isImg = true
			detected = strings.TrimSpace(strings.Split(mimeType, ";")[0])
		}
	}
	if !isImg {
		ext = sanitizeFileExt(name)
		if m := strings.TrimSpace(strings.Split(mimeType, ";")[0]); m != "" && m != "application/octet-stream" {
			detected = m
		} else if byExt := mime.TypeByExtension(ext); byExt != "" {
			detected = strings.TrimSpace(strings.Split(byExt, ";")[0])
		}
		if detected == "" {
			detected = "application/octet-stream"
		}
		detected = resolveMediaContentType(detected, ext)
	}

	cleanName := strings.TrimSpace(filepath.Base(name))
	cleanName = strings.ReplaceAll(cleanName, "\r", "")
	cleanName = strings.ReplaceAll(cleanName, "\n", "")
	if cleanName == "" || cleanName == "." || cleanName == ".." {
		if isImg {
			cleanName = "image" + ext
		} else {
			cleanName = "file" + ext
		}
	}
	if filepath.Ext(cleanName) == "" {
		cleanName += ext
	}

	now := time.Now()
	id := newMediaID()
	item := &MediaItem{
		ID:         id,
		Name:       cleanName,
		Ext:        ext,
		MimeType:   detected,
		Size:       int64(len(data)),
		IsImage:    isImg && isInlineSafeImageMime(detected),
		CreatedAt:  now.UnixMilli(),
		ExpiresAt:  now.Add(ttl).UnixMilli(),
		TTLSeconds: int64(ttl.Seconds()),
	}
	decorateMediaURLs(item, ttl)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(s.dataPath(id, ext), data, 0600); err != nil {
		return nil, err
	}
	metaRaw, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		_ = os.Remove(s.dataPath(id, ext))
		return nil, err
	}
	if err := os.WriteFile(s.metaPath(id), metaRaw, 0600); err != nil {
		_ = os.Remove(s.dataPath(id, ext))
		return nil, err
	}
	s.enforceQuotaLocked(id)
	cp := *item
	return &cp, nil
}

func (s *MediaStore) loadMetaLocked(id string) (*MediaItem, error) {
	if !validMediaIDRe.MatchString(id) {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(s.metaPath(id))
	if err != nil {
		return nil, err
	}
	var item MediaItem
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, err
	}
	return &item, nil
}

func (s *MediaStore) removeFilesLocked(item *MediaItem) {
	if item == nil {
		return
	}
	_ = os.Remove(s.dataPath(item.ID, item.Ext))
	_ = os.Remove(s.metaPath(item.ID))
}

func (s *MediaStore) listAllLocked() []*MediaItem {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	var out []*MediaItem
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".meta.json") {
			continue
		}
		id := strings.TrimSuffix(ent.Name(), ".meta.json")
		it, err := s.loadMetaLocked(id)
		if err != nil {
			continue
		}
		out = append(out, it)
	}
	return out
}

func (s *MediaStore) enforceQuotaLocked(protectID string) {
	nowMs := time.Now().UnixMilli()
	items := s.listAllLocked()
	var active []*MediaItem
	var total int64
	for _, it := range items {
		if it.ExpiresAt > 0 && it.ExpiresAt <= nowMs {
			s.removeFilesLocked(it)
			continue
		}
		active = append(active, it)
		total += it.Size
	}
	if total <= s.maxTotalBytes {
		return
	}
	sort.Slice(active, func(i, j int) bool {
		if active[i].ExpiresAt != active[j].ExpiresAt {
			return active[i].ExpiresAt < active[j].ExpiresAt
		}
		return active[i].CreatedAt < active[j].CreatedAt
	})
	for _, it := range active {
		if total <= s.maxTotalBytes {
			break
		}
		if it.ID == protectID {
			continue
		}
		s.removeFilesLocked(it)
		total -= it.Size
	}
}

// GetOpen 读取未过期的媒体对象元数据并打开只读文件句柄
func (s *MediaStore) GetOpen(id string) (*MediaItem, *os.File, bool /*expired*/, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	it, err := s.loadMetaLocked(strings.TrimSpace(id))
	if err != nil {
		return nil, nil, false, err
	}
	if it.ExpiresAt > 0 && time.Now().UnixMilli() >= it.ExpiresAt {
		s.removeFilesLocked(it)
		return nil, nil, true, errors.New("该临时文件已过期并自动清理")
	}
	f, err := os.Open(s.dataPath(it.ID, it.Ext))
	if err != nil {
		return nil, nil, false, err
	}
	cp := *it
	return &cp, f, false, nil
}

// List 返回所有尚未过期的临时对象列表与磁盘占用统计
func (s *MediaStore) List() ([]MediaItem, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enforceQuotaLocked("")
	items := s.listAllLocked()
	sort.Slice(items, func(i, j int) bool { return items[i].CreatedAt > items[j].CreatedAt })
	out := make([]MediaItem, 0, len(items))
	var total int64
	for _, it := range items {
		out = append(out, *it)
		total += it.Size
	}
	return out, total
}

// Delete 手动删除单个临时对象
func (s *MediaStore) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	it, err := s.loadMetaLocked(strings.TrimSpace(id))
	if err != nil {
		return fmt.Errorf("未找到临时文件: %s", id)
	}
	s.removeFilesLocked(it)
	return nil
}

// StartCleaner 定期清理已过期的临时对象文件
func (s *MediaStore) StartCleaner(ctx context.Context) {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			s.enforceQuotaLocked("")
			s.mu.Unlock()
		}
	}
}

// copyWithRateLimit 按令牌桶独立限速流式写出，避免大文件下载占满小带宽服务器出口
func copyWithRateLimit(ctx context.Context, w io.Writer, r io.Reader, rateBytesPerSec, burstBytes int64) (int64, error) {
	if rateBytesPerSec <= 0 {
		return io.Copy(w, r)
	}
	if burstBytes <= 0 {
		burstBytes = 64 * 1024
	}
	chunkSize := 32 * 1024
	if int64(chunkSize) > rateBytesPerSec {
		chunkSize = int(rateBytesPerSec)
		if chunkSize < 4096 {
			chunkSize = 4096
		}
	}
	buf := make([]byte, chunkSize)
	flusher, _ := w.(http.Flusher)

	tokens := float64(burstBytes)
	maxTokens := float64(burstBytes)
	lastTick := time.Now()
	var written int64

	for {
		n, rerr := r.Read(buf)
		if n > 0 {
			now := time.Now()
			tokens += now.Sub(lastTick).Seconds() * float64(rateBytesPerSec)
			if tokens > maxTokens {
				tokens = maxTokens
			}
			lastTick = now

			if tokens < float64(n) {
				need := float64(n) - tokens
				wait := time.Duration(need / float64(rateBytesPerSec) * float64(time.Second))
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return written, ctx.Err()
				case <-timer.C:
				}
				lastTick = time.Now()
				tokens = 0
			} else {
				tokens -= float64(n)
			}

			nw, werr := w.Write(buf[:n])
			written += int64(nw)
			if flusher != nil {
				flusher.Flush()
			}
			if werr != nil {
				return written, werr
			}
		}
		if rerr == io.EOF {
			return written, nil
		}
		if rerr != nil {
			return written, rerr
		}
	}
}
