package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// NodeConfig 定义终端机器的连接配置
type NodeConfig struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	OS          string `json:"os"`
	DefaultDir  string `json:"defaultDir"`
	BaseURL     string `json:"-"` // http://127.0.0.1:18101
	RDPURL      string `json:"-"` // http://127.0.0.1:18201
	Token       string `json:"-"`
	HasLocalMCP bool   `json:"hasLocalMcp"`
	SupportsRDP bool   `json:"supportsRdp"`
}

// NodeStatus 表示终端机器实时探测状态
type NodeStatus struct {
	NodeConfig
	Online      bool   `json:"online"`
	RDPOnline   bool   `json:"rdpOnline"`
	LatencyMs   int64  `json:"latencyMs,omitempty"`
	ServerCount int    `json:"serverCount,omitempty"`
	StatusText  string `json:"statusText"`
}

// DirEntry 表示远端机器上的目录项
type DirEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// FavoriteProject 表示收藏的常用电脑+项目路径
type FavoriteProject struct {
	ID         string `json:"id"`
	NodeID     string `json:"nodeId"`
	ProjectDir string `json:"projectDir"`
	Label      string `json:"label"`
}

// NodeManager 管理所有受控机器、目录浏览和常用项目收藏
type NodeManager struct {
	nodes    []NodeConfig
	favPath  string
	favMu    sync.Mutex
	httpCli  *http.Client
}

func envDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// NewNodeManager 初始化设备清单（支持通过环境变量覆盖节点名称、默认工作目录与隧道地址）
func NewNodeManager(macToken, winToken, favPath string) *NodeManager {
	return &NodeManager{
		nodes: []NodeConfig{
			{
				ID:          "mac",
				Name:        envDefault("MAC_NODE_NAME", "Mac Node"),
				OS:          "macos",
				DefaultDir:  envDefault("MAC_NODE_DIR", "/workspace/mac"),
				BaseURL:     envDefault("MAC_NODE_URL", "http://127.0.0.1:18101"),
				RDPURL:      envDefault("MAC_RDP_URL", "http://127.0.0.1:18201"),
				Token:       macToken,
				HasLocalMCP: true,
				SupportsRDP: true,
			},
			{
				ID:          "win",
				Name:        envDefault("WIN_NODE_NAME", "Windows Node"),
				OS:          "windows",
				DefaultDir:  envDefault("WIN_NODE_DIR", "C:\\workspace"),
				BaseURL:     envDefault("WIN_NODE_URL", "http://127.0.0.1:18102"),
				RDPURL:      envDefault("WIN_RDP_URL", "http://127.0.0.1:18202"),
				Token:       winToken,
				HasLocalMCP: true,
				SupportsRDP: true,
			},
			{
				ID:          "cloud",
				Name:        envDefault("CLOUD_NODE_NAME", "Linux Server"),
				OS:          "linux",
				DefaultDir:  envDefault("CLOUD_NODE_DIR", "/opt/meshpilot/workspace"),
				HasLocalMCP: false,
				SupportsRDP: false,
			},
		},
		favPath: favPath,
		httpCli: &http.Client{Timeout: 8 * time.Second},
	}
}

// FindNode 按 ID 查找节点配置
func (m *NodeManager) FindNode(id string) (NodeConfig, bool) {
	for _, n := range m.nodes {
		if n.ID == id {
			return n, true
		}
	}
	return NodeConfig{}, false
}

// ProbeAll 并发探测各终端在线状态，不隐瞒故障
func (m *NodeManager) ProbeAll(ctx context.Context) []NodeStatus {
	res := make([]NodeStatus, len(m.nodes))
	var wg sync.WaitGroup
	for i, n := range m.nodes {
		wg.Add(1)
		go func(idx int, cfg NodeConfig) {
			defer wg.Done()
			st := NodeStatus{NodeConfig: cfg}
			if !cfg.HasLocalMCP {
				st.Online = true
				st.StatusText = "云端主机在线"
				res[idx] = st
				return
			}
			if cfg.Token == "" {
				st.Online = false
				st.StatusText = "未配置节点令牌"
				res[idx] = st
				return
			}
			// 同步探测远程桌面隧道健康状态（不影响主 MCP 状态判断）
			if cfg.SupportsRDP && cfg.RDPURL != "" {
				rdpCtx, rdpCancel := context.WithTimeout(ctx, 1200*time.Millisecond)
				rreq, _ := http.NewRequestWithContext(rdpCtx, http.MethodGet, cfg.RDPURL+"/_health", nil)
				if rresp, rerr := m.httpCli.Do(rreq); rerr == nil {
					_, _ = io.Copy(io.Discard, io.LimitReader(rresp.Body, 512))
					rresp.Body.Close()
					st.RDPOnline = (rresp.StatusCode == http.StatusOK)
				}
				rdpCancel()
			}
			start := time.Now()
			reqCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			defer cancel()
			req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, cfg.BaseURL+"/_readyz", nil)
			resp, err := m.httpCli.Do(req)
			if err != nil {
				st.Online = false
				st.StatusText = "离线（隧道未连接）"
				res[idx] = st
				return
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			st.LatencyMs = time.Since(start).Milliseconds()
			var r struct {
				Status      string   `json:"status"`
				ServerCount int      `json:"serverCount"`
				Unhealthy   []string `json:"unhealthy"`
			}
			_ = json.Unmarshal(body, &r)
			st.ServerCount = r.ServerCount
			if resp.StatusCode == http.StatusOK && r.Status == "ok" {
				st.Online = true
				st.StatusText = fmt.Sprintf("在线 · %d 个能力", r.ServerCount)
			} else if resp.StatusCode == http.StatusServiceUnavailable && r.Status == "degraded" {
				st.Online = true
				st.StatusText = fmt.Sprintf("部分异常 (%s)", strings.Join(r.Unhealthy, ","))
			} else {
				st.Online = false
				st.StatusText = fmt.Sprintf("异常 HTTP %d", resp.StatusCode)
			}
			res[idx] = st
		}(i, n)
	}
	wg.Wait()
	return res
}

