package main

import (
	"context"
	"os"
	"path/filepath"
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

func TestAGYAdapter_AutoTitleUsesAttachedPrintFlag(t *testing.T) {
	dir := t.TempDir()
	// 桩脚本校验 --print=xxx 紧贴传参，避免吞掉 --disable-slash-commands 等后续参数
	stub := filepath.Join(dir, "fake-agy.sh")
	script := `#!/bin/sh
has_attached_print=0
for arg in "$@"; do
  if [ "$arg" = "--print" ]; then
    echo "Error: bare --print flag will swallow next flag" >&2
    exit 2
  fi
  case "$arg" in
    --print=*) has_attached_print=1 ;;
  esac
done
if [ "$has_attached_print" -ne 1 ]; then
  echo "Error: missing --print=<prompt>" >&2
  exit 2
fi
echo "远程桌面独立双窗拖拽优化"
`
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}

	a := NewAGYAdapter(stub, dir, "", dir, NewNodeManager(dir+"/nodes.json", dir+"/favs.json", dir))
	sess, err := a.CreateSession(context.Background(), "旧标题", "mac", "/tmp/demo", nil)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	a.mu.Lock()
	a.sessions[sess.ID].Messages = []HubMessage{
		{ID: "m1", Role: "user", Text: "帮我优化远程桌面双屏独立窗口之间的拖动"},
	}
	a.mu.Unlock()

	got, err := a.AutoTitleSession(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("AutoTitleSession failed: %v", err)
	}
	if got != "远程桌面独立双窗拖拽优化" {
		t.Fatalf("AutoTitleSession = %q, want %q", got, "远程桌面独立双窗拖拽优化")
	}
}

func TestMatchSkillsForPrompt_AvoidsFalsePositiveAndHitsOA(t *testing.T) {
	skills := []ProjectSkillItem{
		{Name: "kt-oa", Scope: "global", Description: "操作开天 OA（泛微 E-cology）流程、待办、表单与草稿", SkillPath: "/home/u/.agents/skills/kt-oa/SKILL.md"},
		{Name: "kt-m366", Scope: "global", Description: "通过 Microsoft Graph 查询 Outlook 邮件、Teams 会议与日历", SkillPath: "/home/u/.agents/skills/kt-m366/SKILL.md"},
		{Name: "awp-remote-access", Scope: "global", Description: "操作 xcloud AWP 服务器与文件中心", SkillPath: "/home/u/.agents/skills/awp-remote-access/SKILL.md"},
	}

	// 提到「OA」应精准命中 kt-oa
	hits := matchSkillsForPrompt(skills, "帮我查一下之前那单 OA 并保存草稿")
	if len(hits) == 0 || hits[0].Name != "kt-oa" {
		t.Fatalf("expected kt-oa as top match for OA prompt, got %+v", hits)
	}

	// 普通英文单词 load/board 不应因包含 oa 子串误命中 kt-oa
	falseHits := matchSkillsForPrompt(skills, "please reload the dashboard layout")
	for _, h := range falseHits {
		if h.Name == "kt-oa" {
			t.Fatalf("unexpected false-positive match for kt-oa on reload/dashboard: %+v", falseHits)
		}
	}
}
