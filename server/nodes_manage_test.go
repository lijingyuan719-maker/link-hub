package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNodeManagerDynamicCRUDAndAgyMCPSync(t *testing.T) {
	tmp := t.TempDir()
	nodesPath := filepath.Join(tmp, "hub-nodes.json")
	mcpCfgPath := filepath.Join(tmp, "mcp_config.json")
	favPath := filepath.Join(tmp, "hub-favorites.json")

	// 预先写入一个非托管的外部 MCP 条目，验证同步节点时不会被误删
	seedMCP := `{"mcpServers":{"custom_external":{"serverUrl":"http://127.0.0.1:9999/mcp","disabled":false}}}`
	if err := os.WriteFile(mcpCfgPath, []byte(seedMCP), 0600); err != nil {
		t.Fatalf("写入种子 mcp_config.json 失败: %v", err)
	}

	nm := NewNodeManager("tok-mac", "tok-win", favPath)
	if err := nm.ConfigurePersistence(nodesPath, mcpCfgPath); err != nil {
		t.Fatalf("初始化持久化失败: %v", err)
	}

	// 1. 新增第二台 Windows（自定义名称 + 别称 + 备注），验证端口自动分配 18103/18203 与 agy MCP 自动写入
	created, setup, err := nm.CreateNode(NodeCreateInput{
		Name:       "家里游戏本",
		Aliases:    []string{"家里电脑", "台式机"},
		OS:         "windows",
		DefaultDir: `D:\work`,
		Notes:      "放家里书房，装了 4090",
	})
	if err != nil {
		t.Fatalf("新增自定义设备失败: %v", err)
	}
	if created.ID != "win-2" {
		t.Fatalf("期望自动生成 ID=win-2，实际=%q", created.ID)
	}
	if created.MCPPort != 18103 || created.RDPPort != 18203 {
		t.Fatalf("期望自动分配成对端口 18103/18203，实际=%d/%d", created.MCPPort, created.RDPPort)
	}
	if created.Token == "" || setup == nil || setup.Token != created.Token {
		t.Fatalf("期望自动生成令牌并返回完整 setup 配置")
	}
	if !setup.AgyMCPSynced {
		t.Fatalf("期望自动同步写入 agy mcp_config.json")
	}

	// 校验按名称、别称、ID 均可精准命中
	for _, q := range []string{"win-2", "家里游戏本", "家里电脑", "台式机"} {
		hit, ok := nm.ResolveNode(q)
		if !ok || hit.ID != "win-2" {
			t.Fatalf("ResolveNode(%q) 期望命中 win-2，实际 ok=%v id=%q", q, ok, hit.ID)
		}
	}

	// 校验 agy mcp_config.json 同时包含新设备 MCP 与既有外部 MCP
	readMCPServers := func() map[string]any {
		raw, rerr := os.ReadFile(mcpCfgPath)
		if rerr != nil {
			t.Fatalf("读取 mcp_config.json 失败: %v", rerr)
		}
		var doc map[string]any
		if uerr := json.Unmarshal(raw, &doc); uerr != nil {
			t.Fatalf("解析 mcp_config.json 失败: %v", uerr)
		}
		return doc["mcpServers"].(map[string]any)
	}
	servers := readMCPServers()
	for _, key := range []string{"custom_external", "mac_desktop", "win_gui", "win_2_desktop", "win_2_gui", "win_2_chrome"} {
		if _, ok := servers[key]; !ok {
			t.Fatalf("mcp_config.json 缺少预期条目 %q", key)
		}
	}

	// 2. 重命名内置节点（把 mac 改成「主力本」+ 别称「随身本」）并校验重加载持久化
	newMacName := "主力本"
	newMacAliases := []string{"随身本"}
	updatedMac, _, err := nm.UpdateNode("mac", NodeUpdateInput{
		Name:    &newMacName,
		Aliases: &newMacAliases,
	})
	if err != nil {
		t.Fatalf("重命名内置节点 mac 失败: %v", err)
	}
	if updatedMac.Name != "主力本" {
		t.Fatalf("重命名未生效: %+v", updatedMac)
	}
	if hit, ok := nm.ResolveNode("随身本"); !ok || hit.ID != "mac" {
		t.Fatalf("按新别称解析 mac 失败: ok=%v hit=%+v", ok, hit)
	}

	// 模拟重启后从 hub-nodes.json 恢复
	nm2 := NewNodeManager("tok-mac", "tok-win", favPath)
	if err := nm2.ConfigurePersistence(nodesPath, mcpCfgPath); err != nil {
		t.Fatalf("重启加载 hub-nodes.json 失败: %v", err)
	}
	if hit, ok := nm2.ResolveNode("家里游戏本"); !ok || hit.ID != "win-2" || hit.MCPPort != 18103 {
		t.Fatalf("重启后未恢复自定义设备: ok=%v hit=%+v", ok, hit)
	}
	if hit, ok := nm2.ResolveNode("主力本"); !ok || hit.ID != "mac" {
		t.Fatalf("重启后未保留 mac 重命名: ok=%v hit=%+v", ok, hit)
	}

	// 3. 删除自定义设备，验证 mcp_config.json 中对应条目自动清理且外部 MCP 与内置设备不受影响
	if err := nm2.DeleteNode("mac"); err == nil {
		t.Fatalf("内置设备 mac 应禁止删除")
	}
	if err := nm2.DeleteNode("win-2"); err != nil {
		t.Fatalf("删除自定义设备 win-2 失败: %v", err)
	}
	serversAfter := readMCPServers()
	if _, exists := serversAfter["win_2_desktop"]; exists {
		t.Fatalf("删除设备后应自动清理 win_2_desktop")
	}
	if _, exists := serversAfter["custom_external"]; !exists {
		t.Fatalf("删除设备不应误删外部手工 MCP 条目")
	}
}

