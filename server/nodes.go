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
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// NodeConfig 定义终端机器的连接配置
type NodeConfig struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Aliases     []string `json:"aliases,omitempty"`
	OS          string   `json:"os"`
	DefaultDir  string   `json:"defaultDir"`
	BaseURL     string   `json:"-"` // http://127.0.0.1:18101
	RDPURL      string   `json:"-"` // http://127.0.0.1:18201
	Token       string   `json:"-"`
	MCPPrefix   string   `json:"mcpPrefix,omitempty"`
	MCPPort     int      `json:"mcpPort,omitempty"`
	RDPPort     int      `json:"rdpPort,omitempty"`
	HasLocalMCP bool     `json:"hasLocalMcp"`
	SupportsRDP bool     `json:"supportsRdp"`
	BuiltIn     bool     `json:"builtIn,omitempty"`
	Notes       string   `json:"notes,omitempty"`
}

// IsCloudHost 判断该节点是否为当前运行的云端本机（无本地 MCP 隧道也无 RDP 远控隧道）
func (c NodeConfig) IsCloudHost() bool {
	return !c.HasLocalMCP && !c.SupportsRDP
}

// EffectiveMCPPrefix 返回该节点在 AI 引擎中注册的 MCP 工具前缀（例如 mac / win / win_home）
func (c NodeConfig) EffectiveMCPPrefix() string {
	raw := strings.TrimSpace(c.MCPPrefix)
	if raw == "" {
		raw = strings.TrimSpace(c.ID)
	}
	raw = strings.ToLower(strings.ReplaceAll(raw, "-", "_"))
	return raw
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

const (
	defaultMCPProbeTimeout      = 5 * time.Second
	defaultRDPProbeTimeout      = 4 * time.Second
	defaultStaleFailThreshold   = 3
	defaultStaleFailMinInterval = 10 * time.Second
	defaultEvictCooldown        = 45 * time.Second
	defaultTunnelGracePeriod    = 30 * time.Second
)

// NodeManager 管理所有受控机器、目录浏览、项目规则/Skill 索引和常用项目收藏
type NodeManager struct {
	mu                   sync.RWMutex
	nodes                []NodeConfig
	nodesPath            string
	agyMCPConfigPath     string
	favPath              string
	favMu                sync.Mutex
	httpCli              *http.Client
	skillCacheMu         sync.Mutex
	skillCache           map[string]ProjectSkillIndex
	staleMu              sync.Mutex
	staleTimeouts        map[string]int
	staleRDPTimeouts     map[string]int
	lastStaleFailAt      map[string]time.Time
	lastStaleRDPFailAt   map[string]time.Time
	lastEvictAt          map[string]time.Time
	nodeWasOnline        map[string]bool
	nodeDisconnected     map[string]bool
	nodeTunnelOnlineAt   map[string]time.Time
	nowFn                func() time.Time
	mcpProbeTimeout      time.Duration
	rdpProbeTimeout      time.Duration
	staleFailThreshold   int
	staleFailMinInterval time.Duration
	evictCooldown        time.Duration
	tunnelGracePeriod    time.Duration
	evictPortFn          func(port int) ([]int, error)
}

// NodeRecoverResult 表示节点隧道自愈探测结果
type NodeRecoverResult struct {
	Node        NodeStatus `json:"node"`
	Online      bool       `json:"online"`
	Evicted     bool       `json:"evicted"`
	EvictedPIDs []int      `json:"evictedPids,omitempty"`
	Reason      string     `json:"reason,omitempty"`
}

func envDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// NewNodeManager 初始化设备清单（支持通过环境变量覆盖节点名称、默认工作目录与隧道地址）
func NewNodeManager(macToken, winToken, favPath string) *NodeManager {
	macURL := envDefault("MAC_NODE_URL", "http://127.0.0.1:18101")
	macRDP := envDefault("MAC_RDP_URL", "http://127.0.0.1:18201")
	winURL := envDefault("WIN_NODE_URL", "http://127.0.0.1:18102")
	winRDP := envDefault("WIN_RDP_URL", "http://127.0.0.1:18202")
	return &NodeManager{
		nodes: []NodeConfig{
			{
				ID:          "mac",
				Name:        envDefault("MAC_NODE_NAME", "Mac Node"),
				OS:          "macos",
				DefaultDir:  envDefault("MAC_NODE_DIR", "/workspace/mac"),
				BaseURL:     macURL,
				RDPURL:      macRDP,
				Token:       macToken,
				MCPPrefix:   "mac",
				MCPPort:     loopbackPortFromURL(macURL),
				RDPPort:     loopbackPortFromURL(macRDP),
				HasLocalMCP: true,
				SupportsRDP: true,
				BuiltIn:     true,
			},
			{
				ID:          "win",
				Name:        envDefault("WIN_NODE_NAME", "Windows Node"),
				OS:          "windows",
				DefaultDir:  envDefault("WIN_NODE_DIR", "C:\\workspace"),
				BaseURL:     winURL,
				RDPURL:      winRDP,
				Token:       winToken,
				MCPPrefix:   "win",
				MCPPort:     loopbackPortFromURL(winURL),
				RDPPort:     loopbackPortFromURL(winRDP),
				HasLocalMCP: true,
				SupportsRDP: true,
				BuiltIn:     true,
			},
			{
				ID:          "cloud",
				Name:        envDefault("CLOUD_NODE_NAME", "Linux Server"),
				OS:          "linux",
				DefaultDir:  envDefault("CLOUD_NODE_DIR", "/opt/meshpilot/workspace"),
				HasLocalMCP: false,
				SupportsRDP: false,
				BuiltIn:     true,
			},
		},
		favPath:            favPath,
		httpCli:            &http.Client{Timeout: 8 * time.Second},
		skillCache:         make(map[string]ProjectSkillIndex),
		staleTimeouts:      make(map[string]int),
		staleRDPTimeouts:   make(map[string]int),
		lastStaleFailAt:    make(map[string]time.Time),
		lastStaleRDPFailAt: make(map[string]time.Time),
		lastEvictAt:        make(map[string]time.Time),
		nodeWasOnline:      make(map[string]bool),
		nodeDisconnected:   make(map[string]bool),
		nodeTunnelOnlineAt: make(map[string]time.Time),
		evictPortFn:        evictListeningSSHDOnLoopbackPort,
	}
}

var ssProcEntryRe = regexp.MustCompile(`\("([^"]+)",pid=(\d+)`)

// parseSSListeningSSHD 从 `ss -H -tlnp` 输出中提取正在监听指定端口的 sshd/sshd-session PID
func parseSSListeningSSHD(out string, targetPort int) []int {
	portSuffix := ":" + strconv.Itoa(targetPort)
	seen := make(map[int]struct{})
	var pids []int
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 5 {
			continue
		}
		localAddr := fields[3]
		if !strings.HasSuffix(localAddr, portSuffix) {
			continue
		}
		if !strings.HasPrefix(localAddr, "127.0.0.1:") && !strings.HasPrefix(localAddr, "[::1]:") {
			continue
		}
		for _, m := range ssProcEntryRe.FindAllStringSubmatch(line, -1) {
			procName := strings.ToLower(m[1])
			if procName != "sshd" && !strings.HasPrefix(procName, "sshd-") {
				continue
			}
			pid, err := strconv.Atoi(m[2])
			if err != nil || pid <= 1 {
				continue
			}
			if _, ok := seen[pid]; !ok {
				seen[pid] = struct{}{}
				pids = append(pids, pid)
			}
		}
	}
	return pids
}

