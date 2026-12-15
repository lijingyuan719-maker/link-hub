package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type stubCLIEngine struct{}

func (stubCLIEngine) run(context.Context, *cliTurn) cliResult { return cliResult{} }
func (stubCLIEngine) title(context.Context, string, *ModelRef) (string, error) {
	return "测试标题", nil
}
func (stubCLIEngine) ListModels(context.Context) ([]HubModel, error) { return nil, nil }
func (stubCLIEngine) warm(string, *ModelRef) bool                    { return false }
func (stubCLIEngine) discard(string)                                 {}

func newTestHubAndAssistants(t *testing.T) (*CLIHub, *AssistantManager, string) {
	t.Helper()
	root := t.TempDir()
	nodes := NewNodeManager("", "", "")
	nodes.nodes = []NodeConfig{
		{ID: "mac", Name: "MacBook Air", OS: "darwin", DefaultDir: root},
		{ID: "cloud", Name: "腾讯云主机", OS: "linux", DefaultDir: root},
	}
	hub := newCLIHub("agy", stubCLIEngine{}, root, filepath.Join(root, "chats"), nodes)
	storePath := filepath.Join(root, "hub-assistants.json")
	assistantsDir := filepath.Join(root, "assistants")
	mgr, err := NewAssistantManager(storePath, assistantsDir, hub)
	if err != nil {
		t.Fatalf("初始化 AssistantManager 失败: %v", err)
	}
	hub.SetAssistants(mgr)
	return hub, mgr, root
}

func TestAssistantSeedAndNoReseedAfterDeleteAll(t *testing.T) {
	hub, mgr, root := newTestHubAndAssistants(t)
	list := mgr.List()
	if len(list) != 4 {
		t.Fatalf("首次启动应预置 4 位默认助理，实际 %d", len(list))
	}
	for _, a := range list {
		if _, err := os.Stat(a.PersonaPath); err != nil {
			t.Fatalf("预置助理 %s 缺少 persona.md: %v", a.Slug, err)
		}
		if _, err := os.Stat(a.MemoryPath); err != nil {
			t.Fatalf("预置助理 %s 缺少 memory.md: %v", a.Slug, err)
		}
	}
	// 删除全部助理后重启加载，不应重新灌回默认项
	for _, a := range list {
		if err := mgr.Delete(a.ID); err != nil {
			t.Fatalf("删除助理 %s 失败: %v", a.ID, err)
		}
	}
	mgr2, err := NewAssistantManager(filepath.Join(root, "hub-assistants.json"), filepath.Join(root, "assistants"), hub)
	if err != nil {
		t.Fatalf("重载 AssistantManager 失败: %v", err)
	}
	if len(mgr2.List()) != 0 {
		t.Fatalf("全部删除后重载不应重新预置，实际 %d", len(mgr2.List()))
	}
}

func TestAssistantPromptInjectionAndMemoryHotReload(t *testing.T) {
	hub, mgr, root := newTestHubAndAssistants(t)
	t.Setenv("HOME", root)

	name := "财务结算助理"
	role := "预算核算与账单复核"
	node := "cloud"
	persona := "始终输出人民币汇总表"
	memory := "本季度预算上限 50 万"
	detail, err := mgr.Create(AssistantInput{
		Name:    &name,
		Role:    &role,
		NodeID:  &node,
		Persona: &persona,
		Memory:  &memory,
	})
	if err != nil {
		t.Fatalf("创建助理失败: %v", err)
	}

	ctx := context.Background()
	full1, next1 := hub.buildPromptPrefix(ctx, "s1", detail.ID, "cloud", root, "核对一下预算", promptInjectState{}, false)
	if !strings.Contains(full1, "<ASSISTANT_PERSONA") || !strings.Contains(full1, persona) || !strings.Contains(full1, memory) {
		t.Fatalf("首轮应完整注入人设与长期记忆，实际:\n%s", full1)
	}
	if !strings.Contains(full1, "腾讯云服务器本地路径") {
		t.Fatalf("应明确提示记忆文件位于腾讯云本机路径")
	}

	// 内容未变动时第二轮走轻量提醒
	brief, next2 := hub.buildPromptPrefix(ctx, "s1", detail.ID, "cloud", root, "继续", next1, false)
	if strings.Contains(brief, "<ASSISTANT_MEMORY") || !strings.Contains(brief, "继续以「财务结算助理」身份") {
		t.Fatalf("内容未变动时应走轻量提醒，实际:\n%s", brief)
	}
	if next2.assistantTurns != 1 {
		t.Fatalf("轻量轮次应递增为 1，实际 %d", next2.assistantTurns)
	}

	// 直接修改磁盘上的 memory.md，模拟助理自己沉淀记忆后下一轮自动触发重注
	newMemory := "本季度预算已调整为 80 万"
	if err := os.WriteFile(detail.MemoryPath, []byte(newMemory), 0600); err != nil {
		t.Fatalf("更新 memory.md 失败: %v", err)
	}
	full2, next3 := hub.buildPromptPrefix(ctx, "s1", detail.ID, "cloud", root, "现在上限是多少", next2, false)
	if !strings.Contains(full2, "<ASSISTANT_MEMORY") || !strings.Contains(full2, newMemory) {
		t.Fatalf("记忆文件更新后下一轮应自动全量重注新记忆，实际:\n%s", full2)
	}
	if next3.assistantTurns != 0 {
		t.Fatalf("全量重注后计数应归零，实际 %d", next3.assistantTurns)
	}
}

