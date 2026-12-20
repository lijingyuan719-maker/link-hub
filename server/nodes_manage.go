package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	nodeIDValidRe      = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	nodeIDUnsafeCharRe = regexp.MustCompile(`[^a-z0-9-]+`)
)

// nodeDiskRecord 用于持久化到 hub-nodes.json（包含敏感令牌与隧道地址，文件权限 0600）
type nodeDiskRecord struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Aliases     []string `json:"aliases,omitempty"`
	OS          string   `json:"os"`
	DefaultDir  string   `json:"defaultDir"`
	BaseURL     string   `json:"baseUrl,omitempty"`
	RDPURL      string   `json:"rdpUrl,omitempty"`
	Token       string   `json:"token,omitempty"`
	MCPPrefix   string   `json:"mcpPrefix,omitempty"`
	HasLocalMCP bool     `json:"hasLocalMcp"`
	SupportsRDP bool     `json:"supportsRdp"`
	BuiltIn     bool     `json:"builtIn,omitempty"`
	Notes       string   `json:"notes,omitempty"`
}

// NodeCreateInput 新增自定义设备的请求体
type NodeCreateInput struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Aliases     []string `json:"aliases"`
	OS          string   `json:"os"`
	DefaultDir  string   `json:"defaultDir"`
	Notes       string   `json:"notes"`
	HasLocalMCP *bool    `json:"hasLocalMcp,omitempty"`
	SupportsRDP *bool    `json:"supportsRdp,omitempty"`
	MCPPort     int      `json:"mcpPort,omitempty"`
	RDPPort     int      `json:"rdpPort,omitempty"`
	Token       string   `json:"token,omitempty"`
}

// NodeUpdateInput 编辑/重命名设备的请求体
type NodeUpdateInput struct {
	Name        *string   `json:"name,omitempty"`
	Aliases     *[]string `json:"aliases,omitempty"`
	OS          *string   `json:"os,omitempty"`
	DefaultDir  *string   `json:"defaultDir,omitempty"`
	Notes       *string   `json:"notes,omitempty"`
	HasLocalMCP *bool     `json:"hasLocalMcp,omitempty"`
	SupportsRDP *bool     `json:"supportsRdp,omitempty"`
	MCPPort     *int      `json:"mcpPort,omitempty"`
	RDPPort     *int      `json:"rdpPort,omitempty"`
	RotateToken bool      `json:"rotateToken,omitempty"`
}

// NodeSetupBundle 返回给前端或用户的设备接入配置模板（含端口、令牌与客户端 JSON）
type NodeSetupBundle struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	OS           string   `json:"os"`
	MCPPrefix    string   `json:"mcpPrefix,omitempty"`
	MCPPort      int      `json:"mcpPort,omitempty"`
	RDPPort      int      `json:"rdpPort,omitempty"`
	Token        string   `json:"token,omitempty"`
	HasLocalMCP  bool     `json:"hasLocalMcp"`
	SupportsRDP  bool     `json:"supportsRdp"`
	AgyMCPSynced bool     `json:"agyMcpSynced"`
	AgyMCPNote   string   `json:"agyMcpNote,omitempty"`
	MCPServers   []string `json:"mcpServers,omitempty"`
	SSHForwards  []string `json:"sshForwards,omitempty"`
	NodeJSON     string   `json:"nodeJson,omitempty"`
	MCPProxyJSON string   `json:"mcpProxyJson,omitempty"`
	SSHCommand   string   `json:"sshCommand,omitempty"`
}

// mcpServicesForOS 返回指定操作系统对应的标准 MCP 能力后缀与路径
func mcpServicesForOS(osType string) [][2]string {
	switch normalizeNodeOS(osType) {
	case "macos":
		return [][2]string{
			{"desktop", "desktop-commander"},
			{"peekaboo", "peekaboo"},
			{"chrome", "chrome-devtools"},
		}
	case "windows":
		return [][2]string{
			{"desktop", "desktop-commander"},
			{"gui", "agent-desktop"},
			{"chrome", "chrome-devtools"},
		}
	default:
		return [][2]string{
			{"desktop", "desktop-commander"},
			{"chrome", "chrome-devtools"},
		}
	}
}