// evictListeningSSHDOnLoopbackPort 清理占着 127.0.0.1:<port> 的僵死 sshd-session 进程，释放端口供新隧道秒连
func evictListeningSSHDOnLoopbackPort(port int) ([]int, error) {
	if port <= 1024 || port > 65535 {
		return nil, fmt.Errorf("拒绝清理非隧道端口: %d", port)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ss", "-H", "-tlnp", fmt.Sprintf("sport = :%d", port)).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("查询端口 %d 监听进程失败: %w", port, err)
	}
	pids := parseSSListeningSSHD(string(out), port)
	var killed []int
	for _, pid := range pids {
		if kerr := syscall.Kill(pid, syscall.SIGTERM); kerr == nil {
			killed = append(killed, pid)
		}
	}
	return killed, nil
}

func loopbackPortFromURL(raw string) int {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return 0
	}
	host := u.Hostname()
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return 0
	}
	p, err := strconv.Atoi(u.Port())
	if err != nil || p <= 1024 || p > 65535 {
		return 0
	}
	return p
}

func isProbeTimeout(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (m *NodeManager) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *NodeManager) mcpProbeTimeoutDur() time.Duration {
	if m.mcpProbeTimeout > 0 {
		return m.mcpProbeTimeout
	}
	return defaultMCPProbeTimeout
}

func (m *NodeManager) rdpProbeTimeoutDur() time.Duration {
	if m.rdpProbeTimeout > 0 {
		return m.rdpProbeTimeout
	}
	return defaultRDPProbeTimeout
}

func (m *NodeManager) staleFailThresholdCount() int {
	if m.staleFailThreshold > 0 {
		return m.staleFailThreshold
	}
	return defaultStaleFailThreshold
}

func (m *NodeManager) staleFailMinIntervalDur() time.Duration {
	if m.staleFailMinInterval > 0 {
		return m.staleFailMinInterval
	}
	return defaultStaleFailMinInterval
}

func (m *NodeManager) evictCooldownDur() time.Duration {
	if m.evictCooldown > 0 {
		return m.evictCooldown
	}
	return defaultEvictCooldown
}

func (m *NodeManager) tunnelGracePeriodDur() time.Duration {
	if m.tunnelGracePeriod > 0 {
		return m.tunnelGracePeriod
	}
	return defaultTunnelGracePeriod
}

func (m *NodeManager) ensureStaleMapsLocked() {
	if m.staleTimeouts == nil {
		m.staleTimeouts = make(map[string]int)
	}
	if m.staleRDPTimeouts == nil {
		m.staleRDPTimeouts = make(map[string]int)
	}
	if m.lastStaleFailAt == nil {
		m.lastStaleFailAt = make(map[string]time.Time)
	}
	if m.lastStaleRDPFailAt == nil {
		m.lastStaleRDPFailAt = make(map[string]time.Time)
	}
	if m.lastEvictAt == nil {
		m.lastEvictAt = make(map[string]time.Time)
	}
	if m.nodeWasOnline == nil {
		m.nodeWasOnline = make(map[string]bool)
	}
	if m.nodeDisconnected == nil {
		m.nodeDisconnected = make(map[string]bool)
	}
	if m.nodeTunnelOnlineAt == nil {
		m.nodeTunnelOnlineAt = make(map[string]time.Time)
	}
}

