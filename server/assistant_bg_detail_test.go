package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBackgroundTaskDetailRunningPartsLiveStateAndSteers(t *testing.T) {
	round1Ready := make(chan struct{})
	round2Started := make(chan struct{})
	releaseRound2 := make(chan struct{})

	hugeOutput := strings.Repeat("日志行-0123456789\n", 220) // > 3000 字符，用于验证截断上限

	eng := newScriptedBgEngine(
		// 第 1 轮：推送实时思考、超长输出工具、子代理 LiveState，等待插话中断
		func(ctx context.Context, turn *cliTurn) cliResult {
			turn.hub.setTurnLiveState(turn.sessionID, turn.assistantID, &HubLiveState{
				Kind:           "subagent",
				Title:          "后台任务",
				Detail:         "日志分析专员 运行中",
				SubagentCount:  1,
				SubagentRole:   "日志分析专员",
				SubagentSteps:  12,
				LastActivityAt: time.Now().UnixMilli(),
			}, true)
			turn.hub.setActiveTurn(turn.sessionID, &HubMessage{
				ID:        turn.assistantID,
				Role:      "assistant",
				CreatedAt: time.Now().UnixMilli(),
				Model:     turn.model,
				Parts: []HubPart{
					{Type: "reasoning", Text: "先扫描错误日志并提取异常栈"},
					{
						Type:     "tool",
						ToolID:   "tool_scan_1",
						ToolName: "run_command",
						Status:   "running",
						Input: map[string]any{
							"CommandLine": "grep -n ERROR /var/log/app.log",
							"Nested":      map[string]any{"k": "v"},
						},
						Output: hugeOutput,
					},
				},
			})
			close(round1Ready)
			<-ctx.Done()
			return cliResult{
				threadID: "agy_bg_detail_001",
				parts: []HubPart{
					{Type: "reasoning", Text: "先扫描错误日志并提取异常栈"},
					{
						Type:     "tool",
						ToolID:   "tool_scan_1",
						ToolName: "run_command",
						Status:   "running",
						Input:    map[string]any{"CommandLine": "grep -n ERROR /var/log/app.log"},
						Output:   hugeOutput,
					},
				},
			}
		},
		// 第 2 轮：采纳中途补充后继续执行，并发写入 live parts 验证无竞态
		func(ctx context.Context, turn *cliTurn) cliResult {
			turn.hub.setTurnLiveState(turn.sessionID, turn.assistantID, &HubLiveState{
				Kind:           "tool",
				Title:          "Working",
				Detail:         "正在统计慢查询",
				StepStartedAt:  time.Now().UnixMilli(),
				LastActivityAt: time.Now().UnixMilli(),
			}, true)
			turn.hub.setActiveTurn(turn.sessionID, &HubMessage{
				ID:        turn.assistantID,
				Role:      "assistant",
				CreatedAt: time.Now().UnixMilli(),
				Model:     turn.model,
				Parts: []HubPart{
					{
						Type:     "tool",
						ToolID:   "tool_slow_2",
						ToolName: "read_file",
						Status:   "completed",
						Input:    map[string]any{"Path": "/tmp/slow.log"},
						Output:   "slow query count: 3",
					},
					{Type: "text", Text: "阶段进展：已定位 3 条慢查询"},
				},
			})
			close(round2Started)
			<-releaseRound2
			return cliResult{
				threadID: turn.threadID,
				parts: []HubPart{
					{
						Type:     "tool",
						ToolID:   "tool_slow_2",
						ToolName: "read_file",
						Status:   "completed",
						Input:    map[string]any{"Path": "/tmp/slow.log"},
						Output:   "slow query count: 3",
					},
					{Type: "text", Text: "最终报告：错误栈与 3 条慢查询均已整理完毕。"},
				},
			}
		},
	)

	hub, _, root := newTestBgHub(t, eng)
	sess, err := hub.CreateSession(context.Background(), "研发主对话", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}

	meta, doneCh, err := hub.DispatchBackgroundTask(context.Background(), sess.ID, "排查线上报错", "检查过去一小时 ERROR 日志并归纳根因", "cloud", root, nil)
	if err != nil {
		t.Fatalf("派发后台任务失败: %v", err)
	}
	<-round1Ready

	// 校验左侧会话栏干净：后台任务绝不生成新会话
	sessions, err := hub.ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].ID != sess.ID {
		t.Fatalf("后台任务不应污染左侧会话列表，实际会话数=%d", len(sessions))
	}

	// 1. 校验运行中第 1 轮实时详情
	d1, err := hub.GetBackgroundTaskDetail(sess.ID, meta.TaskID)
	if err != nil {
		t.Fatalf("获取运行中详情失败: %v", err)
	}
	if d1.Status != "running" || !d1.CanCancel || !d1.CanFollowUp {
		t.Fatalf("运行态标记异常: status=%q canCancel=%v canFollowUp=%v", d1.Status, d1.CanCancel, d1.CanFollowUp)
	}
	if d1.Label != "排查线上报错" || !strings.Contains(d1.Prompt, "检查过去一小时 ERROR 日志") {
		t.Fatalf("标题或初始目标异常: label=%q prompt=%q", d1.Label, d1.Prompt)
	}
	if d1.LiveState == nil || d1.LiveState.Kind != "subagent" || d1.LiveState.SubagentSteps != 12 {
		t.Fatalf("LiveState 未透传: %+v", d1.LiveState)
	}
	if len(d1.Parts) != 2 || d1.Parts[0].Type != "reasoning" || d1.Parts[1].Type != "tool" {
		t.Fatalf("实时 Parts 异常: %+v", d1.Parts)
	}
	if !strings.Contains(d1.Parts[1].Output, "输出已截断") || len([]rune(d1.Parts[1].Output)) > maxTaskDetailToolOutputRunes+32 {
		t.Fatalf("超长工具输出未按上限截断，实际 rune 数=%d", len([]rune(d1.Parts[1].Output)))
	}
	// 验证深拷贝隔离：修改返回结果中的嵌套 Input map 不影响内部状态
	if inpMap, ok := d1.Parts[1].Input.(map[string]any); ok {
		inpMap["CommandLine"] = "mutated"
		if nested, ok2 := inpMap["Nested"].(map[string]any); ok2 {
			nested["k"] = "mutated"
		}
	}
	d1Again, err := hub.GetBackgroundTaskDetail(sess.ID, meta.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	if inpMap, ok := d1Again.Parts[1].Input.(map[string]any); !ok || inpMap["CommandLine"] != "grep -n ERROR /var/log/app.log" {
		t.Fatalf("返回结果疑似浅拷贝被外部污染: %+v", d1Again.Parts[1].Input)
	}

	// 2. 运行中追加一条补充消息并等待切入第 2 轮
	if _, _, err := hub.SendToBackgroundTask(context.Background(), sess.ID, meta.TaskID, "顺便统计一下慢查询数量"); err != nil {
		t.Fatalf("运行中追加指令失败: %v", err)
	}
	<-round2Started

	// 并发高频轮询 + 实时刷新竞态验证（配合 go test -race）
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if det, derr := hub.GetBackgroundTaskDetail(sess.ID, meta.TaskID); derr != nil || det == nil {
					t.Errorf("并发查询详情异常: %v", derr)
					return
				}
			}
		}()
	}
	wg.Wait()

	d2, err := hub.GetBackgroundTaskDetail(sess.ID, meta.TaskID)
	if err != nil {
		t.Fatalf("获取第 2 轮详情失败: %v", err)
	}
	if d2.Status != "running" {
		t.Fatalf("第 2 轮期望 running，实际 %q", d2.Status)
	}
	if len(d2.Steers) != 1 || d2.Steers[0].Message != "顺便统计一下慢查询数量" || !d2.Steers[0].Applied {
		t.Fatalf("中途补充记录异常: %+v", d2.Steers)
	}
	// 应同时包含第 1 轮沉淀的工具（已收敛为 interrupted）与第 2 轮新工具/文本
	var sawRound1Tool, sawRound2Tool bool
	for _, p := range d2.Parts {
		if p.ToolID == "tool_scan_1" {
			sawRound1Tool = true
			if p.Status == "running" {
				t.Fatalf("前序轮次工具不应继续停留在 running 状态: %+v", p)
			}
		}
		if p.ToolID == "tool_slow_2" {
			sawRound2Tool = true
		}
	}
	if !sawRound1Tool || !sawRound2Tool {
		t.Fatalf("期望同时看到前序轮次与当前轮次工具轨迹，实际 parts=%+v", d2.Parts)
	}

	// 3. 放行完成并校验最终态详情
	close(releaseRound2)
	if err := waitErrChan(t, doneCh, "后台任务完成"); err != nil {
		t.Fatalf("后台任务返回错误: %v", err)
	}

	dDone, err := hub.GetBackgroundTaskDetail(sess.ID, meta.TaskID)
	if err != nil {
		t.Fatalf("获取已完成任务详情失败: %v", err)
	}
	if dDone.Status != "completed" || dDone.CanCancel || !dDone.CanFollowUp {
		t.Fatalf("已完成任务状态异常: status=%q canCancel=%v canFollowUp=%v", dDone.Status, dDone.CanCancel, dDone.CanFollowUp)
	}
	if dDone.FinishedAt <= 0 || dDone.StartedAt <= 0 || dDone.LiveState == nil || dDone.LiveState.Kind != "completed" {
		t.Fatalf("已完成任务时间戳或 LiveState 异常: %+v", dDone)
	}
	if !strings.Contains(dDone.Summary, "3 条慢查询") || len(dDone.Steers) != 1 {
		t.Fatalf("已完成任务摘要或 steers 异常: summary=%q steers=%+v", dDone.Summary, dDone.Steers)
	}
}

