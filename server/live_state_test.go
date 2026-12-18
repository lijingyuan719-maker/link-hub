package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAGYLiveTrackerSubagentLifecycleAndProbe(t *testing.T) {
	tmpDir := t.TempDir()
	sub1Path := filepath.Join(tmpDir, "sub1", ".system_generated", "logs", "transcript.jsonl")
	sub2Path := filepath.Join(tmpDir, "sub2", ".system_generated", "logs", "transcript.jsonl")
	if err := os.MkdirAll(filepath.Dir(sub1Path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(sub2Path), 0755); err != nil {
		t.Fatal(err)
	}

	// 子代理 1 正在活跃执行第 80 步（step_index=79）
	sub1Content := `{"step_index":78,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"call_mcp_tool"}]}
{"step_index":79,"type":"GENERIC","status":"DONE","content":"checking chat_template.jinja"}
`
	if err := os.WriteFile(sub1Path, []byte(sub1Content), 0644); err != nil {
		t.Fatal(err)
	}
	t1 := time.Now().Add(-4 * time.Second).Truncate(time.Second)
	_ = os.Chtimes(sub1Path, t1, t1)

	now := time.Now().UnixMilli()
	tracker := newAGYLiveTracker(now - 60000)

	out1 := fmt.Sprintf("Created the following subagent:\n{\n  \"conversationId\": \"sub-1\",\n  \"logAbsoluteUri\": \"file://%s\"\n}\n", sub1Path)
	tracker.onToolStarted(now-50000, 10, "invoke_subagent", map[string]any{"Role": "BW1100 部署验通"})
	tracker.onToolFinished(now-49000, 10, "invoke_subagent", map[string]any{"Role": "BW1100 部署验通"}, out1, false)
	tracker.probeSubagents()

	st := tracker.snapshot()
	if st.Kind != "subagent" || st.SubagentCount != 1 || st.SubagentRole != "BW1100 部署验通" || st.SubagentSteps != 80 {
		t.Fatalf("单子代理态不符合预期: %+v", st)
	}
	if st.LastActivityAt != t1.UnixMilli() {
		t.Fatalf("期望 LastActivityAt=%d，实际=%d", t1.UnixMilli(), st.LastActivityAt)
	}

	// 子代理 1 内部调了 schedule 并吐出一条过渡文本（无 tool_calls），应判定为仍在运行而不是已完成
	sub1TimerContent := sub1Content +
		`{"step_index":80,"type":"GENERIC","status":"RUNNING","content":"Created At: 2026-12-18T14:40:02+08:00\nTool is running as a background task with task id: sub-1/task-80\nTask Description: Timer: 2m 30s"}
{"step_index":81,"type":"PLANNER_RESPONSE","status":"DONE","content":"150 秒后检查就绪"}
`
	if err := os.WriteFile(sub1Path, []byte(sub1TimerContent), 0644); err != nil {
		t.Fatal(err)
	}
	t1b := time.Now().Add(-2 * time.Second).Truncate(time.Second)
	_ = os.Chtimes(sub1Path, t1b, t1b)
	tracker.probeSubagents()
	st = tracker.snapshot()
	if st.Kind != "subagent" || st.SubagentSteps != 82 {
		t.Fatalf("子代理内部等待定时器时误判结束: %+v", st)
	}

	// 再并发派生第 2 个子代理 -> 聚合显示 2 个子代理运行中，取最新活跃时间
	sub2Content := `{"step_index":4,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"run_command"}]}` + "\n"
	if err := os.WriteFile(sub2Path, []byte(sub2Content), 0644); err != nil {
		t.Fatal(err)
	}
	t2 := time.Now().Add(-1 * time.Second).Truncate(time.Second)
	_ = os.Chtimes(sub2Path, t2, t2)
	out2 := fmt.Sprintf("Created the following subagent:\n{\n  \"conversationId\": \"sub-2\",\n  \"logAbsoluteUri\": \"file://%s\"\n}\n", sub2Path)
	tracker.onToolFinished(now-10000, 11, "invoke_subagent", map[string]any{"Role": "日志巡检"}, out2, false)
	tracker.probeSubagents()

	st = tracker.snapshot()
	if st.Kind != "subagent" || st.SubagentCount != 2 || st.LastActivityAt != t2.UnixMilli() {
		t.Fatalf("多子代理聚合态不符合预期: %+v", st)
	}

	// 子代理 1 定时器唤醒、通过 send_message 汇报完后结束 -> 仅剩子代理 2
	sub1DoneContent := sub1TimerContent +
		`{"step_index":82,"type":"SYSTEM_MESSAGE","status":"DONE","content":"timer fired"}
{"step_index":83,"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[{"name":"send_message"}]}
{"step_index":84,"type":"GENERIC","status":"DONE","content":"Message sent to parent."}
{"step_index":85,"type":"PLANNER_RESPONSE","status":"DONE","content":"Reported to parent."}
`
	if err := os.WriteFile(sub1Path, []byte(sub1DoneContent), 0644); err != nil {
		t.Fatal(err)
	}
	tracker.probeSubagents()
	st = tracker.snapshot()
	if st.Kind != "subagent" || st.SubagentCount != 1 || st.SubagentRole != "日志巡检" {
		t.Fatalf("子代理 1 结束后未回落到剩余子代理 2: %+v", st)
	}

	// 通过 manage_subagents kill_all 结束全部子代理 -> 回到默认 thinking
	tracker.onToolFinished(now, 15, "manage_subagents", map[string]any{"Action": "kill_all"}, "killed", false)
	st = tracker.snapshot()
	if st.Kind != "thinking" {
		t.Fatalf("kill_all 后期望回到 thinking，实际=%+v", st)
	}
}

func TestAGYLiveTrackerToolScheduleWorkflowAndDebounce(t *testing.T) {
	base := int64(1797500000000)
	tracker := newAGYLiveTracker(base)

	// 1. 长命令阻塞运行：首次无参到达、随后补全参数，起始时间应保持首次时间
	tracker.onToolStarted(base+1000, 3, "工具执行", nil)
	tracker.onToolStarted(base+1500, 3, "run_command", map[string]any{"CommandLine": "go test ./..."})
	st := tracker.snapshot()
	if st.Kind != "tool" || st.Detail != "执行命令中" || st.StepStartedAt != base+1000 {
		t.Fatalf("运行中命令状态不符合预期: %+v", st)
	}
	tracker.onToolFinished(base+5000, 3, "run_command", nil, "ok", false)

	// 2. Mac MCP 长命令显示清晰中文标签
	tracker.onToolStarted(base+6000, 4, "call_mcp_tool", map[string]any{
		"ServerName": "mac_desktop",
		"ToolName":   "start_process",
	})
	st = tracker.snapshot()
	if st.Kind != "tool" || st.Detail != "执行 Mac 命令中" {
		t.Fatalf("Mac MCP 命令状态不符合预期: %+v", st)
	}
	tracker.onToolFinished(base+8000, 4, "call_mcp_tool", nil, "done", false)

	// 3. schedule 完成后紧随 N+1 过渡回复仍保持定时等待；N+2 唤醒后自动清除
	tracker.onToolFinished(base+9000, 5, "schedule", map[string]any{"DurationSeconds": float64(150)}, "Tool is running as a background task", false)
	tracker.onEvent(base+9500, "agent_response", 6)
	st = tracker.snapshot()
	if st.Kind != "schedule" || st.Detail != "定时等待中（2m30s）" {
		t.Fatalf("schedule 等待态不符合预期: %+v", st)
	}
	tracker.onEvent(base+159000, "thinking", 7)
	st = tracker.snapshot()
	if st.Kind != "thinking" {
		t.Fatalf("schedule 唤醒后未清理等待态: %+v", st)
	}

	// 4. run_workflow 异步后台等待与唤醒
	tracker.onToolFinished(base+160000, 8, "run_workflow", map[string]any{"Description": "并发审计"}, "Tool is running as a background task with task id: wf-1", false)
	st = tracker.snapshot()
	if st.Kind != "workflow" || st.Detail != "后台工作流 · 并发审计" {
		t.Fatalf("workflow 后台态不符合预期: %+v", st)
	}
	tracker.onToolFinished(base+165000, 9, "manage_task", map[string]any{"Action": "kill"}, "killed", false)
	if tracker.snapshot().Kind != "thinking" {
		t.Fatalf("manage_task kill 后未清理 workflow 态")
	}

	// 5. 防抖比较：thinking 态仅毫秒活跃时间变化不应触发广播；subagent 秒级变化应触发广播
	th1 := &HubLiveState{Kind: "thinking", Title: "Thinking", Detail: "正在继续思考与执行…", StepStartedAt: base, LastActivityAt: base + 100}
	th2 := &HubLiveState{Kind: "thinking", Title: "Thinking", Detail: "正在继续思考与执行…", StepStartedAt: base, LastActivityAt: base + 9000}
	if !hubLiveStateEqual(th1, th2) {
		t.Fatalf("thinking 态仅 LastActivityAt 变化不应触发冗余状态广播")
	}
	subA := &HubLiveState{Kind: "subagent", Title: "后台任务", Detail: "后台任务 · 巡检 运行中", SubagentCount: 1, SubagentRole: "巡检", SubagentSteps: 10, LastActivityAt: base + 1000}
	subB := &HubLiveState{Kind: "subagent", Title: "后台任务", Detail: "后台任务 · 巡检 运行中", SubagentCount: 1, SubagentRole: "巡检", SubagentSteps: 10, LastActivityAt: base + 5000}
	if hubLiveStateEqual(subA, subB) {
		t.Fatalf("subagent 秒级活跃时间推进应触发状态同步")
	}
}