func TestDesktopSetupRoundTrip(t *testing.T) {
	nm := NewNodeManager("mac-test", "win-test", filepath.Join(t.TempDir(), "fav.json"))
	for _, osName := range []string{"windows", "macos"} {
		for _, useMCP := range []bool{true, false} {
			cfg := NodeConfig{ID: "desk-2", Name: "第二台", OS: osName, Token: "test-token", HasLocalMCP: useMCP, SupportsRDP: true, MCPPort: 18103, RDPPort: 18203}
			b := nm.BuildSetupBundle(cfg)
			var node struct {
				McpConfig, SshKey string
				SshForwards       []string
			}
			var proxy struct {
				McpProxy struct {
					Options             struct{ AuthTokens []string }
					Addr, BaseURL, Type string
				}
				McpServers map[string]any
			}
			if err := json.Unmarshal([]byte(b.NodeJSON), &node); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(b.MCPProxyJSON), &proxy); err != nil {
				t.Fatal(err)
			}
			tokens := proxy.McpProxy.Options.AuthTokens
			if node.McpConfig == "" || node.SshKey == "" || len(tokens) != 1 || tokens[0] != cfg.Token {
				t.Fatalf("%s 身份字段与客户端不一致", osName)
			}
			if useMCP != (len(proxy.McpServers) > 0) || proxy.McpProxy.BaseURL != "http://"+proxy.McpProxy.Addr || proxy.McpProxy.Type != "streamable-http" {
				t.Fatal("代理配置与开关不一致")
			}
			if useMCP && (len(node.SshForwards) != 2 || !strings.HasSuffix(node.SshForwards[0], proxy.McpProxy.Addr)) {
				t.Fatal("代理地址和隧道不符")
			}
		}
	}
}

func TestPromptRosterAndPureRDPNodeProbe(t *testing.T) {
	rdpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_health" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer rdpSrv.Close()

	nm := NewNodeManager("tok-mac", "tok-win", filepath.Join(t.TempDir(), "fav.json"))
	falseVal := false
	trueVal := true
	rdpOnly, _, err := nm.CreateNode(NodeCreateInput{
		ID:          "win-lab",
		Name:        "实验室测试机",
		Aliases:     []string{"测试机"},
		OS:          "windows",
		HasLocalMCP: &falseVal,
		SupportsRDP: &trueVal,
		Notes:       "仅看屏与传文件",
	})
	if err != nil {
		t.Fatalf("创建纯 RDP 节点失败: %v", err)
	}
	// 将测试节点 RDPURL 指向本地 httptest
	nm.mu.Lock()
	for i := range nm.nodes {
		if nm.nodes[i].ID == rdpOnly.ID {
			nm.nodes[i].RDPURL = rdpSrv.URL
		}
	}
	nm.mu.Unlock()

	statuses := nm.ProbeAll(context.Background())
	var found NodeStatus
	for _, st := range statuses {
		if st.ID == "win-lab" {
			found = st
		}
	}
	if !found.Online || !found.RDPOnline || !strings.Contains(found.StatusText, "仅远程桌面") {
		t.Fatalf("纯 RDP 节点探测异常: %+v", found)
	}

	roster := formatDeviceRosterPrompt(statuses)
	if !strings.Contains(roster, "实验室测试机") || !strings.Contains(roster, "别称=测试机") || !strings.Contains(roster, "仅远程桌面模式") {
		t.Fatalf("设备名录提示词未包含预期自定义名称或别称:\n%s", roster)
	}
}
