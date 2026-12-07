package main

import (
	"bufio"
	"bytes"
	"context"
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

// ProjectAgentRule 表示从目标工作目录自动探测并读取到的项目级 Agent 规则文件（AGENTS.md / Agent.md）
type ProjectAgentRule struct {
	Found     bool   `json:"found"`
	NodeID    string `json:"nodeId"`
	Dir       string `json:"dir"`
	FileName  string `json:"fileName,omitempty"`
	FilePath  string `json:"filePath,omitempty"`
	Content   string `json:"content,omitempty"`
	Hash      string `json:"hash,omitempty"`
	Source    string `json:"source,omitempty"` // local | rdp | mcp
	Truncated bool   `json:"truncated,omitempty"`
	Error     string `json:"error,omitempty"`
}

const maxAgentMDBytes = 24 * 1024

func agentMDPriority(name string) int {
	switch name {
	case "AGENTS.md":
		return 1
	case "AGENT.md":
		return 2
	case "Agent.md":
		return 3
	}
	if strings.EqualFold(name, "AGENTS.md") {
		return 4
	}
	if strings.EqualFold(name, "AGENT.md") {
		return 5
	}
	return 0
}

func stripDesktopCommanderHeader(raw string) string {
	// desktop-commander read_file 会在正文前加一行 "[Reading N lines ...]" 提示头，剥离后还原纯文件内容
	if strings.HasPrefix(raw, "[Reading ") {
		if idx := strings.IndexByte(raw, '\n'); idx >= 0 {
			rest := raw[idx+1:]
			if strings.HasPrefix(rest, "\r\n") {
				rest = rest[2:]
			} else if strings.HasPrefix(rest, "\n") {
				rest = rest[1:]
			}
			return rest
		}
	}
	return raw
}

func finalizeAgentRule(nodeID, dir, fileName, filePath, source string, rawBytes []byte) ProjectAgentRule {
	truncated := false
	if len(rawBytes) > maxAgentMDBytes {
		rawBytes = rawBytes[:maxAgentMDBytes]
		truncated = true
	}
	content := strings.TrimPrefix(string(rawBytes), "\uFEFF")
	content = strings.TrimSpace(content)
	if content == "" {
		return ProjectAgentRule{Found: false, NodeID: nodeID, Dir: dir, Source: source}
	}
	sum := sha256.Sum256([]byte(content))
	if truncated {
		content += "\n\n[注：该规则文件超过 24KB，已自动截断尾部内容]"
	}
	return ProjectAgentRule{
		Found:     true,
		NodeID:    nodeID,
		Dir:       dir,
		FileName:  fileName,
		FilePath:  filePath,
		Content:   content,
		Hash:      hex.EncodeToString(sum[:8]),
		Source:    source,
		Truncated: truncated,
	}
}

// ReadProjectAgentMD 自动探测并读取目标电脑指定工作目录下的 AGENTS.md / Agent.md
// 优先走本机读取（云端）或极速 RDP 文件通道（~15ms），RDP 离线时自动回退至 desktop-commander MCP
func (m *NodeManager) ReadProjectAgentMD(ctx context.Context, nodeID, projectDir string) ProjectAgentRule {
	dir := strings.TrimSpace(projectDir)
	base := ProjectAgentRule{Found: false, NodeID: nodeID, Dir: dir}
	cfg, ok := m.FindNode(nodeID)
	if !ok || dir == "" || isBlockedCloudPath(dir) {
		return base
	}

	// 1. 腾讯云本机目录直接读盘
	if !cfg.HasLocalMCP {
		entries, err := os.ReadDir(dir)
		if err != nil {
			base.Error = err.Error()
			return base
		}
		bestName := ""
		bestPrio := 999
		for _, e := range entries {
			prio := agentMDPriority(e.Name())
			if prio == 0 || prio >= bestPrio {
				continue
			}
			full := filepath.Join(dir, e.Name())
			if st, serr := os.Stat(full); serr == nil && !st.IsDir() {
				bestPrio = prio
				bestName = e.Name()
			}
		}
		if bestName == "" {
			base.Source = "local"
			return base
		}
		full := filepath.Join(dir, bestName)
		fp, err := os.Open(full)
		if err != nil {
			base.Error = err.Error()
			return base
		}
		defer fp.Close()
		data, err := io.ReadAll(io.LimitReader(fp, maxAgentMDBytes+1))
		if err != nil {
			base.Error = err.Error()
			return base
		}
		return finalizeAgentRule(nodeID, dir, bestName, full, "local", data)
	}

	if cfg.Token == "" {
		return base
	}

	// 2. 远端节点优先走 RDP 文件接口（单次 HTTP 往返，极低延迟）
	if cfg.SupportsRDP && cfg.RDPURL != "" {
		if rule, handled := m.readAgentMDViaRDP(ctx, cfg, dir); handled {
			return rule
		}
	}

	// 3. RDP 离线或未部署时，走 desktop-commander MCP 兜底读取
	if cfg.BaseURL != "" {
		return m.readAgentMDViaMCP(ctx, cfg, dir)
	}
	return base
}

func (m *NodeManager) readAgentMDViaRDP(ctx context.Context, cfg NodeConfig, dir string) (ProjectAgentRule, bool) {
	listCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
	defer cancel()
	listURL := fmt.Sprintf("%s/rdp/files/list?path=%s", cfg.RDPURL, url.QueryEscape(dir))
	req, err := http.NewRequestWithContext(listCtx, http.MethodGet, listURL, nil)
	if err != nil {
		return ProjectAgentRule{}, false
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := m.httpCli.Do(req)
	if err != nil {
		return ProjectAgentRule{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return ProjectAgentRule{}, false
	}
	var listed struct {
		OK      bool `json:"ok"`
		Entries []struct {
			Name  string `json:"name"`
			Path  string `json:"path"`
			IsDir bool   `json:"isDir"`
		} `json:"entries"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&listed); err != nil {
		return ProjectAgentRule{}, false
	}
	bestName := ""
	bestPath := ""
	bestPrio := 999
	for _, e := range listed.Entries {
		if e.IsDir {
			continue
		}
		prio := agentMDPriority(e.Name)
		if prio > 0 && prio < bestPrio {
			bestPrio = prio
			bestName = e.Name
			bestPath = e.Path
		}
	}
	if bestName == "" {
		return ProjectAgentRule{Found: false, NodeID: cfg.ID, Dir: dir, Source: "rdp"}, true
	}
	if bestPath == "" {
		bestPath = joinRemotePath(cfg.OS, dir, bestName)
	}

	dlCtx, dlCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer dlCancel()
	dlURL := fmt.Sprintf("%s/rdp/files/download?path=%s", cfg.RDPURL, url.QueryEscape(bestPath))
	dreq, err := http.NewRequestWithContext(dlCtx, http.MethodGet, dlURL, nil)
	if err != nil {
		return ProjectAgentRule{}, false
	}
	dreq.Header.Set("Authorization", "Bearer "+cfg.Token)
	dresp, err := m.httpCli.Do(dreq)
	if err != nil {
		return ProjectAgentRule{}, false
	}
	defer dresp.Body.Close()
	if dresp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(dresp.Body, 4096))
		return ProjectAgentRule{}, false
	}
	data, err := io.ReadAll(io.LimitReader(dresp.Body, maxAgentMDBytes+1))
	if err != nil {
		return ProjectAgentRule{}, false
	}
	return finalizeAgentRule(cfg.ID, dir, bestName, bestPath, "rdp", data), true
}

func (m *NodeManager) readAgentMDViaMCP(ctx context.Context, cfg NodeConfig, dir string) ProjectAgentRule {
	base := ProjectAgentRule{Found: false, NodeID: cfg.ID, Dir: dir, Source: "mcp"}
	mcpCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	rawList, err := m.callDesktopCommanderTool(mcpCtx, cfg, "list_directory", map[string]any{
		"path":  dir,
		"depth": 1,
	})
	if err != nil {
		base.Error = err.Error()
		return base
	}
	bestName := ""
	bestPrio := 999
	for _, line := range strings.Split(rawList, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[FILE]") {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(line, "[FILE]"))
		prio := agentMDPriority(name)
		if prio > 0 && prio < bestPrio {
			bestPrio = prio
			bestName = name
		}
	}
	if bestName == "" {
		return base
	}
	fullPath := joinRemotePath(cfg.OS, dir, bestName)
	rawFile, err := m.callDesktopCommanderTool(mcpCtx, cfg, "read_file", map[string]any{
		"path":   fullPath,
		"offset": 0,
		"length": 450,
	})
	if err != nil {
		base.Error = err.Error()
		return base
	}
	clean := stripDesktopCommanderHeader(rawFile)
	return finalizeAgentRule(cfg.ID, dir, bestName, fullPath, "mcp", []byte(clean))
}

func (m *NodeManager) callDesktopCommanderListDir(ctx context.Context, cfg NodeConfig, dirPath string) (string, error) {
	return m.callDesktopCommanderTool(ctx, cfg, "list_directory", map[string]any{
		"path":  dirPath,
		"depth": 1,
	})
}

func (m *NodeManager) callDesktopCommanderTool(ctx context.Context, cfg NodeConfig, toolName string, arguments map[string]any) (string, error) {
	endpoint := cfg.BaseURL + "/desktop-commander/mcp"
	callRPC := func(payload any) ([]byte, error) {
		b, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(b))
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
			"name":      toolName,
			"arguments": arguments,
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
		return "", fmt.Errorf("解析 MCP 返回失败: %w", err)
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
