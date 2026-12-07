package main

import (
	"context"
	"strings"
	"testing"
)

func TestCleanGeneratedTitle(t *testing.T) {
	cases := map[string]string{
		"「远程桌面首帧卡死修复」":           "远程桌面首帧卡死修复",
		"Fetching...\n1. 侧边栏样式与表格滚动优化。": "侧边栏样式与表格滚动优化",
		"\"Link 远程桌面与对话整理升级\"":     "Link 远程桌面与对话整理升级",
	}
	for in, want := range cases {
		if got := cleanGeneratedTitle(in); got != want {
			t.Fatalf("cleanGeneratedTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAGYAdapter_ForkSession(t *testing.T) {
	dir := t.TempDir()
	a := NewAGYAdapter("/bin/false", dir, "", dir, NewNodeManager(dir+"/nodes.json", dir+"/favs.json", dir))

	sess, err := a.CreateSession(context.Background(), "原对话", "mac", "/tmp/demo", &ModelRef{ProviderID: "agy", ID: "gemini-4-neon-high"})
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	a.mu.Lock()
	rec := a.sessions[sess.ID]
	rec.Messages = []HubMessage{
		{ID: "m1", Role: "user", Text: "第一条问题"},
		{ID: "m2", Role: "assistant", Parts: []HubPart{{Type: "text", Text: "第一条回答"}}},
		{ID: "m3", Role: "user", Text: "第二条问题"},
		{ID: "m4", Role: "assistant", Parts: []HubPart{{Type: "text", Text: "第二条回答"}}},
	}
	a.mu.Unlock()

	forked, err := a.ForkSession(context.Background(), sess.ID, "m2")
	if err != nil {
		t.Fatalf("ForkSession failed: %v", err)
	}
	if forked.ID == sess.ID {
		t.Fatalf("分叉会话应生成新 ID")
	}
	if forked.ForkedFrom != sess.ID {
		t.Fatalf("ForkedFrom = %q, want %q", forked.ForkedFrom, sess.ID)
	}
	if !strings.HasPrefix(forked.Title, "⑂ ") {
		t.Fatalf("分叉标题应带 ⑂ 前缀: %q", forked.Title)
	}

	msgs, err := a.GetMessages(context.Background(), forked.ID)
	if err != nil {
		t.Fatalf("GetMessages failed: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("分叉到 m2 后应保留 2 条消息，实际 %d", len(msgs))
	}

	a.mu.Lock()
	forkRec := a.sessions[forked.ID]
	pending := forkRec.PendingForkContext
	a.mu.Unlock()
	if !strings.Contains(pending, "第一条问题") || !strings.Contains(pending, "第一条回答") || strings.Contains(pending, "第二条问题") {
		t.Fatalf("PendingForkContext 未准确截断在分叉点: %q", pending)
	}
}
