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

func TestReadProjectAgentMD_LocalAndBlocked(t *testing.T) {
	tmp := t.TempDir()
	// 同时存在 Agent.md 与 AGENTS.md 时优先选择 AGENTS.md
	_ = os.WriteFile(filepath.Join(tmp, "Agent.md"), []byte("low prio"), 0644)
	_ = os.WriteFile(filepath.Join(tmp, "AGENTS.md"), []byte("\uFEFF# 项目规则\n必须使用中文注释。\n"), 0644)

	nm := NewNodeManager("", "", filepath.Join(tmp, "fav.json"))
	rule := nm.ReadProjectAgentMD(context.Background(), "cloud", tmp)
	if !rule.Found || rule.FileName != "AGENTS.md" || rule.Source != "local" {
		t.Fatalf("本地读取失败: %+v", rule)
	}
	if !strings.Contains(rule.Content, "必须使用中文注释") || strings.HasPrefix(rule.Content, "\uFEFF") {
		t.Fatalf("内容或 BOM 处理异常: %q", rule.Content)
	}

	// 拦截云盘按需占位目录
	blocked := nm.ReadProjectAgentMD(context.Background(), "cloud", "/Users/demo/Library/CloudStorage/OneDrive")
	if blocked.Found {
		t.Fatalf("云盘占位目录未被拦截: %+v", blocked)
	}
}

func TestReadProjectAgentMD_RDPAndMCPFallback(t *testing.T) {
	// 1. 测试 RDP 极速文件通道
	rdpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rdp/files/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"entries": []map[string]any{
					{"name": "README.md", "path": "/proj/README.md", "isDir": false},
					{"name": "Agent.md", "path": "/proj/Agent.md", "isDir": false},
				},
			})
		case "/rdp/files/download":
			_, _ = w.Write([]byte("RDP 规则正文"))
		default:
			w.WriteHeader(404)
		}
	}))
	defer rdpSrv.Close()

	nm := NewNodeManager("tok-1", "", filepath.Join(t.TempDir(), "fav.json"))
	nm.nodes[0].RDPURL = rdpSrv.URL
	nm.nodes[0].BaseURL = "http://127.0.0.1:1"

	r1 := nm.ReadProjectAgentMD(context.Background(), "mac", "/proj")
	if !r1.Found || r1.Source != "rdp" || r1.FileName != "Agent.md" || r1.Content != "RDP 规则正文" {
		t.Fatalf("RDP 通道读取异常: %+v", r1)
	}

	// 2. 测试 RDP 不可达时自动回退至 MCP desktop-commander
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		method, _ := req["method"].(string)
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{}})
			return
		}
		params, _ := req["params"].(map[string]any)
		name, _ := params["name"].(string)
		text := ""
		if name == "list_directory" {
			text = "[DIR] src\n[FILE] AGENTS.md\n"
		} else if name == "read_file" {
			text = "[Reading 2 lines from start (total: 2 lines, 0 remaining)]\n\n# MCP 规则\n禁止静默兜底"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      2,
			"result": map[string]any{
				"isError": false,
				"content": []map[string]any{{"type": "text", "text": text}},
			},
		})
	}))
	defer mcpSrv.Close()

	nm.nodes[0].RDPURL = "http://127.0.0.1:1"
	nm.nodes[0].BaseURL = mcpSrv.URL
	r2 := nm.ReadProjectAgentMD(context.Background(), "mac", "/proj")
	if !r2.Found || r2.Source != "mcp" || r2.FileName != "AGENTS.md" || r2.Content != "# MCP 规则\n禁止静默兜底" {
		t.Fatalf("MCP 回退读取异常: %+v", r2)
	}
}

func TestParseSkillFrontmatterAndLocalSkills(t *testing.T) {
	raw := "---\nname: wiki-worklog\ndescription: >-\n  记录和检索跨项目的\n  长期工作记录。\n---\n# Body\n"
	name, desc := parseSkillFrontmatter(raw, "fallback")
	if name != "wiki-worklog" || desc != "记录和检索跨项目的 长期工作记录。" {
		t.Fatalf("frontmatter 解析异常: name=%q desc=%q", name, desc)
	}

	tmp := t.TempDir()
	projSkill := filepath.Join(tmp, ".agents", "skills", "demo-skill")
	_ = os.MkdirAll(projSkill, 0755)
	_ = os.WriteFile(filepath.Join(projSkill, "SKILL.md"), []byte("---\nname: demo-skill\ndescription: 本地测试技能\n---\n正文"), 0644)

	nm := NewNodeManager("", "", filepath.Join(tmp, "fav.json"))
	idx := nm.ReadProjectSkills(context.Background(), "cloud", tmp, true)
	found := false
	for _, sk := range idx.Skills {
		if sk.Name == "demo-skill" && sk.Scope == "project" && sk.Description == "本地测试技能" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("未扫描到项目级本地 Skill: %+v", idx.Skills)
	}
}

func TestAGYAdapter_SetSessionArchivedPreservesData(t *testing.T) {
	tmp := t.TempDir()
	nm := NewNodeManager("", "", filepath.Join(tmp, "fav.json"))
	ad := NewAGYAdapter("/bin/false", tmp, "", filepath.Join(tmp, "chats"), nm)
	sess, err := ad.CreateSession(context.Background(), "归档测试会话", "mac", "/tmp/demo", nil)
	if err != nil {
		t.Fatalf("创建会话失败: %v", err)
	}
	if err := ad.SetSessionArchived(context.Background(), sess.ID, true); err != nil {
		t.Fatalf("归档会话失败: %v", err)
	}
	got, err := ad.GetSession(context.Background(), sess.ID)
	if err != nil || !got.Archived || got.ArchivedAt == 0 {
		t.Fatalf("归档状态异常: got=%+v err=%v", got, err)
	}
	// 重载磁盘归档验证数据未丢失且状态持久
	ad2 := NewAGYAdapter("/bin/false", tmp, "", filepath.Join(tmp, "chats"), nm)
	reloaded, err := ad2.GetSession(context.Background(), sess.ID)
	if err != nil || !reloaded.Archived || reloaded.Title != "归档测试会话" {
		t.Fatalf("重启重载后归档会话丢失或状态错误: reloaded=%+v err=%v", reloaded, err)
	}
	if err := ad2.SetSessionArchived(context.Background(), sess.ID, false); err != nil {
		t.Fatalf("取消归档失败: %v", err)
	}
	restored, _ := ad2.GetSession(context.Background(), sess.ID)
	if restored.Archived || restored.ArchivedAt != 0 {
		t.Fatalf("恢复后归档状态未清零: %+v", restored)
	}
}