// recordTunnelObservationLocked 更新节点上下线与新隧道建立时间，并返回当前是否仍处于新隧道 30 秒豁免期内。
func (m *NodeManager) recordTunnelObservationLocked(id string, isOnline, anyTimedOut bool, now time.Time) bool {
	m.ensureStaleMapsLocked()
	switch {
	case isOnline:
		if !m.nodeWasOnline[id] {
			m.nodeTunnelOnlineAt[id] = now
		}
		m.nodeWasOnline[id] = true
		m.nodeDisconnected[id] = false
		m.staleTimeouts[id] = 0
		m.staleRDPTimeouts[id] = 0
		delete(m.lastStaleFailAt, id)
		delete(m.lastStaleRDPFailAt, id)
	case !anyTimedOut:
		// 隧道明确未连接（如 connection refused / 非超时故障），标记断线以便后续重连立即获得 30 秒豁免期
		m.nodeWasOnline[id] = false
		m.nodeDisconnected[id] = true
		m.staleTimeouts[id] = 0
		m.staleRDPTimeouts[id] = 0
		delete(m.lastStaleFailAt, id)
		delete(m.lastStaleRDPFailAt, id)
	default:
		// 刚从无监听断线状态变为出现监听并首次超时（新隧道握手/预热期），立即给予 30 秒豁免期防 6 秒误杀
		if m.nodeDisconnected[id] {
			m.nodeDisconnected[id] = false
			m.nodeTunnelOnlineAt[id] = now
		}
	}
	if onlineAt, ok := m.nodeTunnelOnlineAt[id]; ok && !onlineAt.IsZero() && now.Sub(onlineAt) < m.tunnelGracePeriodDur() {
		return true
	}
	return false
}

func (m *NodeManager) tryEvictStalePorts(cfg NodeConfig, evictMCP, evictRDP bool) []int {
	if !evictMCP && !evictRDP {
		return nil
	}
	// 启用本地 MCP 的设备与 RDP 共享同一条 SSH 隧道；若 MCP 未超时仅 RDP 超时，绝不强杀 SSH 进程避免连坐干活中的 MCP
	if cfg.HasLocalMCP && evictRDP && !evictMCP {
		log.Printf("节点 %s 启用了 MCP 隧道，拒绝因仅 RDP 超时而强杀共享 SSH 端口", cfg.ID)
		return nil
	}
	fn := m.evictPortFn
	if fn == nil {
		return nil
	}
	var ports []int
	seenPort := make(map[int]struct{}, 2)
	if evictMCP {
		if p := loopbackPortFromURL(cfg.BaseURL); p > 0 {
			seenPort[p] = struct{}{}
			ports = append(ports, p)
		}
	}
	if evictRDP {
		if p := loopbackPortFromURL(cfg.RDPURL); p > 0 {
			if _, dup := seenPort[p]; !dup {
				seenPort[p] = struct{}{}
				ports = append(ports, p)
			}
		}
	}
	if len(ports) == 0 {
		return nil
	}
	now := m.now()
	m.staleMu.Lock()
	m.ensureStaleMapsLocked()
	if onlineAt, ok := m.nodeTunnelOnlineAt[cfg.ID]; ok && !onlineAt.IsZero() && now.Sub(onlineAt) < m.tunnelGracePeriodDur() {
		log.Printf("节点 %s 隧道刚建立/恢复不足 %v（已过 %v），豁免本次僵死端口强杀", cfg.ID, m.tunnelGracePeriodDur(), now.Sub(onlineAt).Round(time.Millisecond))
		m.staleMu.Unlock()
		return nil
	}
	if last, ok := m.lastEvictAt[cfg.ID]; ok && now.Sub(last) < m.evictCooldownDur() {
		m.staleMu.Unlock()
		return nil
	}
	m.lastEvictAt[cfg.ID] = now
	m.staleMu.Unlock()

	var allKilled []int
	seenPID := make(map[int]struct{})
	for _, p := range ports {
		pids, err := fn(p)
		if err != nil {
			log.Printf("清理节点 %s 僵死隧道端口 %d 失败: %v", cfg.ID, p, err)
			continue
		}
		if len(pids) > 0 {
			log.Printf("检测到节点 %s 隧道端口 %d 被半死 SSH 进程占坑 (pids=%v)，已发送 SIGTERM 释放端口供新隧道重连", cfg.ID, p, pids)
			for _, pid := range pids {
				if _, dup := seenPID[pid]; !dup {
					seenPID[pid] = struct{}{}
					allKilled = append(allKilled, pid)
				}
			}
		}
	}
	if len(allKilled) > 0 {
		m.staleMu.Lock()
		m.ensureStaleMapsLocked()
		m.nodeWasOnline[cfg.ID] = false
		m.nodeDisconnected[cfg.ID] = true
		m.staleTimeouts[cfg.ID] = 0
		m.staleRDPTimeouts[cfg.ID] = 0
		delete(m.lastStaleFailAt, cfg.ID)
		delete(m.lastStaleRDPFailAt, cfg.ID)
		m.staleMu.Unlock()
	}
	return allKilled
}

// ListNodes 线程安全返回所有已配置设备快照
func (m *NodeManager) ListNodes() []NodeConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]NodeConfig, len(m.nodes))
	for i, n := range m.nodes {
		cp := n
		if len(n.Aliases) > 0 {
			cp.Aliases = append([]string(nil), n.Aliases...)
		}
		out[i] = cp
	}
	return out
}

