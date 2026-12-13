package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// ClientRelease 描述某一平台（macos / windows / android）的最新客户端发布包元数据
type ClientRelease struct {
	Platform  string `json:"platform"`
	Version   string `json:"version"`
	Build     int    `json:"build"`
	File      string `json:"file"`
	FileName  string `json:"fileName"`
	Size      int64  `json:"size"`
	SHA256    string `json:"sha256"`
	Notes     string `json:"notes,omitempty"`
	UpdatedAt int64  `json:"updatedAt,omitempty"`
	Download  string `json:"downloadUrl"`
}

type clientManifestEntry struct {
	Version   string `json:"version"`
	Build     int    `json:"build"`
	File      string `json:"file"`
	Notes     string `json:"notes,omitempty"`
	UpdatedAt int64  `json:"updatedAt,omitempty"`
}

type cachedDigest struct {
	size    int64
	modTime int64
	sha256  string
}

// ClientUpdateStore 管理云端三端客户端安装包与 manifest.json，支持动态校验 SHA-256 与安全流式下载
type ClientUpdateStore struct {
	dir     string
	mu      sync.Mutex
	digests map[string]cachedDigest
}

// NewClientUpdateStore 创建三端客户端更新包仓库
func NewClientUpdateStore(dir string) *ClientUpdateStore {
	return &ClientUpdateStore{
		dir:     strings.TrimSpace(dir),
		digests: make(map[string]cachedDigest),
	}
}

func normalizeClientPlatform(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "mac", "macos", "darwin", "osx":
		return "macos"
	case "win", "windows":
		return "windows"
	case "android", "apk":
		return "android"
	default:
		return ""
	}
}

// compareSemver 比较两个点分版本号，a > b 返回 1，相等返回 0，a < b 返回 -1
func compareSemver(a, b string) int {
	pa := strings.Split(strings.TrimPrefix(strings.TrimSpace(a), "v"), ".")
	pb := strings.Split(strings.TrimPrefix(strings.TrimSpace(b), "v"), ".")
	maxLen := len(pa)
	if len(pb) > maxLen {
		maxLen = len(pb)
	}
	for i := 0; i < maxLen; i++ {
		va, vb := 0, 0
		if i < len(pa) {
			va, _ = strconv.Atoi(strings.SplitN(pa[i], "-", 2)[0])
		}
		if i < len(pb) {
			vb, _ = strconv.Atoi(strings.SplitN(pb[i], "-", 2)[0])
		}
		if va != vb {
			if va > vb {
				return 1
			}
			return -1
		}
	}
	return 0
}

// HasNewerRelease 判断云端版本是否高于当前客户端版本（优先比较递增 build，其次比较语义化版本）
func HasNewerRelease(curVersion string, curBuild int, latest *ClientRelease) bool {
	if latest == nil {
		return false
	}
	if curBuild > 0 && latest.Build > 0 && latest.Build != curBuild {
		return latest.Build > curBuild
	}
	if curVersion != "" && latest.Version != "" {
		return compareSemver(latest.Version, curVersion) > 0
	}
	return latest.Build > curBuild
}

func (s *ClientUpdateStore) manifestPath() string {
	return filepath.Join(s.dir, "manifest.json")
}

func (s *ClientUpdateStore) resolveSafeFile(rel string) (string, error) {
	if s.dir == "" {
		return "", errors.New("未配置客户端更新包目录")
	}
	cleanRel := filepath.Clean(strings.TrimSpace(rel))
	if cleanRel == "" || cleanRel == "." || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
		return "", fmt.Errorf("非法更新包路径: %s", rel)
	}
	baseAbs, err := filepath.Abs(s.dir)
	if err != nil {
		return "", err
	}
	fullAbs, err := filepath.Abs(filepath.Join(baseAbs, cleanRel))
	if err != nil {
		return "", err
	}
	if fullAbs != baseAbs && !strings.HasPrefix(fullAbs, baseAbs+string(os.PathSeparator)) {
		return "", fmt.Errorf("更新包路径越界: %s", rel)
	}
	return fullAbs, nil
}

func (s *ClientUpdateStore) fileDigest(fullPath string, info os.FileInfo) (string, error) {
	s.mu.Lock()
	if c, ok := s.digests[fullPath]; ok && c.size == info.Size() && c.modTime == info.ModTime().UnixNano() {
		s.mu.Unlock()
		return c.sha256, nil
	}
	s.mu.Unlock()

	f, err := os.Open(fullPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))

	s.mu.Lock()
	s.digests[fullPath] = cachedDigest{
		size:    info.Size(),
		modTime: info.ModTime().UnixNano(),
		sha256:  sum,
	}
	s.mu.Unlock()
	return sum, nil
}