// isBlockedCloudPath 硬编码拦截云盘按需占位目录，防止触发大体积云端下载
func isBlockedCloudPath(p string) bool {
	norm := strings.ToLower(strings.ReplaceAll(p, "\\", "/"))
	blocked := []string{
		"library/cloudstorage",
		"library/mobile documents",
		"/onedrive",
		"/icloud",
	}
	for _, b := range blocked {
		if strings.Contains(norm, b) {
			return true
		}
	}
	return false
}

// ListDirs 通过目标电脑的 desktop-commander MCP 列出子目录（仅返回目录）
func (m *NodeManager) ListDirs(ctx context.Context, nodeID, reqPath string) (string, string, []DirEntry, error) {
	cfg, ok := m.FindNode(nodeID)
	if !ok {
		return "", "", nil, fmt.Errorf("未知设备: %s", nodeID)
	}
	target := strings.TrimSpace(reqPath)
	if target == "" {
		target = cfg.DefaultDir
	}
	if isBlockedCloudPath(target) {
		return "", "", nil, errors.New("已禁止扫描 OneDrive / iCloud 云盘按需占位目录")
	}

	if !cfg.HasLocalMCP {
		// 仅列出腾讯云本地目录
		entries, err := os.ReadDir(target)
		if err != nil {
			return "", "", nil, err
		}
		var dirs []DirEntry
		for _, e := range entries {
			if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
				dirs = append(dirs, DirEntry{Name: e.Name(), Path: filepath.Join(target, e.Name())})
			}
		}
		sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
		parent := filepath.Dir(target)
		return target, parent, dirs, nil
	}

	if cfg.Token == "" {
		return "", "", nil, errors.New("目标设备未配置访问令牌")
	}
	rawText, err := m.callDesktopCommanderListDir(ctx, cfg, target)
	if err != nil {
		return "", "", nil, err
	}

	var dirs []DirEntry
	for _, line := range strings.Split(rawText, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[DIR]") {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(line, "[DIR]"))
		if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
			continue
		}
		full := joinRemotePath(cfg.OS, target, name)
		if isBlockedCloudPath(full) {
			continue
		}
		dirs = append(dirs, DirEntry{Name: name, Path: full})
	}
	sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
	parent := parentRemotePath(cfg.OS, target)
	return target, parent, dirs, nil
}

func joinRemotePath(osType, base, name string) string {
	if osType == "windows" {
		b := strings.TrimRight(strings.ReplaceAll(base, "/", "\\"), "\\")
		if len(b) == 2 && b[1] == ':' {
			return b + "\\" + name
		}
		return b + "\\" + name
	}
	b := strings.TrimRight(base, "/")
	if b == "" {
		return "/" + name
	}
	return b + "/" + name
}

func parentRemotePath(osType, p string) string {
	if osType == "windows" {
		clean := strings.TrimRight(strings.ReplaceAll(p, "/", "\\"), "\\")
		if len(clean) <= 2 {
			return clean + "\\"
		}
		idx := strings.LastIndex(clean, "\\")
		if idx <= 2 {
			if len(clean) >= 2 && clean[1] == ':' {
				return clean[:2] + "\\"
			}
			return clean
		}
		return clean[:idx]
	}
	clean := strings.TrimRight(p, "/")
	if clean == "" {
		return "/"
	}
	idx := strings.LastIndex(clean, "/")
	if idx <= 0 {
		return "/"
	}
	return clean[:idx]
}