// FindNode 按 ID 查找节点配置（忽略大小写）
func (m *NodeManager) FindNode(id string) (NodeConfig, bool) {
	key := strings.ToLower(strings.TrimSpace(id))
	if key == "" {
		return NodeConfig{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, n := range m.nodes {
		if strings.ToLower(n.ID) == key {
			cp := n
			if len(n.Aliases) > 0 {
				cp.Aliases = append([]string(nil), n.Aliases...)
			}
			return cp, true
		}
	}
	return NodeConfig{}, false
}

// ResolveNode 按 ID、设备名称或别称精确查找设备（支持“叫名儿”直接定位）
func (m *NodeManager) ResolveNode(query string) (NodeConfig, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return NodeConfig{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, n := range m.nodes {
		if strings.ToLower(n.ID) == q {
			cp := n
			if len(n.Aliases) > 0 {
				cp.Aliases = append([]string(nil), n.Aliases...)
			}
			return cp, true
		}
	}
	for _, n := range m.nodes {
		if strings.ToLower(strings.TrimSpace(n.Name)) == q {
			cp := n
			if len(n.Aliases) > 0 {
				cp.Aliases = append([]string(nil), n.Aliases...)
			}
			return cp, true
		}
		for _, a := range n.Aliases {
			if strings.ToLower(strings.TrimSpace(a)) == q {
				cp := n
				if len(n.Aliases) > 0 {
					cp.Aliases = append([]string(nil), n.Aliases...)
				}
				return cp, true
			}
		}
	}
	return NodeConfig{}, false
}

// DefaultNodeID 返回默认首选设备 ID（优先第一个非云端设备，否则回退 cloud）
func (m *NodeManager) DefaultNodeID() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, n := range m.nodes {
		if !n.IsCloudHost() {
			return n.ID
		}
	}
	if len(m.nodes) > 0 {
		return m.nodes[0].ID
	}
	return "cloud"
}

func (m *NodeManager) probeNode(ctx context.Context, cfg NodeConfig, autoEvict bool) (NodeStatus, bool, bool) {
	st := NodeStatus{NodeConfig: cfg}
	if cfg.IsCloudHost() {
		st.Online = true
		st.StatusText = "云端主机在线"
		return st, false, false
	}
	if cfg.Token == "" {
		st.Online = false
		st.StatusText = "未配置节点令牌"
		return st, false, false
	}

	probeRDP := func() (online bool, timedOut bool, latencyMs int64) {
		if !cfg.SupportsRDP || cfg.RDPURL == "" {
			return false, false, 0
		}
		rdpStart := time.Now()
		rdpCtx, rdpCancel := context.WithTimeout(ctx, m.rdpProbeTimeoutDur())
		defer rdpCancel()
		rreq, _ := http.NewRequestWithContext(rdpCtx, http.MethodGet, cfg.RDPURL+"/_health", nil)
		rresp, rerr := m.httpCli.Do(rreq)
		if rerr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(rresp.Body, 512))
			rresp.Body.Close()
			if rresp.StatusCode == http.StatusOK {
				return true, false, time.Since(rdpStart).Milliseconds()
			}
			return false, false, time.Since(rdpStart).Milliseconds()
		}
		if isProbeTimeout(rerr) {
			return false, true, 0
		}
		return false, false, 0
	}

	// 仅远程桌面/文件模式（不挂载本地 MCP 工具）
	if !cfg.HasLocalMCP {
		rdpOnline, rdpTimedOut, rdpLatency := probeRDP()
		st.RDPOnline = rdpOnline
		st.Online = rdpOnline
		if st.RDPOnline {
			st.LatencyMs = rdpLatency
			st.StatusText = "在线 · 仅远程桌面"
		} else if rdpTimedOut {
			st.StatusText = "离线（远程桌面隧道无响应）"
		} else {
			st.StatusText = "离线（远程桌面隧道未连接）"
		}
		if ctx.Err() == nil {
			now := m.now()
			evictRDP := false
			m.staleMu.Lock()
			inGrace := m.recordTunnelObservationLocked(cfg.ID, st.RDPOnline, rdpTimedOut, now)
			if autoEvict {
				if !inGrace && rdpTimedOut {
					last := m.lastStaleRDPFailAt[cfg.ID]
					if last.IsZero() || now.Sub(last) >= m.staleFailMinIntervalDur() {
						m.staleRDPTimeouts[cfg.ID]++
						m.lastStaleRDPFailAt[cfg.ID] = now
						if m.staleRDPTimeouts[cfg.ID] >= m.staleFailThresholdCount() {
							evictRDP = true
							m.staleRDPTimeouts[cfg.ID] = 0
							delete(m.lastStaleRDPFailAt, cfg.ID)
						}
					}
				} else {
					m.staleRDPTimeouts[cfg.ID] = 0
					delete(m.lastStaleRDPFailAt, cfg.ID)
				}
			}
			m.staleMu.Unlock()
			if evictRDP {
				m.tryEvictStalePorts(cfg, false, true)
			}
		}
		return st, false, rdpTimedOut
	}

	// 双通道节点并行探测 MCP 与 RDP，防止两边串行等待叠加超时
	var rdpOnline, rdpTimedOut bool
	var rdpWG sync.WaitGroup
	if cfg.SupportsRDP && cfg.RDPURL != "" {
		rdpWG.Add(1)
		go func() {
			defer rdpWG.Done()
			rdpOnline, rdpTimedOut, _ = probeRDP()
		}()
	}

	start := time.Now()
	reqCtx, cancel := context.WithTimeout(ctx, m.mcpProbeTimeoutDur())
	req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, cfg.BaseURL+"/_readyz", nil)
	resp, err := m.httpCli.Do(req)
	mcpTimedOut := false
	if err != nil {
		st.Online = false
		if isProbeTimeout(err) {
			mcpTimedOut = true
			st.StatusText = "离线（工具隧道无响应）"
		} else {
			st.StatusText = "离线（隧道未连接）"
		}
	} else {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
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
	}
	cancel()
	rdpWG.Wait()
	st.RDPOnline = rdpOnline

	if ctx.Err() == nil {
		now := m.now()
		evictMCP := false
		evictRDP := false
		m.staleMu.Lock()
		inGrace := m.recordTunnelObservationLocked(cfg.ID, st.Online || st.RDPOnline, mcpTimedOut || rdpTimedOut, now)
		if autoEvict {
			// 同一条 SSH 同时承载 MCP 和 RDP；若 MCP 正常而仅 RDP 超时，绝不累计故障或强杀共享隧道
			shared := cfg.SupportsRDP && cfg.RDPURL != ""
			stale := !inGrace && !st.Online && !st.RDPOnline && mcpTimedOut && (!shared || rdpTimedOut)
			if stale {
				last := m.lastStaleFailAt[cfg.ID]
				if last.IsZero() || now.Sub(last) >= m.staleFailMinIntervalDur() {
					m.staleTimeouts[cfg.ID]++
					m.lastStaleFailAt[cfg.ID] = now
					if shared && rdpTimedOut {
						m.staleRDPTimeouts[cfg.ID] = m.staleTimeouts[cfg.ID]
						m.lastStaleRDPFailAt[cfg.ID] = now
					}
					if m.staleTimeouts[cfg.ID] >= m.staleFailThresholdCount() {
						evictMCP = true
						evictRDP = shared && rdpTimedOut
						m.staleTimeouts[cfg.ID] = 0
						m.staleRDPTimeouts[cfg.ID] = 0
						delete(m.lastStaleFailAt, cfg.ID)
						delete(m.lastStaleRDPFailAt, cfg.ID)
					}
				}
			} else {
				m.staleTimeouts[cfg.ID] = 0
				m.staleRDPTimeouts[cfg.ID] = 0
				delete(m.lastStaleFailAt, cfg.ID)
				delete(m.lastStaleRDPFailAt, cfg.ID)
			}
		}
		m.staleMu.Unlock()
		if evictMCP || evictRDP {
			m.tryEvictStalePorts(cfg, evictMCP, evictRDP)
		}
	}
	return st, mcpTimedOut, rdpTimedOut
}