// ListAll 读取 manifest.json 并实时核验各平台安装包的大小与 SHA-256
func (s *ClientUpdateStore) ListAll() (map[string]*ClientRelease, error) {
	out := make(map[string]*ClientRelease)
	if s == nil || s.dir == "" {
		return out, nil
	}
	raw, err := os.ReadFile(s.manifestPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, fmt.Errorf("读取客户端更新清单失败: %w", err)
	}
	var entries map[string]clientManifestEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("解析客户端更新清单失败: %w", err)
	}
	for rawPlat, ent := range entries {
		plat := normalizeClientPlatform(rawPlat)
		if plat == "" || strings.TrimSpace(ent.File) == "" {
			continue
		}
		fullPath, err := s.resolveSafeFile(ent.File)
		if err != nil {
			continue
		}
		info, err := os.Stat(fullPath)
		if err != nil || info.IsDir() || info.Size() <= 0 {
			continue
		}
		sum, err := s.fileDigest(fullPath, info)
		if err != nil {
			continue
		}
		updatedAt := ent.UpdatedAt
		if updatedAt == 0 {
			updatedAt = info.ModTime().UnixMilli()
		}
		out[plat] = &ClientRelease{
			Platform:  plat,
			Version:   strings.TrimSpace(ent.Version),
			Build:     ent.Build,
			File:      ent.File,
			FileName:  filepath.Base(fullPath),
			Size:      info.Size(),
			SHA256:    sum,
			Notes:     strings.TrimSpace(ent.Notes),
			UpdatedAt: updatedAt,
			Download:  "/hub/api/updates/download/" + plat,
		}
	}
	return out, nil
}

// OpenPlatformPackage 打开指定平台的安装包文件句柄及校验元数据
func (s *ClientUpdateStore) OpenPlatformPackage(rawPlatform string) (*ClientRelease, *os.File, error) {
	plat := normalizeClientPlatform(rawPlatform)
	if plat == "" {
		return nil, nil, fmt.Errorf("不支持的客户端平台: %s", rawPlatform)
	}
	all, err := s.ListAll()
	if err != nil {
		return nil, nil, err
	}
	rel, ok := all[plat]
	if !ok {
		return nil, nil, fmt.Errorf("云端尚未发布 %s 客户端安装包", plat)
	}
	fullPath, err := s.resolveSafeFile(rel.File)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, nil, err
	}
	return rel, f, nil
}

// HandleCheck 处理 GET /hub/api/updates/check
func (s *ClientUpdateStore) HandleCheck(w http.ResponseWriter, r *http.Request) {
	all, err := s.ListAll()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	rawPlat := strings.TrimSpace(r.URL.Query().Get("platform"))
	plat := normalizeClientPlatform(rawPlat)
	curVer := strings.TrimSpace(r.URL.Query().Get("version"))
	curBuild, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("build")))

	var latest *ClientRelease
	hasUpdate := false
	if plat != "" {
		latest = all[plat]
		hasUpdate = HasNewerRelease(curVer, curBuild, latest)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"platform":       plat,
		"currentVersion": curVer,
		"currentBuild":   curBuild,
		"hasUpdate":      hasUpdate,
		"latest":         latest,
		"releases":       all,
	})
}

// HandleDownload 处理 GET /hub/api/updates/download/{platform}
func (s *ClientUpdateStore) HandleDownload(w http.ResponseWriter, r *http.Request) {
	plat := r.PathValue("platform")
	rel, f, err := s.OpenPlatformPackage(plat)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
		return
	}
	defer f.Close()

	ctype := "application/octet-stream"
	switch strings.ToLower(filepath.Ext(rel.FileName)) {
	case ".apk":
		ctype = "application/vnd.android.package-archive"
	case ".zip":
		ctype = "application/zip"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.FormatInt(rel.Size, 10))
	w.Header().Set("X-Content-SHA256", rel.SHA256)
	w.Header().Set("X-Client-Version", rel.Version)
	w.Header().Set("X-Client-Build", strconv.Itoa(rel.Build))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, rel.FileName, url.PathEscape(rel.FileName)))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, f)
}
