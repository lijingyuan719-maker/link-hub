package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFTSIndexer_SyncSearchAndFallback(t *testing.T) {
	hub, mgr, root := newTestHubAndAssistants(t)
	ctx := context.Background()

	list := mgr.List()
	target := list[0]
	sess, _, err := mgr.OpenSession(ctx, target.ID)
	if err != nil {
		t.Fatalf("打开助理会话失败: %v", err)
	}

	// 写入一条包含中文子串与超大工具输出（>10KB）的会话消息并落盘
	hugeToolOut := "ERROR_TOKEN_ALPHA_9981 " + strings.Repeat("工具输出日志行_", 1500) + " TAIL_OVER_8KB_MARK"
	hub.mu.Lock()
	rec := hub.sessions[sess.ID]
	rec.Messages = append(rec.Messages,
		HubMessage{
			ID:        "m1",
			Role:      "user",
			CreatedAt: time.Now().UnixMilli(),
			Text:      "请帮我排查海光算力节点的显存碎片问题",
		},
		HubMessage{
			ID:        "m2",
			Role:      "assistant",
			CreatedAt: time.Now().UnixMilli() + 1000,
			Parts: []HubPart{
				{Type: "text", Text: "已定位到声纹门控阈值与双路并行参数配置异常。"},
				{Type: "tool", ToolName: "run_command", Output: hugeToolOut},
			},
		},
	)
	if err := hub.saveLocked(rec); err != nil {
		hub.mu.Unlock()
		t.Fatalf("保存测试会话失败: %v", err)
	}
	sessFile := hub.paths[sess.ID]
	hub.mu.Unlock()

	// 1. 若本机 Python3 SQLite 支持 FTS5 + trigram，则直接对真实 deploy/link-fts.py 做端到端验证
	scriptPath := filepath.Clean("../deploy/link-fts.py")
	dbPath := filepath.Join(root, "search_index.sqlite3")
	if canRunPythonTrigram(scriptPath) {
		if err := os.Chmod(scriptPath, 0755); err != nil {
			t.Logf("chmod link-fts.py: %v", err)
		}
		fts := NewFTSIndexer(scriptPath, dbPath, filepath.Join(root, "chats"), filepath.Join(root, "assistants"), filepath.Join(root, "hub-assistants.json"))
		fts.debounce = 20 * time.Millisecond
		hub.SetFTSIndexer(fts)
		mgr.SetFTSIndexer(fts)

		fts.NotifySessionSaved(sessFile)
		fts.FlushPending(ctx)

		// 中文 4 字子串应走 trigram 命中
		hits := hub.SearchAssistantMessages(target.ID, []string{sess.ID}, "声纹门控", 10)
		if len(hits) == 0 || !strings.Contains(hits[0].Snippet, "声纹门控") {
			t.Fatalf("双 FTS5 中文子串检索未命中: %+v", hits)
		}
		// 2 字短中文词（"显存"）应通过索引范围精确匹配命中
		shortHits := hub.SearchAssistantMessages(target.ID, []string{sess.ID}, "显存", 10)
		if len(shortHits) == 0 || !strings.Contains(shortHits[0].Snippet, "显存") {
			t.Fatalf("双 FTS5 短中文词检索未命中: %+v", shortHits)
		}
		// 8KB 以内的工具输出词元应命中，超出 8KB 尾部标记不应被索引
		toolHits := hub.SearchAssistantMessages(target.ID, []string{sess.ID}, "ERROR_TOKEN_ALPHA_9981", 10)
		if len(toolHits) == 0 || toolHits[0].Role != "tool" {
			t.Fatalf("前 8KB 工具输出应可通过 messages_fts 检索到: %+v", toolHits)
		}
		overHits := hub.SearchAssistantMessages(target.ID, []string{sess.ID}, "TAIL_OVER_8KB_MARK", 10)
		if len(overHits) != 0 {
			t.Fatalf("超过 8KB 截断线的工具输出不应被索引: %+v", overHits)
		}
	}

	// 2. 验证外部脚本失败时，SearchAssistantMessages 明确回退原生扫描且不丢结果
	brokenBin := filepath.Join(root, "broken-fts.sh")
	if err := os.WriteFile(brokenBin, []byte("#!/bin/sh\necho 'simulated index corruption' >&2\nexit 2\n"), 0755); err != nil {
		t.Fatalf("写入模拟故障脚本失败: %v", err)
	}
	brokenFTS := NewFTSIndexer(brokenBin, dbPath, filepath.Join(root, "chats"), filepath.Join(root, "assistants"), filepath.Join(root, "hub-assistants.json"))
	hub.SetFTSIndexer(brokenFTS)

	fallbackHits := hub.SearchAssistantMessages(target.ID, []string{sess.ID}, "声纹门控", 10)
	if len(fallbackHits) == 0 || !strings.Contains(fallbackHits[0].Snippet, "声纹门控") {
		t.Fatalf("link-fts 故障时应回退原生扫描并命中记录: %+v", fallbackHits)
	}

	// 3. 验证脚本不存在时，NotifySessionSaved 跳过且原生检索正常
	missingFTS := NewFTSIndexer(filepath.Join(root, "no-such-link-fts"), dbPath, "", "", "")
	hub.SetFTSIndexer(missingFTS)
	missingFTS.NotifySessionSaved(sessFile)
	nativeHits := hub.SearchAssistantMessages(target.ID, []string{sess.ID}, "海光算力", 10)
	if len(nativeHits) == 0 {
		t.Fatalf("未安装 link-fts 时应保持原生检索可用")
	}
}

func canRunPythonTrigram(scriptPath string) bool {
	if _, err := os.Stat(scriptPath); err != nil {
		return false
	}
	cmd := exec.Command("python3", "-c", "import sqlite3; c=sqlite3.connect(':memory:'); c.execute(\"CREATE VIRTUAL TABLE t USING fts5(x, tokenize='trigram')\")")
	return cmd.Run() == nil
}