func TestBackgroundTaskDetailFinishedStatesAndRestartFallback(t *testing.T) {
	cancelReady := make(chan struct{})
	eng := newScriptedBgEngine(
		// 任务 1：执行失败
		func(ctx context.Context, turn *cliTurn) cliResult {
			turn.hub.setActiveTurn(turn.sessionID, &HubMessage{
				ID:        turn.assistantID,
				Role:      "assistant",
				CreatedAt: time.Now().UnixMilli(),
				Parts: []HubPart{
					{Type: "tool", ToolID: "t_fail", ToolName: "run_command", Status: "running", Input: map[string]any{"CommandLine": "exit 1"}},
				},
			})
			return cliResult{err: errors.New("模拟命令退出码 1")}
		},
		// 任务 2：运行中被取消
		func(ctx context.Context, turn *cliTurn) cliResult {
			turn.hub.setActiveTurn(turn.sessionID, &HubMessage{
				ID:        turn.assistantID,
				Role:      "assistant",
				CreatedAt: time.Now().UnixMilli(),
				Parts: []HubPart{
					{Type: "tool", ToolID: "t_cancel", ToolName: "read_file", Status: "running", Input: map[string]any{"Path": "/tmp/a.txt"}},
				},
			})
			close(cancelReady)
			<-ctx.Done()
			return cliResult{err: context.Canceled}
		},
		// 任务 3：正常完成，随后模拟重启落盘回退读取 rec.Messages
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: "agy_hist_1",
				parts: []HubPart{
					{Type: "tool", ToolID: "t_ok", ToolName: "read_file", Status: "completed", Input: map[string]any{"Path": "/tmp/ok.txt"}, Output: "ok"},
					{Type: "text", Text: "历史交付正文：全部核验通过"},
				},
			}
		},
		// 任务 3 在历史回退下被续接
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				parts: []HubPart{{Type: "text", Text: "历史任务续接完成"}},
			}
		},
	)

	hub, _, root := newTestBgHub(t, eng)
	sess, err := hub.CreateSession(context.Background(), "多态详情测试", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 失败任务详情
	mFail, chFail, err := hub.DispatchBackgroundTask(context.Background(), sess.ID, "失败任务", "执行必败命令", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = waitErrChan(t, chFail, "失败任务结束")
	dFail, err := hub.GetBackgroundTaskDetail(sess.ID, mFail.TaskID)
	if err != nil {
		t.Fatalf("获取失败任务详情报错: %v", err)
	}
	if dFail.Status != "failed" || !dFail.CanFollowUp || dFail.CanCancel {
		t.Fatalf("失败任务状态字段异常: %+v", dFail)
	}
	if len(dFail.Parts) == 0 || dFail.Parts[0].Status != "error" {
		t.Fatalf("失败任务的未完工具应收敛为 error，实际: %+v", dFail.Parts)
	}

	// 2. 取消任务详情
	mCancel, chCancel, err := hub.DispatchBackgroundTask(context.Background(), sess.ID, "取消任务", "等待被取消", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-cancelReady
	if err := hub.CancelTask(context.Background(), sess.ID, mCancel.TaskID); err != nil {
		t.Fatal(err)
	}
	_ = waitErrChan(t, chCancel, "取消任务结束")
	dCancel, err := hub.GetBackgroundTaskDetail(sess.ID, mCancel.TaskID)
	if err != nil {
		t.Fatalf("获取取消任务详情报错: %v", err)
	}
	if dCancel.Status != "canceled" || !dCancel.CanFollowUp || dCancel.CanCancel {
		t.Fatalf("取消任务状态字段异常: %+v", dCancel)
	}
	if len(dCancel.Parts) == 0 || dCancel.Parts[0].Status != "interrupted" {
		t.Fatalf("取消任务的未完工具应收敛为 interrupted，实际: %+v", dCancel.Parts)
	}

	// 3. 模拟重启 + 清空近期缓存，验证从 rec.Messages 历史消息回退查询与续接
	mOk, chOk, err := hub.DispatchBackgroundTask(context.Background(), sess.ID, "历史回退任务", "读取 ok.txt", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitErrChan(t, chOk, "历史回退任务完成"); err != nil {
		t.Fatal(err)
	}

	reloaded := newCLIHub("agy", eng, root, filepath.Join(root, "chats"), hub.nodes)
	// 先验证重启后从磁盘 RecentFinishedTasks 恢复 + 回退读 rec.Messages 拿到完整 Parts
	dReloaded, err := reloaded.GetBackgroundTaskDetail(sess.ID, mOk.TaskID)
	if err != nil {
		t.Fatalf("重启后读取详情失败: %v", err)
	}
	if dReloaded.Status != "completed" || len(dReloaded.Parts) != 2 || dReloaded.Parts[0].ToolID != "t_ok" {
		t.Fatalf("重启后未从 rec.Messages 恢复完整 Parts: %+v", dReloaded)
	}

	// 再模拟已滑出 20 条近期缓存，仅保留 rec.Messages
	reloaded.mu.Lock()
	delete(reloaded.finishedSubTurns, sess.ID)
	reloaded.mu.Unlock()

	dHist, err := reloaded.GetBackgroundTaskDetail(sess.ID, mOk.TaskID)
	if err != nil {
		t.Fatalf("从历史消息回退查询详情失败: %v", err)
	}
	if dHist.Status != "completed" || !dHist.CanFollowUp || len(dHist.Parts) != 2 {
		t.Fatalf("历史回退详情字段异常: %+v", dHist)
	}
	res, chResume, err := reloaded.SendToBackgroundTask(context.Background(), sess.ID, mOk.TaskID, "再复核一次")
	if err != nil {
		t.Fatalf("历史任务应支持续接，实际失败: %v", err)
	}
	if res.Mode != "resumed" {
		t.Fatalf("期望 resumed，实际 %q", res.Mode)
	}
	if err := waitErrChan(t, chResume, "历史任务续接完成"); err != nil {
		t.Fatal(err)
	}
}

func TestBackgroundTaskDetailHTTPRoutesAnd404(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})

	eng := newScriptedBgEngine(
		func(ctx context.Context, turn *cliTurn) cliResult {
			turn.hub.setActiveTurn(turn.sessionID, &HubMessage{
				ID:        turn.assistantID,
				Role:      "assistant",
				CreatedAt: time.Now().UnixMilli(),
				Parts: []HubPart{
					{Type: "tool", ToolID: "http_tool_1", ToolName: "list_directory", Status: "completed", Input: map[string]any{"path": "/tmp"}, Output: "a.go\nb.go"},
				},
			})
			close(started)
			<-release
			return cliResult{
				threadID: "agy_http_detail",
				parts: []HubPart{
					{Type: "tool", ToolID: "http_tool_1", ToolName: "list_directory", Status: "completed", Input: map[string]any{"path": "/tmp"}, Output: "a.go\nb.go"},
					{Type: "text", Text: "HTTP 路由测试交付完成"},
				},
			}
		},
	)

	hub, mgr, root := newTestBgHub(t, eng)
	name := "测试详情助理"
	slug := "detail-test"
	node := "cloud"
	ast, err := mgr.Create(AssistantInput{Name: &name, Slug: &slug, NodeID: &node})
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := mgr.OpenSession(context.Background(), ast.ID)
	if err != nil {
		t.Fatal(err)
	}

	auth := NewAuthManager("test-pass")
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux, auth, nil)
	mux.HandleFunc("GET /hub/api/sessions/{id}/tasks/{taskId}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		taskID := r.PathValue("taskId")
		detail, err := hub.GetBackgroundTaskDetail(id, taskID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrBackgroundTaskNotFound) || strings.Contains(err.Error(), "会话不存在") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, detail)
	}))

	doGet := func(url string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		req.Header.Set("Authorization", "Bearer test-pass")
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		return rr
	}

	// 1. 不存在的 taskId / sessionId / assistant 均明确返回 404
	for _, url := range []string{
		"/hub/api/sessions/" + sess.ID + "/tasks/bg_nonexistent",
		"/hub/api/assistants/" + ast.Slug + "/tasks/bg_nonexistent",
		"/hub/api/sessions/missing_sess/tasks/bg_nonexistent",
		"/hub/api/assistants/missing-ast/tasks/bg_nonexistent",
	} {
		rr := doGet(url)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("%s 期望 HTTP 404，实际 %d: %s", url, rr.Code, rr.Body.String())
		}
	}

	// 2. 运行中分别通过 sessions 与 assistants 两条路由获取实时详情
	meta, doneCh, err := hub.DispatchBackgroundTask(context.Background(), sess.ID, "扫描项目文件", "列出 /tmp 目录", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-started

	for _, url := range []string{
		"/hub/api/sessions/" + sess.ID + "/tasks/" + meta.TaskID,
		"/hub/api/assistants/" + ast.Slug + "/tasks/" + meta.TaskID,
		"/hub/api/assistants/" + ast.ID + "/tasks/" + meta.TaskID,
	} {
		rr := doGet(url)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s 期望 HTTP 200，实际 %d: %s", url, rr.Code, rr.Body.String())
		}
		var detail HubBackgroundTaskDetail
		if err := json.Unmarshal(rr.Body.Bytes(), &detail); err != nil {
			t.Fatalf("%s JSON 解析失败: %v", url, err)
		}
		if detail.Status != "running" || detail.TaskID != meta.TaskID || !detail.CanCancel || len(detail.Parts) != 1 {
			t.Fatalf("%s 返回运行中详情异常: %+v", url, detail)
		}
	}

	// 3. 完成后两条路由均返回 completed + 完整 Parts + canFollowUp=true
	close(release)
	if err := waitErrChan(t, doneCh, "HTTP详情任务完成"); err != nil {
		t.Fatal(err)
	}

	for _, url := range []string{
		"/hub/api/sessions/" + sess.ID + "/tasks/" + meta.TaskID,
		"/hub/api/assistants/" + ast.Slug + "/tasks/" + meta.TaskID,
	} {
		rr := doGet(url)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s 完成后期望 HTTP 200，实际 %d: %s", url, rr.Code, rr.Body.String())
		}
		var detail HubBackgroundTaskDetail
		if err := json.Unmarshal(rr.Body.Bytes(), &detail); err != nil {
			t.Fatalf("%s JSON 解析失败: %v", url, err)
		}
		if detail.Status != "completed" || detail.CanCancel || !detail.CanFollowUp || detail.FinishedAt <= 0 || len(detail.Parts) != 2 {
			t.Fatalf("%s 返回已完成详情异常: %+v", url, detail)
		}
	}
}
