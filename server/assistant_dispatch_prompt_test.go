package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAssistantForegroundVsWorkerPromptAndSmartSteer(t *testing.T) {
	hub, mgr, root := newTestHubAndAssistants(t)
	t.Setenv("HOME", root)

	name := "日常办公助理测试"
	slug := "ops-chief"
	role := "邮件与待办统筹"
	node := "cloud"
	persona := "干练高效。"
	ast, err := mgr.Create(AssistantInput{
		Name:    &name,
		Slug:    &slug,
		Role:    &role,
		NodeID:  &node,
		Persona: &persona,
	})
	if err != nil {
		t.Fatalf("创建助理失败: %v", err)
	}
	if got := mgr.SlugByID(ast.ID); got != ast.Slug {
		t.Fatalf("SlugByID 返回不匹配: got=%q want=%q", got, ast.Slug)
	}

	wantDispatchCmd := "link-assistant dispatch " + ast.Slug + " --title"

	// 1. 专属助理前台提示词应使用 [专属前台总助] + 强制后台派单格式，不再混入通用单线程 [个人助手]
	fgPrefix, _ := hub.buildPromptPrefixWithRole(context.Background(), "s1", ast.ID, "cloud", root, "干全套实训", promptInjectState{}, true, false)
	if !strings.Contains(fgPrefix, "[专属前台总助]") {
		t.Fatalf("前台助理缺少 [专属前台总助] 引导头")
	}
	if strings.Contains(fgPrefix, "[个人助手]:") {
		t.Fatalf("前台助理不应继续混入通用单线程 [个人助手] 引导头")
	}
	if !strings.Contains(fgPrefix, wantDispatchCmd) {
		t.Fatalf("前台助理缺少直接可执行的 dispatch 命令模板: want %q", wantDispatchCmd)
	}

	// 1b. 后续轮次精简提醒也必须保留可执行派单模板，不能退回普通单线程对话
	fgBrief, _ := hub.buildPromptPrefixWithRole(context.Background(), "s1", ast.ID, "cloud", root, "顺便查下邮件", promptInjectState{}, false, false)
	if !strings.Contains(fgBrief, "[专属前台总助]") {
		t.Fatalf("前台助理后续轮次缺少 [专属前台总助] 引导头")
	}
	if strings.Contains(fgBrief, "[个人助手]:") {
		t.Fatalf("前台助理后续轮次不应混入通用单线程 [个人助手] 引导头")
	}
	if !strings.Contains(fgBrief, wantDispatchCmd) {
		t.Fatalf("前台助理后续轮次缺少直接可执行的 dispatch 命令模板: want %q", wantDispatchCmd)
	}

	// 2. 后台执行专员提示词应使用 WorkerBlock，且不包含矛盾的前台派单规则
	bgPrefix, _ := hub.buildPromptPrefixWithRole(context.Background(), "s1", ast.ID, "cloud", root, "跑实训", promptInjectState{}, true, true)
	if !strings.Contains(bgPrefix, "[后台执行专员规范]") {
		t.Fatalf("后台专员缺少 [后台执行专员规范]")
	}
	if strings.Contains(bgPrefix, "[前台总助调度铁律") {
		t.Fatalf("后台专员不应包含前台调度铁律")
	}

	// 3. 普通非助理独立会话保持原 [个人助手] 引导
	plainPrefix, _ := hub.buildPromptPrefixWithRole(context.Background(), "s2", "", "cloud", root, "帮我看看", promptInjectState{}, true, false)
	if !strings.Contains(plainPrefix, "[个人助手]:") {
		t.Fatalf("普通独立会话应保留 [个人助手] 引导")
	}

	// 4. <ACTIVE_BACKGROUND_WORKERS> 优先展示可读的 LiveState.Detail
	hub.mu.Lock()
	hub.subTurns["s1"] = map[string]*activeSubTurn{
		"bg_1": {
			meta: HubActiveTask{
				TaskID:    "bg_1",
				Label:     "M5实训",
				StartedAt: time.Now().Add(-35 * time.Second).UnixMilli(),
				Parallel:  true,
				LiveState: &HubLiveState{
					Kind:   "tool",
					Title:  "Working",
					Detail: "执行 Mac 命令中",
				},
			},
		},
	}
	hub.mu.Unlock()
	activePrompt := hub.ActiveBackgroundWorkersPrompt("s1")
	if !strings.Contains(activePrompt, "当前状态: 执行 Mac 命令中") {
		t.Fatalf("ACTIVE_BACKGROUND_WORKERS 未展示 LiveState 可读状态: %s", activePrompt)
	}
}