func (m *NodeManager) callDesktopCommanderListDir(ctx context.Context, cfg NodeConfig, dirPath string) (string, error) {
	url := cfg.BaseURL + "/desktop-commander/mcp"
	callRPC := func(payload any) ([]byte, error) {
		b, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := m.httpCli.Do(req)
		if err != nil {
			return nil, fmt.Errorf("设备 %s 离线或不可达: %w", cfg.Name, err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("设备 %s 返回 HTTP %d: %s", cfg.Name, resp.StatusCode, strings.TrimSpace(string(body)))
		}
		// 兼容 JSON 与 text/event-stream 响应
		ct := resp.Header.Get("Content-Type")
		if strings.Contains(ct, "text/event-stream") || bytes.HasPrefix(bytes.TrimSpace(body), []byte("event:")) || bytes.HasPrefix(bytes.TrimSpace(body), []byte("data:")) {
			sc := bufio.NewScanner(bytes.NewReader(body))
			var lastData string
			for sc.Scan() {
				ln := sc.Text()
				if strings.HasPrefix(ln, "data:") {
					lastData = strings.TrimSpace(strings.TrimPrefix(ln, "data:"))
				}
			}
			if lastData != "" {
				return []byte(lastData), nil
			}
		}
		return body, nil
	}

	if _, err := callRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "agenthub", "version": "1.0"},
		},
	}); err != nil {
		return "", err
	}

	raw, err := callRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "list_directory",
			"arguments": map[string]any{
				"path":  dirPath,
				"depth": 1,
			},
		},
	})
	if err != nil {
		return "", err
	}
	var rpcResp struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &rpcResp); err != nil {
		return "", fmt.Errorf("解析目录返回失败: %w", err)
	}
	if rpcResp.Error != nil {
		return "", errors.New(rpcResp.Error.Message)
	}
	var sb strings.Builder
	for _, c := range rpcResp.Result.Content {
		if c.Type == "text" {
			sb.WriteString(c.Text)
		}
	}
	if rpcResp.Result.IsError {
		return "", errors.New(strings.TrimSpace(sb.String()))
	}
	return sb.String(), nil
}

// ListFavorites 读取常用项目收藏
func (m *NodeManager) ListFavorites() ([]FavoriteProject, error) {
	m.favMu.Lock()
	defer m.favMu.Unlock()
	b, err := os.ReadFile(m.favPath)
	if errors.Is(err, os.ErrNotExist) {
		return []FavoriteProject{}, nil
	}
	if err != nil {
		return nil, err
	}
	var list []FavoriteProject
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	return list, nil
}

// AddFavorite 新增或更新收藏项
func (m *NodeManager) AddFavorite(nodeID, projectDir, label string) ([]FavoriteProject, error) {
	if _, ok := m.FindNode(nodeID); !ok {
		return nil, fmt.Errorf("未知设备: %s", nodeID)
	}
	projectDir = strings.TrimSpace(projectDir)
	if projectDir == "" {
		return nil, errors.New("项目路径不能为空")
	}
	if isBlockedCloudPath(projectDir) {
		return nil, errors.New("禁止收藏云盘按需占位目录")
	}
	if label == "" {
		norm := strings.TrimRight(strings.ReplaceAll(projectDir, "\\", "/"), "/")
		parts := strings.Split(norm, "/")
		label = parts[len(parts)-1]
		if label == "" {
			label = projectDir
		}
	}

	m.favMu.Lock()
	defer m.favMu.Unlock()
	var list []FavoriteProject
	if b, err := os.ReadFile(m.favPath); err == nil {
		_ = json.Unmarshal(b, &list)
	}
	id := fmt.Sprintf("%s:%s", nodeID, projectDir)
	for i := range list {
		if list[i].ID == id {
			list[i].Label = label
			return list, m.saveFavoritesLocked(list)
		}
	}
	list = append([]FavoriteProject{{
		ID:         id,
		NodeID:     nodeID,
		ProjectDir: projectDir,
		Label:      label,
	}}, list...)
	return list, m.saveFavoritesLocked(list)
}

// RemoveFavorite 删除收藏项
func (m *NodeManager) RemoveFavorite(id string) ([]FavoriteProject, error) {
	m.favMu.Lock()
	defer m.favMu.Unlock()
	var list []FavoriteProject
	if b, err := os.ReadFile(m.favPath); err == nil {
		_ = json.Unmarshal(b, &list)
	}
	out := make([]FavoriteProject, 0, len(list))
	for _, it := range list {
		if it.ID != id {
			out = append(out, it)
		}
	}
	return out, m.saveFavoritesLocked(out)
}

func (m *NodeManager) saveFavoritesLocked(list []FavoriteProject) error {
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(m.favPath, b, 0600)
}