// ProbeAll 并发探测各终端在线状态，不隐瞒故障；若检测到连续半开僵死隧道则自动释放旧端口
func (m *NodeManager) ProbeAll(ctx context.Context) []NodeStatus {
	snapshot := m.ListNodes()
	res := make([]NodeStatus, len(snapshot))
	var wg sync.WaitGroup
	for i, n := range snapshot {
		wg.Add(1)
		go func(idx int, cfg NodeConfig) {
			defer wg.Done()
			st, _, _ := m.probeNode(ctx, cfg, true)
			res[idx] = st
		}(i, n)
	}
	wg.Wait()
	return res
}

// RecoverNode 主动探测并在检测到僵死半开 SSH 隧道占坑时立刻释放端口，供桌面端隧道快速重连
func (m *NodeManager) RecoverNode(ctx context.Context, nodeID string) (*NodeRecoverResult, error) {
	cfg, ok := m.FindNode(nodeID)
	if !ok {
		return nil, fmt.Errorf("未知设备: %s", nodeID)
	}
	st, mcpTimedOut, rdpTimedOut := m.probeNode(ctx, cfg, false)
	out := &NodeRecoverResult{
		Node:   st,
		Online: st.Online,
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.HasLocalMCP && cfg.SupportsRDP && cfg.RDPURL != "" && (st.Online != st.RDPOnline || mcpTimedOut != rdpTimedOut) {
		out.Reason = "partial_online"
		return out, nil
	}
	if st.Online && !rdpTimedOut {
		out.Reason = "already_online"
		return out, nil
	}
	if mcpTimedOut || rdpTimedOut {
		pids := m.tryEvictStalePorts(cfg, mcpTimedOut, rdpTimedOut)
		out.EvictedPIDs = pids
		out.Evicted = len(pids) > 0
		if out.Evicted {
			out.Reason = "evicted_stale_tunnel"
		} else {
			out.Reason = "stale_tunnel_cooldown_or_empty"
		}
		return out, nil
	}
	out.Reason = "tunnel_not_connected"
	return out, nil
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

	if cfg.IsCloudHost() {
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

	// 纯远程桌面节点（不挂载本地 MCP）时，走 RDP 文件服务列出远端目录
	if !cfg.HasLocalMCP && cfg.SupportsRDP && cfg.RDPURL != "" {
		listURL := fmt.Sprintf("%s/rdp/files/list?path=%s", strings.TrimRight(cfg.RDPURL, "/"), url.QueryEscape(target))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, listURL, nil)
		if err != nil {
			return "", "", nil, err
		}
		req.Header.Set("Authorization", "Bearer "+cfg.Token)
		resp, err := m.httpCli.Do(req)
		if err != nil {
			return "", "", nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode != http.StatusOK {
			return "", "", nil, fmt.Errorf("远端目录读取失败 HTTP %d", resp.StatusCode)
		}
		var payload struct {
			Path    string `json:"path"`
			Parent  string `json:"parent"`
			Entries []struct {
				Name  string `json:"name"`
				Path  string `json:"path"`
				IsDir bool   `json:"isDir"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return "", "", nil, err
		}
		curPath := strings.TrimSpace(payload.Path)
		if curPath == "" {
			curPath = target
		}
		var dirs []DirEntry
		for _, e := range payload.Entries {
			if !e.IsDir || e.Name == "" || strings.HasPrefix(e.Name, ".") {
				continue
			}
			full := e.Path
			if full == "" {
				full = joinRemotePath(cfg.OS, curPath, e.Name)
			}
			if isBlockedCloudPath(full) {
				continue
			}
			dirs = append(dirs, DirEntry{Name: e.Name, Path: full})
		}
		sort.Slice(dirs, func(i, j int) bool { return strings.ToLower(dirs[i].Name) < strings.ToLower(dirs[j].Name) })
		parent := payload.Parent
		if parent == "" {
			parent = parentRemotePath(cfg.OS, curPath)
		}
		return curPath, parent, dirs, nil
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
	if cfg.IsCloudHost() {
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
	if cfg.HasLocalMCP && cfg.BaseURL != "" {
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

// ProjectSkillItem 表示目标电脑上可按需调用的一个 Skill 索引条目（渐进式披露：只含元信息与目标机真实路径）
type ProjectSkillItem struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	SkillPath   string `json:"skillPath"`
	Scope       string `json:"scope"`  // project | global
	Source      string `json:"source"` // local | rdp | mcp
}

// ProjectSkillIndex 表示目标电脑 + 指定工作目录下的全部可用 Skill 索引
type ProjectSkillIndex struct {
	NodeID   string             `json:"nodeId"`
	Dir      string             `json:"dir"`
	Hash     string             `json:"hash,omitempty"`
	Source   string             `json:"source,omitempty"`
	Skills   []ProjectSkillItem `json:"skills"`
	Error    string             `json:"error,omitempty"`
	CachedAt int64              `json:"cachedAt,omitempty"`
}

const (
	skillCacheTTL    = 90 * time.Second
	maxSkillHeadRead = 4096
	maxSkillDescRune = 200
)

func trimSkillScalar(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'')) {
		s = s[1 : len(s)-1]
	}
	return strings.TrimSpace(s)
}

func truncateRunes(s string, maxLen int) string {
	s = strings.Join(strings.Fields(s), " ")
	rs := []rune(s)
	if len(rs) <= maxLen {
		return s
	}
	return strings.TrimSpace(string(rs[:maxLen])) + "…"
}

// parseSkillFrontmatter 解析 SKILL.md 顶部的 YAML frontmatter（支持单行与 >-/| 多行折行描述）
func parseSkillFrontmatter(raw, fallbackName string) (string, string) {
	raw = strings.TrimPrefix(raw, "\uFEFF")
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(raw, "\n")

	name := strings.TrimSpace(fallbackName)
	desc := ""
	bodyStart := 0

	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		endIdx := -1
		for i := 1; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if t == "---" || t == "..." {
				endIdx = i
				break
			}
		}
		if endIdx > 0 {
			bodyStart = endIdx + 1
			for i := 1; i < endIdx; i++ {
				ln := lines[i]
				trim := strings.TrimSpace(ln)
				if trim == "" || strings.HasPrefix(trim, "#") {
					continue
				}
				colon := strings.IndexByte(ln, ':')
				if colon <= 0 || ln[0] == ' ' || ln[0] == '\t' {
					continue
				}
				k := strings.ToLower(strings.TrimSpace(ln[:colon]))
				v := strings.TrimSpace(ln[colon+1:])
				if k == "name" && v != "" {
					if parsed := trimSkillScalar(v); parsed != "" {
						name = parsed
					}
				} else if k == "description" {
					if v == ">" || v == ">-" || v == "|" || v == "|-" || v == "" {
						var block []string
						for j := i + 1; j < endIdx; j++ {
							sub := lines[j]
							if strings.TrimSpace(sub) == "" {
								continue
							}
							if sub[0] == ' ' || sub[0] == '\t' {
								block = append(block, strings.TrimSpace(sub))
								i = j
							} else {
								break
							}
						}
						desc = strings.Join(block, " ")
					} else {
						desc = trimSkillScalar(v)
					}
				}
			}
		}
	}

	// 若 frontmatter 未提供 description，从正文提取首个非标题段落
	if desc == "" {
		for i := bodyStart; i < len(lines); i++ {
			t := strings.TrimSpace(lines[i])
			if t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, "---") || strings.HasPrefix(t, "```") {
				continue
			}
			desc = t
			break
		}
	}
	if desc == "" {
		desc = "按需读取 SKILL.md 获取使用说明"
	}
	return name, truncateRunes(desc, maxSkillDescRune)
}

func deriveNodeHomeDir(cfg NodeConfig, projectDir string) string {
	if cfg.IsCloudHost() {
		if h, err := os.UserHomeDir(); err == nil && strings.TrimSpace(h) != "" {
			return h
		}
		return "/root"
	}
	candidates := []string{cfg.DefaultDir, projectDir}
	if cfg.OS == "windows" {
		for _, raw := range candidates {
			norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), "/", "\\"), "\\")
			parts := strings.Split(norm, "\\")
			if len(parts) >= 3 && strings.EqualFold(parts[1], "Users") && parts[2] != "" {
				return parts[0] + "\\" + parts[1] + "\\" + parts[2]
			}
		}
		return strings.TrimSpace(cfg.DefaultDir)
	}
	for _, raw := range candidates {
		norm := strings.TrimRight(strings.TrimSpace(raw), "/")
		parts := strings.Split(norm, "/")
		if len(parts) >= 3 && parts[1] == "Users" && parts[2] != "" {
			return "/Users/" + parts[2]
		}
		if len(parts) >= 3 && parts[1] == "home" && parts[2] != "" {
			return "/home/" + parts[2]
		}
	}
	return strings.TrimSpace(cfg.DefaultDir)
}