// normalizeNodeOS 将各种系统写法归一化为 macos / windows / linux
func normalizeNodeOS(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "mac", "macos", "darwin", "osx":
		return "macos"
	case "win", "windows", "win32", "win64":
		return "windows"
	case "linux", "ubuntu", "debian", "centos", "rhel":
		return "linux"
	default:
		return ""
	}
}

// sanitizeNodeID 将输入清洗为合法的节点 ID（仅小写字母、数字与连字符）
func sanitizeNodeID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, "_", "-")
	s = strings.ReplaceAll(s, " ", "-")
	s = nodeIDUnsafeCharRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if len(s) > 32 {
		s = strings.TrimRight(s[:32], "-")
	}
	if !nodeIDValidRe.MatchString(s) {
		return ""
	}
	return s
}

func normalizeNodeAliases(in []string, name, id string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]struct{}{
		strings.ToLower(strings.TrimSpace(name)): {},
		strings.ToLower(strings.TrimSpace(id)):   {},
	}
	out := make([]string, 0, len(in))
	for _, raw := range in {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '，' || r == ';' || r == '；' || r == '\n'
		}) {
			t := strings.TrimSpace(part)
			if t == "" {
				continue
			}
			key := strings.ToLower(t)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			out = append(out, t)
			if len(out) >= 12 {
				return out
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func generateNodeToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func defaultDirForOS(osType string) string {
	switch normalizeNodeOS(osType) {
	case "windows":
		return "C:\\Users"
	case "macos":
		return "/Users"
	default:
		return "/root"
	}
}

func enrichNodePorts(cfg *NodeConfig) {
	if cfg.HasLocalMCP {
		if cfg.MCPPort <= 0 {
			cfg.MCPPort = loopbackPortFromURL(cfg.BaseURL)
		}
		if cfg.MCPPort > 0 && strings.TrimSpace(cfg.BaseURL) == "" {
			cfg.BaseURL = fmt.Sprintf("http://127.0.0.1:%d", cfg.MCPPort)
		}
		if strings.TrimSpace(cfg.MCPPrefix) == "" {
			cfg.MCPPrefix = cfg.EffectiveMCPPrefix()
		}
	} else {
		cfg.BaseURL = ""
		cfg.MCPPort = 0
		cfg.MCPPrefix = ""
	}
	if cfg.SupportsRDP {
		if cfg.RDPPort <= 0 {
			cfg.RDPPort = loopbackPortFromURL(cfg.RDPURL)
		}
		if cfg.RDPPort > 0 && strings.TrimSpace(cfg.RDPURL) == "" {
			cfg.RDPURL = fmt.Sprintf("http://127.0.0.1:%d", cfg.RDPPort)
		}
	} else {
		cfg.RDPURL = ""
		cfg.RDPPort = 0
	}
}

func toDiskRecord(n NodeConfig) nodeDiskRecord {
	return nodeDiskRecord{
		ID:          n.ID,
		Name:        n.Name,
		Aliases:     append([]string(nil), n.Aliases...),
		OS:          n.OS,
		DefaultDir:  n.DefaultDir,
		BaseURL:     n.BaseURL,
		RDPURL:      n.RDPURL,
		Token:       n.Token,
		MCPPrefix:   n.MCPPrefix,
		HasLocalMCP: n.HasLocalMCP,
		SupportsRDP: n.SupportsRDP,
		BuiltIn:     n.BuiltIn,
		Notes:       n.Notes,
	}
}

func fromDiskRecord(r nodeDiskRecord) NodeConfig {
	osType := normalizeNodeOS(r.OS)
	if osType == "" {
		osType = "linux"
	}
	n := NodeConfig{
		ID:          strings.ToLower(strings.TrimSpace(r.ID)),
		Name:        strings.TrimSpace(r.Name),
		Aliases:     normalizeNodeAliases(r.Aliases, r.Name, r.ID),
		OS:          osType,
		DefaultDir:  strings.TrimSpace(r.DefaultDir),
		BaseURL:     strings.TrimSpace(r.BaseURL),
		RDPURL:      strings.TrimSpace(r.RDPURL),
		Token:       strings.TrimSpace(r.Token),
		MCPPrefix:   strings.TrimSpace(r.MCPPrefix),
		HasLocalMCP: r.HasLocalMCP,
		SupportsRDP: r.SupportsRDP,
		BuiltIn:     r.BuiltIn,
		Notes:       strings.TrimSpace(r.Notes),
	}
	if n.Name == "" {
		n.Name = n.ID
	}
	enrichNodePorts(&n)
	return n
}

// ConfigurePersistence 启用 hub-nodes.json 持久化与可选的 agy mcp_config.json 自动同步
func (m *NodeManager) ConfigurePersistence(nodesPath, agyMCPConfigPath string) error {
	m.mu.Lock()
	m.nodesPath = strings.TrimSpace(nodesPath)
	m.agyMCPConfigPath = strings.TrimSpace(agyMCPConfigPath)

	defaults := make(map[string]NodeConfig, len(m.nodes))
	for _, n := range m.nodes {
		defaults[n.ID] = n
	}

	if m.nodesPath != "" {
		raw, err := os.ReadFile(m.nodesPath)
		if err == nil {
			var disk []nodeDiskRecord
			if uerr := json.Unmarshal(raw, &disk); uerr != nil {
				m.mu.Unlock()
				return fmt.Errorf("解析设备配置文件 %s 失败: %w", m.nodesPath, uerr)
			}
			loaded := make([]NodeConfig, 0, len(disk)+1)
			seen := make(map[string]bool)
			for _, rec := range disk {
				cfg := fromDiskRecord(rec)
				if cfg.ID == "" || seen[cfg.ID] {
					continue
				}
				seen[cfg.ID] = true
				// 兼容环境变量：若磁盘记录缺省 token，从启动环境补齐
				if def, ok := defaults[cfg.ID]; ok {
					if cfg.Token == "" && def.Token != "" {
						cfg.Token = def.Token
					}
					if cfg.ID == "mac" || cfg.ID == "win" || cfg.ID == "cloud" {
						cfg.BuiltIn = true
					}
				}
				loaded = append(loaded, cfg)
			}
			// 兜底保留 cloud 节点，避免云端本机任务找不到归属
			if !seen["cloud"] {
				if def, ok := defaults["cloud"]; ok {
					loaded = append(loaded, def)
				}
			}
			if len(loaded) > 0 {
				m.nodes = loaded
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			m.mu.Unlock()
			return fmt.Errorf("读取设备配置文件 %s 失败: %w", m.nodesPath, err)
		}
		// 无论首次引导还是加载完成，都写回规范化版本，供云端 CLI（link-snap/link-media）直接读取
		if serr := m.saveNodesLocked(); serr != nil {
			m.mu.Unlock()
			return serr
		}
	}
	snapshot := make([]NodeConfig, len(m.nodes))
	copy(snapshot, m.nodes)
	m.mu.Unlock()

	if m.agyMCPConfigPath != "" {
		if _, err := m.syncAgyMCPConfig(nil, snapshot); err != nil {
			log.Printf("[nodes] 启动同步 agy MCP 配置失败（已保留原配置）: %v", err)
		}
	}
	return nil
}

func (m *NodeManager) saveNodesLocked() error {
	if m.nodesPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(m.nodesPath), 0700); err != nil {
		return err
	}
	recs := make([]nodeDiskRecord, 0, len(m.nodes))
	for _, n := range m.nodes {
		recs = append(recs, toDiskRecord(n))
	}
	data, err := json.MarshalIndent(recs, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.nodesPath + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, m.nodesPath)
}

func (m *NodeManager) allocatePortsLocked(excludeID string, wantMCP, wantRDP int, needMCP, needRDP bool) (int, int, error) {
	used := make(map[int]string)
	for _, n := range m.nodes {
		if n.ID == excludeID {
			continue
		}
		if p := loopbackPortFromURL(n.BaseURL); p > 0 {
			used[p] = n.ID
		}
		if p := loopbackPortFromURL(n.RDPURL); p > 0 {
			used[p] = n.ID
		}
	}

	mcpPort := 0
	rdpPort := 0
	if needMCP {
		if wantMCP > 0 {
			if wantMCP <= 1024 || wantMCP > 65535 {
				return 0, 0, fmt.Errorf("MCP 端口超出有效范围 (1025-65535): %d", wantMCP)
			}
			if owner, clash := used[wantMCP]; clash {
				return 0, 0, fmt.Errorf("MCP 端口 %d 已被设备 %s 占用", wantMCP, owner)
			}
			mcpPort = wantMCP
		}
	}
	if needRDP {
		if wantRDP > 0 {
			if wantRDP <= 1024 || wantRDP > 65535 {
				return 0, 0, fmt.Errorf("RDP 端口超出有效范围 (1025-65535): %d", wantRDP)
			}
			if owner, clash := used[wantRDP]; clash {
				return 0, 0, fmt.Errorf("RDP 端口 %d 已被设备 %s 占用", wantRDP, owner)
			}
			if mcpPort > 0 && wantRDP == mcpPort {
				return 0, 0, fmt.Errorf("MCP 端口与 RDP 端口不能相同 (%d)", wantRDP)
			}
			rdpPort = wantRDP
		}
	}

	// 自动分配成对端口（18101/18201, 18102/18202, 18103/18203 ...），便于运维一眼对应
	if (needMCP && mcpPort == 0) || (needRDP && rdpPort == 0) {
		for offset := 1; offset <= 95; offset++ {
			candMCP := 18100 + offset
			candRDP := 18200 + offset
			mcpOK := !needMCP || mcpPort > 0 || (used[candMCP] == "" && candMCP != rdpPort)
			rdpOK := !needRDP || rdpPort > 0 || (used[candRDP] == "" && candRDP != mcpPort)
			if mcpOK && rdpOK {
				if needMCP && mcpPort == 0 {
					mcpPort = candMCP
				}
				if needRDP && rdpPort == 0 {
					rdpPort = candRDP
				}
				break
			}
		}
	}
	if needMCP && mcpPort == 0 {
		return 0, 0, errors.New("无法自动分配空闲 MCP 隧道端口，请手工指定")
	}
	if needRDP && rdpPort == 0 {
		return 0, 0, errors.New("无法自动分配空闲 RDP 隧道端口，请手工指定")
	}
	return mcpPort, rdpPort, nil
}

func (m *NodeManager) generateUniqueNodeIDLocked(preferred, name, osType string) string {
	exists := func(id string) bool {
		for _, n := range m.nodes {
			if strings.EqualFold(n.ID, id) {
				return true
			}
		}
		return false
	}
	if cand := sanitizeNodeID(preferred); cand != "" && !exists(cand) {
		return cand
	}
	// 若名称本身为纯英文/数字组合，优先转化为友好 slug
	if cand := sanitizeNodeID(name); cand != "" && len(cand) >= 2 && !exists(cand) {
		return cand
	}
	prefix := "node"
	switch osType {
	case "windows":
		prefix = "win"
	case "macos":
		prefix = "mac"
	case "linux":
		prefix = "linux"
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", prefix, i)
		if !exists(cand) {
			return cand
		}
	}
	return fmt.Sprintf("%s-%s", prefix, generateNodeToken()[:6])
}

func (m *NodeManager) checkDuplicateNameOrPrefixLocked(excludeID, name, prefix string, hasMCP bool) error {
	nameKey := strings.ToLower(strings.TrimSpace(name))
	for _, n := range m.nodes {
		if n.ID == excludeID {
			continue
		}
		if strings.ToLower(strings.TrimSpace(n.Name)) == nameKey {
			return fmt.Errorf("已存在同名设备 %q，请换一个更容易区分的名字", name)
		}
		if hasMCP && n.HasLocalMCP && strings.EqualFold(n.EffectiveMCPPrefix(), prefix) {
			return fmt.Errorf("MCP 工具前缀 %q 与设备 %s 冲突", prefix, n.Name)
		}
	}
	return nil
}

// CreateNode 动态新增一台设备（自动分配隧道端口与安全令牌，并可选同步云端 agy MCP）
func (m *NodeManager) CreateNode(in NodeCreateInput) (NodeConfig, *NodeSetupBundle, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return NodeConfig{}, nil, errors.New("设备名称不能为空")
	}
	osType := normalizeNodeOS(in.OS)
	if osType == "" {
		return NodeConfig{}, nil, errors.New("系统类型仅支持 windows / macos / linux")
	}

	hasMCP := true
	if in.HasLocalMCP != nil {
		hasMCP = *in.HasLocalMCP
	}
	supportsRDP := true
	if in.SupportsRDP != nil {
		supportsRDP = *in.SupportsRDP
	}
	if !hasMCP && !supportsRDP {
		return NodeConfig{}, nil, errors.New("接入设备至少需开启「AI 远控 (MCP)」或「远程桌面 (RDP)」中的一项")
	}

	m.mu.Lock()
	var id string
	if strings.TrimSpace(in.ID) != "" {
		id = sanitizeNodeID(in.ID)
		if id == "" {
			m.mu.Unlock()
			return NodeConfig{}, nil, errors.New("设备 ID 仅支持小写字母开头，含小写字母、数字或连字符")
		}
		for _, n := range m.nodes {
			if strings.EqualFold(n.ID, id) {
				m.mu.Unlock()
				return NodeConfig{}, nil, fmt.Errorf("设备 ID %q 已存在", id)
			}
		}
	} else {
		id = m.generateUniqueNodeIDLocked("", name, osType)
	}

	prefix := strings.ReplaceAll(id, "-", "_")
	if err := m.checkDuplicateNameOrPrefixLocked("", name, prefix, hasMCP); err != nil {
		m.mu.Unlock()
		return NodeConfig{}, nil, err
	}

	mcpPort, rdpPort, err := m.allocatePortsLocked("", in.MCPPort, in.RDPPort, hasMCP, supportsRDP)
	if err != nil {
		m.mu.Unlock()
		return NodeConfig{}, nil, err
	}

	token := strings.TrimSpace(in.Token)
	if token == "" {
		token = generateNodeToken()
	}
	defDir := strings.TrimSpace(in.DefaultDir)
	if defDir == "" {
		defDir = defaultDirForOS(osType)
	}

	cfg := NodeConfig{
		ID:          id,
		Name:        name,
		Aliases:     normalizeNodeAliases(in.Aliases, name, id),
		OS:          osType,
		DefaultDir:  defDir,
		Token:       token,
		HasLocalMCP: hasMCP,
		SupportsRDP: supportsRDP,
		Notes:       strings.TrimSpace(in.Notes),
	}
	if hasMCP {
		cfg.BaseURL = fmt.Sprintf("http://127.0.0.1:%d", mcpPort)
		cfg.MCPPort = mcpPort
		cfg.MCPPrefix = prefix
	}
	if supportsRDP {
		cfg.RDPURL = fmt.Sprintf("http://127.0.0.1:%d", rdpPort)
		cfg.RDPPort = rdpPort
	}

	// 新设备插在 cloud 之前，保持云端主机固定排在末尾
	insertIdx := len(m.nodes)
	for i, n := range m.nodes {
		if n.IsCloudHost() {
			insertIdx = i
			break
		}
	}
	oldSnapshot := append([]NodeConfig(nil), m.nodes...)
	next := make([]NodeConfig, 0, len(m.nodes)+1)
	next = append(next, m.nodes[:insertIdx]...)
	next = append(next, cfg)
	next = append(next, m.nodes[insertIdx:]...)
	m.nodes = next

	if err := m.saveNodesLocked(); err != nil {
		m.nodes = oldSnapshot
		m.mu.Unlock()
		return NodeConfig{}, nil, fmt.Errorf("保存设备配置失败: %w", err)
	}
	newSnapshot := append([]NodeConfig(nil), m.nodes...)
	m.mu.Unlock()

	synced, syncErr := m.syncAgyMCPConfig(oldSnapshot, newSnapshot)
	bundle := m.BuildSetupBundle(cfg)
	bundle.AgyMCPSynced = synced
	if syncErr != nil {
		bundle.AgyMCPNote = "已保存设备，但同步 agy MCP 配置失败：" + syncErr.Error()
	} else if cfg.HasLocalMCP && synced {
		bundle.AgyMCPNote = "已自动写入云端 agy MCP 配置，后续新开/唤醒会话即可直接使用该设备工具"
	} else if !cfg.HasLocalMCP {
		bundle.AgyMCPNote = "当前设备为仅远程桌面/文件模式，不占用 AI MCP 工具槽位"
	}
	return cfg, bundle, nil
}

// UpdateNode 重命名或更新已有设备配置（现有 mac / win / cloud 与新接设备均支持改名与设别称）
func (m *NodeManager) UpdateNode(id string, in NodeUpdateInput) (NodeConfig, *NodeSetupBundle, error) {
	key := strings.ToLower(strings.TrimSpace(id))
	m.mu.Lock()
	idx := -1
	for i, n := range m.nodes {
		if strings.ToLower(n.ID) == key {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return NodeConfig{}, nil, fmt.Errorf("未找到设备: %s", id)
	}

	cur := m.nodes[idx]
	next := cur
	if in.Name != nil {
		trimmed := strings.TrimSpace(*in.Name)
		if trimmed == "" {
			m.mu.Unlock()
			return NodeConfig{}, nil, errors.New("设备名称不能为空")
		}
		next.Name = trimmed
	}
	if in.Aliases != nil {
		next.Aliases = normalizeNodeAliases(*in.Aliases, next.Name, next.ID)
	}
	if in.DefaultDir != nil {
		next.DefaultDir = strings.TrimSpace(*in.DefaultDir)
	}
	if in.Notes != nil {
		next.Notes = strings.TrimSpace(*in.Notes)
	}

	if !cur.IsCloudHost() {
		if in.OS != nil {
			osType := normalizeNodeOS(*in.OS)
			if osType == "" {
				m.mu.Unlock()
				return NodeConfig{}, nil, errors.New("系统类型仅支持 windows / macos / linux")
			}
			next.OS = osType
		}
		if in.HasLocalMCP != nil {
			next.HasLocalMCP = *in.HasLocalMCP
		}
		if in.SupportsRDP != nil {
			next.SupportsRDP = *in.SupportsRDP
		}
		if !next.HasLocalMCP && !next.SupportsRDP {
			m.mu.Unlock()
			return NodeConfig{}, nil, errors.New("远端设备至少需保留「AI 远控 (MCP)」或「远程桌面 (RDP)」中的一项")
		}
		wantMCP := cur.MCPPort
		wantRDP := cur.RDPPort
		if in.MCPPort != nil {
			wantMCP = *in.MCPPort
		}
		if in.RDPPort != nil {
			wantRDP = *in.RDPPort
		}
		mcpPort, rdpPort, err := m.allocatePortsLocked(cur.ID, wantMCP, wantRDP, next.HasLocalMCP, next.SupportsRDP)
		if err != nil {
			m.mu.Unlock()
			return NodeConfig{}, nil, err
		}
		if next.HasLocalMCP {
			next.MCPPort = mcpPort
			next.BaseURL = fmt.Sprintf("http://127.0.0.1:%d", mcpPort)
			next.MCPPrefix = next.EffectiveMCPPrefix()
		} else {
			next.MCPPort = 0
			next.BaseURL = ""
			next.MCPPrefix = ""
		}
		if next.SupportsRDP {
			next.RDPPort = rdpPort
			next.RDPURL = fmt.Sprintf("http://127.0.0.1:%d", rdpPort)
		} else {
			next.RDPPort = 0
			next.RDPURL = ""
		}
		if in.RotateToken || next.Token == "" {
			next.Token = generateNodeToken()
		}
	}

	if err := m.checkDuplicateNameOrPrefixLocked(cur.ID, next.Name, next.EffectiveMCPPrefix(), next.HasLocalMCP); err != nil {
		m.mu.Unlock()
		return NodeConfig{}, nil, err
	}

	oldSnapshot := append([]NodeConfig(nil), m.nodes...)
	m.nodes[idx] = next
	if err := m.saveNodesLocked(); err != nil {
		m.nodes = oldSnapshot
		m.mu.Unlock()
		return NodeConfig{}, nil, fmt.Errorf("保存设备配置失败: %w", err)
	}
	newSnapshot := append([]NodeConfig(nil), m.nodes...)
	m.mu.Unlock()

	synced, syncErr := m.syncAgyMCPConfig(oldSnapshot, newSnapshot)
	bundle := m.BuildSetupBundle(next)
	bundle.AgyMCPSynced = synced
	if syncErr != nil {
		bundle.AgyMCPNote = "已更新设备，但同步 agy MCP 配置失败：" + syncErr.Error()
	} else if next.HasLocalMCP && synced {
		bundle.AgyMCPNote = "云端 agy MCP 配置已同步"
	}
	return next, bundle, nil
}

// DeleteNode 删除用户自定义接入的设备（内置 cloud/mac/win 受保护，避免误删主力设备）
func (m *NodeManager) DeleteNode(id string) error {
	key := strings.ToLower(strings.TrimSpace(id))
	m.mu.Lock()
	idx := -1
	for i, n := range m.nodes {
		if strings.ToLower(n.ID) == key {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return fmt.Errorf("未找到设备: %s", id)
	}
	target := m.nodes[idx]
	if target.IsCloudHost() || target.BuiltIn {
		m.mu.Unlock()
		return fmt.Errorf("内置基础设备 %q 不支持删除，你可以直接重命名或调整它的配置", target.Name)
	}

	oldSnapshot := append([]NodeConfig(nil), m.nodes...)
	next := make([]NodeConfig, 0, len(m.nodes)-1)
	next = append(next, m.nodes[:idx]...)
	next = append(next, m.nodes[idx+1:]...)
	m.nodes = next
	if err := m.saveNodesLocked(); err != nil {
		m.nodes = oldSnapshot
		m.mu.Unlock()
		return fmt.Errorf("保存设备配置失败: %w", err)
	}
	newSnapshot := append([]NodeConfig(nil), m.nodes...)
	m.mu.Unlock()

	if _, err := m.syncAgyMCPConfig(oldSnapshot, newSnapshot); err != nil {
		log.Printf("[nodes] 删除设备 %s 后清理 agy MCP 条目失败: %v", target.ID, err)
	}
	return nil
}

// GetNodeSetup 获取指定设备的客户端接入配置模板（含令牌）
func (m *NodeManager) GetNodeSetup(id string) (*NodeSetupBundle, error) {
	cfg, ok := m.FindNode(id)
	if !ok {
		return nil, fmt.Errorf("未找到设备: %s", id)
	}
	b := m.BuildSetupBundle(cfg)
	m.mu.RLock()
	hasAgyPath := m.agyMCPConfigPath != ""
	m.mu.RUnlock()
	if cfg.HasLocalMCP && hasAgyPath {
		b.AgyMCPSynced = true
		b.AgyMCPNote = "云端 agy MCP 配置已自动托管该设备的工具入口"
	} else if !cfg.HasLocalMCP && cfg.SupportsRDP {
		b.AgyMCPNote = "仅远程桌面/文件模式，未挂载 AI MCP 工具"
	}
	return b, nil
}

// BuildSetupBundle 为指定设备生成开箱即用的客户端接入配置与隧道参数
func (m *NodeManager) BuildSetupBundle(cfg NodeConfig) *NodeSetupBundle {
	b := &NodeSetupBundle{
		ID:          cfg.ID,
		Name:        cfg.Name,
		OS:          cfg.OS,
		MCPPrefix:   cfg.EffectiveMCPPrefix(),
		MCPPort:     cfg.MCPPort,
		RDPPort:     cfg.RDPPort,
		Token:       cfg.Token,
		HasLocalMCP: cfg.HasLocalMCP,
		SupportsRDP: cfg.SupportsRDP,
	}
	if cfg.IsCloudHost() {
		return b
	}

	localMCPPort := 18090
	localRDPPort := 18092
	if cfg.HasLocalMCP && cfg.MCPPort > 0 {
		b.SSHForwards = append(b.SSHForwards, fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", cfg.MCPPort, localMCPPort))
		prefix := cfg.EffectiveMCPPrefix()
		for _, svc := range mcpServicesForOS(cfg.OS) {
			b.MCPServers = append(b.MCPServers, prefix+"_"+svc[0])
		}
	}
	if cfg.SupportsRDP && cfg.RDPPort > 0 {
		b.SSHForwards = append(b.SSHForwards, fmt.Sprintf("127.0.0.1:%d:127.0.0.1:%d", cfg.RDPPort, localRDPPort))
	}

	if len(b.SSHForwards) > 0 {
		var rFlags []string
		for _, f := range b.SSHForwards {
			rFlags = append(rFlags, "-R "+f)
		}
		b.SSHCommand = "ssh -N -o ServerAliveInterval=15 -o ServerAliveCountMax=3 " + strings.Join(rFlags, " ") + " root@<云端服务器IP>"
	}

	nodeDoc := map[string]any{
		"enabled":     true,
		"nodeId":      cfg.ID,
		"rdpPort":     localRDPPort,
		"sshTarget":   "root@<云端服务器IP>",
		"sshForwards": b.SSHForwards,
	}
	if cfg.OS == "windows" {
		nodeDoc["workingDir"] = "C:\\remote-agent-hub"
		nodeDoc["mcpConfig"] = "C:\\remote-agent-hub\\mcp-proxy.json"
		nodeDoc["sshKey"] = "C:\\remote-agent-hub\\id_ed25519"
	} else if cfg.OS == "macos" {
		nodeDoc["workingDir"] = "~/remote-agent-hub"
		nodeDoc["mcpConfig"] = "~/remote-agent-hub/mcp-proxy.json"
		nodeDoc["sshKey"] = "~/.ssh/id_ed25519"
	}
	if rawNode, err := json.MarshalIndent(nodeDoc, "", "  "); err == nil {
		b.NodeJSON = string(rawNode)
	}

	if cfg.HasLocalMCP || cfg.SupportsRDP {
		// 纯远控设备同样从代理配置读取身份令牌，但不注册任何工具。
		servers := map[string]any{
			"desktop-commander": map[string]any{
				"command": "npx",
				"args":    []string{"-y", "@wonderwhy-er/desktop-commander"},
			},
			"chrome-devtools": map[string]any{
				"command": "npx",
				"args":    []string{"-y", "chrome-devtools-mcp@latest", "--browserUrl=http://127.0.0.1:9222", "--acceptInsecureCerts"},
			},
		}
		if cfg.OS == "windows" {
			servers["agent-desktop"] = map[string]any{
				"command": "agent-desktop",
				"args":    []string{"mcp", "--headed"},
			}
		} else if cfg.OS == "macos" {
			servers["peekaboo"] = map[string]any{
				"command": "npx",
				"args":    []string{"-y", "@steipete/peekaboo@latest", "mcp"},
			}
		}
		if !cfg.HasLocalMCP {
			servers = map[string]any{}
		}
		addr := fmt.Sprintf("127.0.0.1:%d", localMCPPort)
		proxyDoc := map[string]any{
			"mcpProxy": map[string]any{
				"addr": addr, "baseURL": "http://" + addr,
				"name": cfg.ID + "-local-node", "version": "1.0.0", "type": "streamable-http",
				"startupGracePeriod": "20s",
				"options": map[string]any{
					"autoReconnect": true,
					"authTokens":    []string{cfg.Token},
				},
			},
			"mcpServers": servers,
		}
		if rawProxy, err := json.MarshalIndent(proxyDoc, "", "  "); err == nil {
			b.MCPProxyJSON = string(rawProxy)
		}
	}
	return b
}

// syncAgyMCPConfig 将启用本地 MCP 的设备同步写入云端 agy 的 mcp_config.json（保留非托管条目）
func (m *NodeManager) syncAgyMCPConfig(oldNodes, newNodes []NodeConfig) (bool, error) {
	m.mu.RLock()
	cfgPath := m.agyMCPConfigPath
	m.mu.RUnlock()
	if cfgPath == "" {
		return false, nil
	}

	var doc map[string]any
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		doc = map[string]any{}
	} else {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return false, fmt.Errorf("解析 %s 失败: %w", cfgPath, err)
		}
		if doc == nil {
			doc = map[string]any{}
		}
	}

	servers, _ := doc["mcpServers"].(map[string]any)
	if servers == nil {
		servers = map[string]any{}
	}

	// 清理旧节点列表中由节点生成的托管键（兼容节点改 OS、关闭 MCP 或删除）
	managedSuffixes := []string{"desktop", "chrome", "peekaboo", "gui"}
	for _, old := range oldNodes {
		if old.IsCloudHost() {
			continue
		}
		p := old.EffectiveMCPPrefix()
		if p == "" {
			continue
		}
		for _, sfx := range managedSuffixes {
			delete(servers, p+"_"+sfx)
		}
	}

	// 写入新节点列表中开启本地 MCP 且已配令牌的托管条目
	for _, n := range newNodes {
		if !n.HasLocalMCP || strings.TrimSpace(n.BaseURL) == "" || strings.TrimSpace(n.Token) == "" {
			continue
		}
		p := n.EffectiveMCPPrefix()
		if p == "" {
			continue
		}
		// 清理同一前缀下不再适用的旧后缀（例如切换系统类型）
		for _, sfx := range managedSuffixes {
			delete(servers, p+"_"+sfx)
		}
		base := strings.TrimRight(n.BaseURL, "/")
		for _, svc := range mcpServicesForOS(n.OS) {
			servers[p+"_"+svc[0]] = map[string]any{
				"serverUrl": base + "/" + svc[1] + "/mcp",
				"headers": map[string]any{
					"Authorization": "Bearer " + n.Token,
				},
				"disabled": false,
			}
		}
	}

	doc["mcpServers"] = servers
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0700); err != nil {
		return false, err
	}
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, err
	}
	tmp := cfgPath + ".tmp"
	if err := os.WriteFile(tmp, append(out, '\n'), 0600); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, cfgPath); err != nil {
		return false, err
	}
	return true, nil
}
