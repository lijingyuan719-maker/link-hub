package main

import (
	"strings"
	"testing"
)

// 验证 lite 裁剪保留 update_steps 步骤节点与 exit_plan_mode 方案内容，同时不破坏签名一致性
func TestCompactMessagesPreservesStepsAndPlan(t *testing.T) {
	longPlan := "### 执行步骤\n1. 第一步\n" + strings.Repeat("说明", 2500)
	msgs := []HubMessage{
		{
			ID:   "a1",
			Role: "assistant",
			Parts: []HubPart{
				{
					Type:     "tool",
					ToolID:   "t-plan",
					ToolName: "exit_plan_mode",
					Status:   "completed",
					Input:    map[string]any{"plan": longPlan},
					Output:   "Plan mode is off.",
				},
				{
					Type:     "tool",
					ToolID:   "t-steps",
					ToolName: "update_steps",
					Status:   "completed",
					Input: map[string]any{
						"explanation": "按顺序推进",
						"steps": []any{
							map[string]any{"title": "拉取权重", "status": "done"},
							map[string]any{"title": "校验配置", "status": "in_progress"},
						},
					},
					Output: "OK",
				},
				{
					Type: "text",
					Text: "已完成前序步骤。",
				},
			},
		},
	}

	lite := compactMessagesForLite(msgs)
	fullID, fullSig := calcLastMessageSignature(msgs)
	liteID, liteSig := calcLastMessageSignature(lite)
	if fullID != liteID || fullSig != liteSig {
		t.Fatalf("lite 裁剪前后签名不一致: full=(%q,%d) lite=(%q,%d)", fullID, fullSig, liteID, liteSig)
	}

	planIn, ok := lite[0].Parts[0].Input.(map[string]any)
	if !ok {
		t.Fatalf("plan 输入类型错误: %T", lite[0].Parts[0].Input)
	}
	planStr, _ := planIn["plan"].(string)
	if !strings.HasPrefix(planStr, "### 执行步骤") || len([]rune(planStr)) != 4000 {
		t.Fatalf("plan 摘要裁剪异常: runes=%d", len([]rune(planStr)))
	}

	stepsIn, ok := lite[0].Parts[1].Input.(map[string]any)
	if !ok {
		t.Fatalf("steps 输入类型错误: %T", lite[0].Parts[1].Input)
	}
	steps, ok := stepsIn["steps"].([]map[string]any)
	if !ok || len(steps) != 2 {
		t.Fatalf("steps 未被完整保留: %#v", stepsIn["steps"])
	}
	if steps[0]["title"] != "拉取权重" || steps[0]["status"] != "done" || steps[1]["status"] != "in_progress" {
		t.Fatalf("steps 字段内容不符: %#v", steps)
	}
	if stepsIn["explanation"] != "按顺序推进" {
		t.Fatalf("explanation 未保留: %#v", stepsIn["explanation"])
	}
}

// 验证 Codex 的 turn/plan/updated 事件规范化为 update_steps 节点并在同轮内原地刷新
func TestCodexStreamUpdatePlanNormalization(t *testing.T) {
	s := &codexStream{
		turn:  &cliTurn{assistantID: "msg-codex-1"},
		items: make(map[string]int),
	}
	s.updatePlan(codexPlanEvent{
		Explanation: "开始处理",
		Plan: []codexPlanStep{
			{Step: "检查环境", Status: "completed"},
			{Step: "执行构建", Status: "inProgress"},
			{Step: "发布验证", Status: "pending"},
		},
	})
	if len(s.result.parts) != 1 {
		t.Fatalf("期望生成 1 个计划 part，实际 %d", len(s.result.parts))
	}
	p := s.result.parts[0]
	if p.ToolName != "update_steps" || p.Status != "completed" {
		t.Fatalf("计划 part 属性错误: %#v", p)
	}

	// 同轮再次更新时原地覆盖，不重复堆积多个 part
	s.updatePlan(codexPlanEvent{
		Plan: []codexPlanStep{
			{Step: "检查环境", Status: "completed"},
			{Step: "执行构建", Status: "completed"},
			{Step: "发布验证", Status: "inProgress"},
		},
	})
	if len(s.result.parts) != 1 {
		t.Fatalf("重复更新计划不应新增 part，实际 %d", len(s.result.parts))
	}
	lite := compactMessagesForLite([]HubMessage{{ID: "m1", Role: "assistant", Parts: s.result.parts}})
	in, _ := lite[0].Parts[0].Input.(map[string]any)
	steps, _ := in["steps"].([]map[string]any)
	if len(steps) != 3 || steps[1]["status"] != "done" || steps[2]["status"] != "in_progress" {
		t.Fatalf("Codex 计划经 lite 裁剪后内容错误: %#v", steps)
	}
}