type skillRootSpec struct {
	dir   string
	scope string // project | global
}

func buildSkillRootSpecs(cfg NodeConfig, projectDir string) []skillRootSpec {
	var roots []skillRootSpec
	seen := make(map[string]struct{})
	add := func(dir, scope string) {
		dir = strings.TrimSpace(dir)
		if dir == "" || isBlockedCloudPath(dir) {
			return
		}
		norm := strings.ToLower(strings.TrimRight(strings.ReplaceAll(dir, "\\", "/"), "/"))
		if _, dup := seen[norm]; dup {
			return
		}
		seen[norm] = struct{}{}
		roots = append(roots, skillRootSpec{dir: dir, scope: scope})
	}

	if pdir := strings.TrimSpace(projectDir); pdir != "" {
		add(joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, pdir, ".agents"), "skills"), "project")
		add(joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, pdir, ".agent"), "skills"), "project")
		add(joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, pdir, ".claude"), "skills"), "project")
	}

	if home := deriveNodeHomeDir(cfg, projectDir); home != "" {
		add(joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, home, ".agents"), "skills"), "global")
		add(joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, home, ".codex"), "skills"), "global")
		add(joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, home, ".gemini"), "antigravity"), "skills"), "global")
		add(joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, home, ".gemini"), "config"), "skills"), "global")
	}
	return roots
}