func TestAssistantOpenSessionAndNewWindowLifecycle(t *testing.T) {
	hub, mgr, _ := newTestHubAndAssistants(t)
	ctx := context.Background()
	list := mgr.List()
	target := list[0]

	// 1. 首次打开自动创建绑定主会话
	sess1, view1, err := mgr.OpenSession(ctx, target.ID)
	if err != nil {
		t.Fatalf("首次 OpenSession 失败: %v", err)
	}
	if sess1.AssistantID != target.ID || view1.SessionID != sess1.ID || !view1.SessionExists {
		t.Fatalf("主会话未正确绑定助理: sess=%+v view=%+v", sess1, view1)
	}

	// 2. 再次打开应复用原会话
	sess1Again, _, err := mgr.OpenSession(ctx, target.ID)
	if err != nil || sess1Again.ID != sess1.ID {
		t.Fatalf("再次打开应复用原主会话: got=%v want=%s err=%v", sess1Again, sess1.ID, err)
	}

	// 3. 空窗口（0 条消息）换新窗口直接复用，不制造垃圾历史
	reusedSess, _, reused, err := mgr.NewWindow(ctx, target.ID, true)
	if err != nil || !reused || reusedSess.ID != sess1.ID {
		t.Fatalf("0 条消息窗口换窗应直接复用: reused=%v sess=%v err=%v", reused, reusedSess, err)
	}

	// 4. 模拟已有消息且正在 Busy 时拒绝换窗
	hub.mu.Lock()
	rec := hub.sessions[sess1.ID]
	rec.Messages = append(rec.Messages, HubMessage{ID: "m1", Role: "user", Text: "你好"})
	rec.Busy = true
	hub.mu.Unlock()

	if _, _, _, err := mgr.NewWindow(ctx, target.ID, true); err == nil {
		t.Fatal("会话正在 Busy 时应拒绝换新窗口")
	}

	// 5. 空闲后换新窗口：旧会话改名归档入 HistoryIDs，新窗口干净绑定
	hub.mu.Lock()
	rec.Busy = false
	hub.mu.Unlock()

	sess2, view2, reused2, err := mgr.NewWindow(ctx, target.ID, true)
	if err != nil || reused2 || sess2.ID == sess1.ID {
		t.Fatalf("有消息后换新窗口失败: reused=%v sess2=%v err=%v", reused2, sess2, err)
	}
	if view2.SessionID != sess2.ID || len(view2.HistoryIDs) != 1 || view2.HistoryIDs[0] != sess1.ID {
		t.Fatalf("换窗后历史记录未正确写入: view2=%+v", view2)
	}
	oldInfo, _, ok := hub.GetSessionInfo(sess1.ID)
	if !ok || !oldInfo.Archived || !strings.Contains(oldInfo.Title, "·") {
		t.Fatalf("旧窗口应已归档并附带时间戳标题: %+v", oldInfo)
	}
	detail, err := mgr.GetDetail(target.ID)
	if err != nil || len(detail.History) != 1 || detail.History[0].SessionID != sess1.ID || detail.History[0].MessageCount != 1 {
		t.Fatalf("GetDetail 历史窗口摘要不正确: %+v err=%v", detail, err)
	}

	// 6. 删除当前主会话后再次 OpenSession 自动重建
	if err := hub.DeleteSession(ctx, sess2.ID); err != nil {
		t.Fatalf("删除会话失败: %v", err)
	}
	sess3, _, err := mgr.OpenSession(ctx, target.ID)
	if err != nil || sess3.ID == sess2.ID {
		t.Fatalf("主会话被删后 OpenSession 应自动重建: sess3=%v err=%v", sess3, err)
	}
}