type skillCandidate struct {
	folderName string
	skillPath  string
	scope      string
}

func (m *NodeManager) listSkillSubdirsRemote(ctx context.Context, cfg NodeConfig, rootDir string) ([]string, string) {
	// 优先走 RDP 文件列表（~15ms）；若返回 404 则目录不存在直接跳过；
	// 若返回 200 但目录项为 0（例如目录内全是软链，macOS attributesOfItem 不跟踪符号链接）或 RDP 不可达，再回退 MCP list_directory
	if cfg.SupportsRDP && cfg.RDPURL != "" {
		listCtx, cancel := context.WithTimeout(ctx, 1800*time.Millisecond)
		listURL := fmt.Sprintf("%s/rdp/files/list?path=%s", cfg.RDPURL, url.QueryEscape(rootDir))
		req, err := http.NewRequestWithContext(listCtx, http.MethodGet, listURL, nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			resp, rerr := m.httpCli.Do(req)
			cancel()
			if rerr == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusForbidden {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					return nil, "rdp"
				}
				if resp.StatusCode == http.StatusOK {
					var listed struct {
						Entries []struct {
							Name  string `json:"name"`
							IsDir bool   `json:"isDir"`
						} `json:"entries"`
					}
					if json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&listed) == nil {
						var dirs []string
						for _, e := range listed.Entries {
							if e.IsDir && e.Name != "" && !strings.HasPrefix(e.Name, ".") {
								dirs = append(dirs, e.Name)
							}
						}
						if len(dirs) > 0 {
							return dirs, "rdp"
						}
					}
				}
			}
		} else {
			cancel()
		}
	}

	if !cfg.HasLocalMCP || cfg.BaseURL == "" {
		return nil, ""
	}
	mcpCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()
	raw, err := m.callDesktopCommanderTool(mcpCtx, cfg, "list_directory", map[string]any{
		"path":  rootDir,
		"depth": 1,
	})
	if err != nil {
		return nil, ""
	}
	var dirs []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[DIR]") {
			continue
		}
		name := strings.TrimSpace(strings.TrimPrefix(line, "[DIR]"))
		if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
			continue
		}
		dirs = append(dirs, name)
	}
	return dirs, "mcp"
}

func (m *NodeManager) readSkillHeadRemote(ctx context.Context, cfg NodeConfig, skillPath string) (string, string, bool) {
	if cfg.SupportsRDP && cfg.RDPURL != "" {
		dlCtx, cancel := context.WithTimeout(ctx, 2000*time.Millisecond)
		dlURL := fmt.Sprintf("%s/rdp/files/download?path=%s", cfg.RDPURL, url.QueryEscape(skillPath))
		req, err := http.NewRequestWithContext(dlCtx, http.MethodGet, dlURL, nil)
		if err == nil {
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			resp, rerr := m.httpCli.Do(req)
			cancel()
			if rerr == nil {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					data, derr := io.ReadAll(io.LimitReader(resp.Body, maxSkillHeadRead))
					if derr == nil && len(data) > 0 {
						return string(data), "rdp", true
					}
				}
				if resp.StatusCode == http.StatusNotFound {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
					return "", "rdp", false
				}
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			}
		} else {
			cancel()
		}
	}

	if !cfg.HasLocalMCP || cfg.BaseURL == "" {
		return "", "", false
	}
	mcpCtx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()
	raw, err := m.callDesktopCommanderTool(mcpCtx, cfg, "read_file", map[string]any{
		"path":   skillPath,
		"offset": 0,
		"length": 60,
	})
	if err != nil {
		return "", "", false
	}
	return stripDesktopCommanderHeader(raw), "mcp", true
}

func finalizeSkillIndex(nodeID, dir, source string, items []ProjectSkillItem) ProjectSkillIndex {
	if items == nil {
		items = []ProjectSkillItem{}
	}
	// 项目级 Skill 排在最前，同级别按名称字母序排列
	sort.Slice(items, func(i, j int) bool {
		if items[i].Scope != items[j].Scope {
			return items[i].Scope == "project"
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	var hb strings.Builder
	for _, it := range items {
		hb.WriteString(it.Scope)
		hb.WriteByte('|')
		hb.WriteString(it.Name)
		hb.WriteByte('|')
		hb.WriteString(it.SkillPath)
		hb.WriteByte('|')
		hb.WriteString(it.Description)
		hb.WriteByte('\n')
	}
	sum := sha256.Sum256([]byte(hb.String()))
	return ProjectSkillIndex{
		NodeID:   nodeID,
		Dir:      dir,
		Hash:     hex.EncodeToString(sum[:8]),
		Source:   source,
		Skills:   items,
		CachedAt: time.Now().UnixMilli(),
	}
}

// ReadProjectSkills 自动扫描目标电脑（项目级 + 全局级）可用 Skill 并生成轻量渐进式索引
func (m *NodeManager) ReadProjectSkills(ctx context.Context, nodeID, projectDir string, forceRefresh bool) ProjectSkillIndex {
	dir := strings.TrimSpace(projectDir)
	empty := ProjectSkillIndex{NodeID: nodeID, Dir: dir, Skills: []ProjectSkillItem{}}
	cfg, ok := m.FindNode(nodeID)
	if !ok || (dir != "" && isBlockedCloudPath(dir)) {
		return empty
	}

	cacheKey := nodeID + "|" + dir
	if !forceRefresh {
		m.skillCacheMu.Lock()
		if cached, hit := m.skillCache[cacheKey]; hit && time.Since(time.UnixMilli(cached.CachedAt)) < skillCacheTTL {
			m.skillCacheMu.Unlock()
			return cached
		}
		m.skillCacheMu.Unlock()
	}

	roots := buildSkillRootSpecs(cfg, dir)
	if len(roots) == 0 {
		return empty
	}

	// 1. 腾讯云本机直接读盘
	if cfg.IsCloudHost() {
		seen := make(map[string]struct{})
		var items []ProjectSkillItem
		for _, root := range roots {
			entries, err := os.ReadDir(root.dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				name := e.Name()
				if strings.HasPrefix(name, ".") {
					continue
				}
				key := strings.ToLower(name)
				if _, dup := seen[key]; dup {
					continue
				}
				skillPath := filepath.Join(root.dir, name, "SKILL.md")
				st, serr := os.Stat(skillPath)
				if serr != nil || st.IsDir() {
					continue
				}
				fp, ferr := os.Open(skillPath)
				if ferr != nil {
					continue
				}
				raw, _ := io.ReadAll(io.LimitReader(fp, maxSkillHeadRead))
				fp.Close()
				sName, sDesc := parseSkillFrontmatter(string(raw), name)
				seen[key] = struct{}{}
				seen[strings.ToLower(sName)] = struct{}{}
				items = append(items, ProjectSkillItem{
					Name:        sName,
					Description: sDesc,
					SkillPath:   skillPath,
					Scope:       root.scope,
					Source:      "local",
				})
			}
		}
		res := finalizeSkillIndex(nodeID, dir, "local", items)
		m.skillCacheMu.Lock()
		m.skillCache[cacheKey] = res
		m.skillCacheMu.Unlock()
		return res
	}

	if cfg.Token == "" {
		return empty
	}

	// 2. 远端节点并发扫描各候选 Skill 根目录
	type rootRes struct {
		dirs   []string
		source string
	}
	rootResults := make([]rootRes, len(roots))
	var rwg sync.WaitGroup
	for i, rt := range roots {
		rwg.Add(1)
		go func(idx int, spec skillRootSpec) {
			defer rwg.Done()
			ds, src := m.listSkillSubdirsRemote(ctx, cfg, spec.dir)
			rootResults[idx] = rootRes{dirs: ds, source: src}
		}(i, rt)
	}
	rwg.Wait()

	// 按项目级 > 全局级顺序去重汇总候选 Skill
	seenFolder := make(map[string]struct{})
	var candidates []skillCandidate
	primarySource := ""
	for i, rt := range roots {
		if primarySource == "" && rootResults[i].source != "" {
			primarySource = rootResults[i].source
		}
		for _, folder := range rootResults[i].dirs {
			fk := strings.ToLower(folder)
			if _, dup := seenFolder[fk]; dup {
				continue
			}
			seenFolder[fk] = struct{}{}
			skillFile := joinRemotePath(cfg.OS, joinRemotePath(cfg.OS, rt.dir, folder), "SKILL.md")
			candidates = append(candidates, skillCandidate{
				folderName: folder,
				skillPath:  skillFile,
				scope:      rt.scope,
			})
		}
	}

	if len(candidates) == 0 {
		res := finalizeSkillIndex(nodeID, dir, primarySource, nil)
		m.skillCacheMu.Lock()
		m.skillCache[cacheKey] = res
		m.skillCacheMu.Unlock()
		return res
	}

	// 3. 限制 8 并发批量读取每个 SKILL.md 前 4KB 解析元信息
	sem := make(chan struct{}, 8)
	var mu sync.Mutex
	var items []ProjectSkillItem
	var fwg sync.WaitGroup
	for _, cand := range candidates {
		fwg.Add(1)
		go func(c skillCandidate) {
			defer fwg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			raw, src, ok := m.readSkillHeadRemote(ctx, cfg, c.skillPath)
			if !ok {
				return
			}
			sName, sDesc := parseSkillFrontmatter(raw, c.folderName)
			mu.Lock()
			if primarySource == "" && src != "" {
				primarySource = src
			}
			items = append(items, ProjectSkillItem{
				Name:        sName,
				Description: sDesc,
				SkillPath:   c.skillPath,
				Scope:       c.scope,
				Source:      src,
			})
			mu.Unlock()
		}(cand)
	}
	fwg.Wait()

	// 按 Skill 声明名再次去重（优先保留项目级）
	sort.Slice(items, func(i, j int) bool {
		if items[i].Scope != items[j].Scope {
			return items[i].Scope == "project"
		}
		return strings.ToLower(items[i].Name) < strings.ToLower(items[j].Name)
	})
	deduped := make([]ProjectSkillItem, 0, len(items))
	seenName := make(map[string]struct{}, len(items))
	for _, it := range items {
		nk := strings.ToLower(it.Name)
		if _, dup := seenName[nk]; dup {
			continue
		}
		seenName[nk] = struct{}{}
		deduped = append(deduped, it)
	}

	res := finalizeSkillIndex(nodeID, dir, primarySource, deduped)
	m.skillCacheMu.Lock()
	m.skillCache[cacheKey] = res
	m.skillCacheMu.Unlock()
	return res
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
