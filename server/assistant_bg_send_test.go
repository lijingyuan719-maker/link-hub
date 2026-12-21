package main

import (
	"bytes"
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

// scriptedBgEngine 用于确定性验证后台任务运行中插话、并发合并、原脉络续接与临时进程销毁。
type scriptedBgEngine struct {
	mu          sync.Mutex
	handlers    []func(ctx context.Context, turn *cliTurn) cliResult
	calls       []*cliTurn
	discarded   []string
	callIndex   int
	keepResults []bool
}

func newScriptedBgEngine(handlers ...func(ctx context.Context, turn *cliTurn) cliResult) *scriptedBgEngine {
	return &scriptedBgEngine{handlers: handlers}
}

func (e *scriptedBgEngine) ListModels(context.Context) ([]HubModel, error) { return nil, nil }
func (e *scriptedBgEngine) discard(string)                                 {}
func (e *scriptedBgEngine) warm(string, *ModelRef) bool                    { return false }
func (e *scriptedBgEngine) title(context.Context, string, *ModelRef) (string, error) {
	return "测试标题", nil
}
func (e *scriptedBgEngine) discardWorker(workerKey string) {
	e.mu.Lock()
	e.discarded = append(e.discarded, workerKey)
	e.mu.Unlock()
}

func (e *scriptedBgEngine) run(ctx context.Context, turn *cliTurn) cliResult {
	e.mu.Lock()
	idx := e.callIndex
	e.callIndex++
	e.calls = append(e.calls, turn)
	var fn func(context.Context, *cliTurn) cliResult
	if idx < len(e.handlers) {
		fn = e.handlers[idx]
	}
	e.mu.Unlock()

	var res cliResult
	if fn != nil {
		res = fn(ctx, turn)
	}
	if turn.shouldKeepWorker != nil {
		keep := turn.shouldKeepWorker()
		e.mu.Lock()
		e.keepResults = append(e.keepResults, keep)
		e.mu.Unlock()
	}
	return res
}

func (e *scriptedBgEngine) getCalls() []*cliTurn {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]*cliTurn, len(e.calls))
	copy(out, e.calls)
	return out
}

func (e *scriptedBgEngine) getDiscarded() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]string, len(e.discarded))
	copy(out, e.discarded)
	return out
}

func newTestBgHub(t *testing.T, eng cliEngine) (*CLIHub, *AssistantManager, string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("HOME", root)
	nodes := NewNodeManager("", "", "")
	nodes.nodes = []NodeConfig{
		{ID: "cloud", Name: "腾讯云主机", OS: "linux", DefaultDir: root},
	}
	hub := newCLIHub("agy", eng, root, filepath.Join(root, "chats"), nodes)
	mgr, err := NewAssistantManager(filepath.Join(root, "hub-assistants.json"), filepath.Join(root, "assistants"), hub)
	if err != nil {
		t.Fatalf("初始化 AssistantManager 失败: %v", err)
	}
	hub.SetAssistants(mgr)
	return hub, mgr, root
}

func waitErrChan(t *testing.T, ch <-chan error, desc string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("等待 %s 超时", desc)
		return nil
	}
}

func TestBackgroundTaskSteerPreservesContextAndSingleCard(t *testing.T) {
	round1Started := make(chan struct{})
	eng := newScriptedBgEngine(
		// 第 1 轮：模拟已捕获 agy conversationId 后正在执行，收到插话中断
		func(ctx context.Context, turn *cliTurn) cliResult {
			close(round1Started)
			<-ctx.Done()
			return cliResult{
				threadID: "agy_bg_conv_101",
				parts:    []HubPart{{Type: "text", Text: "正在扫描日志文件"}},
				err:      ctx.Err(),
			}
		},
		// 第 2 轮：续跑完成后交付最终结论
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: turn.threadID,
				parts:    []HubPart{{Type: "text", Text: "已按补充要求完成汇总并附带耗时分布"}},
			}
		},
	)

	hub, _, root := newTestBgHub(t, eng)
	ctx := context.Background()
	sess, err := hub.CreateSession(ctx, "后台插话验证", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}

	meta, doneCh, err := hub.DispatchBackgroundTask(ctx, sess.ID, "日志巡检", "统计近24小时报错", "cloud", root, nil)
	if err != nil {
		t.Fatalf("派发后台任务失败: %v", err)
	}

	<-round1Started
	sendRes, _, err := hub.SendToBackgroundTask(ctx, sess.ID, meta.TaskID, "顺便加上 P95 耗时分布")
	if err != nil {
		t.Fatalf("运行中插话失败: %v", err)
	}
	if sendRes.Mode != "steered" {
		t.Fatalf("期望 mode=steered，实际 %q", sendRes.Mode)
	}

	if err := waitErrChan(t, doneCh, "后台任务插话续跑完成"); err != nil {
		t.Fatalf("后台任务最终应成功完成，实际失败: %v", err)
	}

	calls := eng.getCalls()
	if len(calls) != 2 {
		t.Fatalf("期望引擎执行 2 轮（首轮+续跑），实际 %d 轮", len(calls))
	}
	if calls[1].workerKey != calls[0].workerKey {
		t.Fatalf("续跑 workerKey 不一致: round1=%q round2=%q", calls[0].workerKey, calls[1].workerKey)
	}
	if calls[1].threadID != "agy_bg_conv_101" {
		t.Fatalf("续跑未保留原 agy conversationId: got=%q", calls[1].threadID)
	}
	wantHeader := "[你在执行后台任务「日志巡检」中途收到了用户的补充/调整指令（你刚才已产生的上下文与磁盘修改均已保留，请立即采纳并接着完成，不要重头再来）]"
	if !strings.Contains(calls[1].prompt, wantHeader) {
		t.Fatalf("续跑提示词缺少标准补充指令引导头: %s", calls[1].prompt)
	}
	if !strings.Contains(calls[1].prompt, "顺便加上 P95 耗时分布") {
		t.Fatalf("续跑提示词缺少用户补充内容: %s", calls[1].prompt)
	}

	// 验证最终只交付唯一一张完成卡，无中途取消/失败卡片
	msgs, err := hub.GetMessages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 {
		t.Fatalf("期望只交付 1 张最终完成卡，实际 %d 条消息: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "assistant" || msgs[0].TaskID != meta.TaskID {
		t.Fatalf("最终交付卡角色或 taskId 异常: %+v", msgs[0])
	}
	if got := extractMessagePlainText(msgs[0]); !strings.Contains(got, "耗时分布") {
		t.Fatalf("最终交付卡正文不符合预期: %q", got)
	}

	// 验证任务结束后临时进程已调用 discardWorker 释放
	discarded := eng.getDiscarded()
	if len(discarded) != 1 || discarded[0] != sess.ID+"#"+meta.TaskID {
		t.Fatalf("结束后应精准释放临时 workerKey，实际 discarded=%v", discarded)
	}
}

func TestBackgroundTaskConcurrentSteersCoalesced(t *testing.T) {
	round1Started := make(chan struct{})
	allowRound1Exit := make(chan struct{})
	eng := newScriptedBgEngine(
		func(ctx context.Context, turn *cliTurn) cliResult {
			close(round1Started)
			<-ctx.Done()
			<-allowRound1Exit
			return cliResult{
				threadID: "agy_bg_conv_merge",
				err:      ctx.Err(),
			}
		},
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: turn.threadID,
				parts:    []HubPart{{Type: "text", Text: "已一并采纳两条补充要求"}},
			}
		},
	)

	hub, _, root := newTestBgHub(t, eng)
	ctx := context.Background()
	sess, err := hub.CreateSession(ctx, "并发插话合并", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}

	meta, doneCh, err := hub.DispatchBackgroundTask(ctx, sess.ID, "周报整理", "汇总本周进展", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-round1Started

	// 连续并发追加两条补充指令，确认在首轮退出前都落入同一批待采纳队列
	if _, _, err := hub.SendToBackgroundTask(ctx, sess.ID, meta.TaskID, "把风险项单独标红"); err != nil {
		t.Fatalf("第 1 次插话失败: %v", err)
	}
	if _, _, err := hub.SendToBackgroundTask(ctx, sess.ID, meta.TaskID, "末尾附下周排期表"); err != nil {
		t.Fatalf("第 2 次插话失败: %v", err)
	}
	close(allowRound1Exit)

	if err := waitErrChan(t, doneCh, "并发插话合并完成"); err != nil {
		t.Fatalf("后台任务失败: %v", err)
	}

	calls := eng.getCalls()
	if len(calls) != 2 {
		t.Fatalf("两条并发插话应合并成 1 次续跑（总共 2 轮），实际 %d 轮", len(calls))
	}
	p2 := calls[1].prompt
	idx1 := strings.Index(p2, "把风险项单独标红")
	idx2 := strings.Index(p2, "末尾附下周排期表")
	if idx1 < 0 || idx2 < 0 || idx1 >= idx2 {
		t.Fatalf("合并提示词未按顺序包含全部插话内容: %s", p2)
	}

	msgs, _ := hub.GetMessages(ctx, sess.ID)
	if len(msgs) != 1 || msgs[0].Role != "assistant" {
		t.Fatalf("合并续跑后仍应只交付 1 张最终完成卡，实际: %+v", msgs)
	}
}

func TestBackgroundTaskSteerWithoutThreadIDPreservesFallbackContext(t *testing.T) {
	round1Started := make(chan struct{})
	eng := newScriptedBgEngine(
		func(ctx context.Context, turn *cliTurn) cliResult {
			close(round1Started)
			<-ctx.Done()
			// 模拟尚未捕获到 conversationId 时被中断，但已有部分文本产出
			return cliResult{
				threadID: "",
				parts:    []HubPart{{Type: "text", Text: "已排查完前两台节点"}},
				err:      ctx.Err(),
			}
		},
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: "agy_bg_conv_recovered",
				parts:    []HubPart{{Type: "text", Text: "三台节点均核验完成"}},
			}
		},
	)

	hub, _, root := newTestBgHub(t, eng)
	ctx := context.Background()
	sess, err := hub.CreateSession(ctx, "无会话ID兜底", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}

	meta, doneCh, err := hub.DispatchBackgroundTask(ctx, sess.ID, "节点体检", "检查三台服务器磁盘与内存", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-round1Started
	if _, _, err := hub.SendToBackgroundTask(ctx, sess.ID, meta.TaskID, "顺便检查 Swap 使用率"); err != nil {
		t.Fatal(err)
	}
	if err := waitErrChan(t, doneCh, "无threadID续跑完成"); err != nil {
		t.Fatal(err)
	}

	calls := eng.getCalls()
	if len(calls) != 2 {
		t.Fatalf("期望 2 轮，实际 %d", len(calls))
	}
	p2 := calls[1].prompt
	if !strings.Contains(p2, "检查三台服务器磁盘与内存") || !strings.Contains(p2, "已排查完前两台节点") || !strings.Contains(p2, "顺便检查 Swap 使用率") {
		t.Fatalf("无原生会话 ID 时应显式衔接原任务目标与已产出内容，实际 prompt:\n%s", p2)
	}
}

func TestBackgroundTaskResumeAfterFinishWithAndWithoutThreadID(t *testing.T) {
	eng := newScriptedBgEngine(
		// 任务 A：捕获到原生 threadID 后完成
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: "agy_bg_fin_001",
				parts:    []HubPart{{Type: "text", Text: "第一阶段报告：共发现 3 处慢查询"}},
			}
		},
		// 任务 A 续接：应带回原 threadID
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: turn.threadID,
				parts:    []HubPart{{Type: "text", Text: "已补充 3 处慢查询的索引优化 SQL"}},
			}
		},
		// 任务 B：未捕获 threadID 完成
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: "",
				parts:    []HubPart{{Type: "text", Text: "上轮结论：接口延迟平均 120ms"}},
			}
		},
		// 任务 B 续接：显式衔接上轮结论
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: "agy_bg_fin_002",
				parts:    []HubPart{{Type: "text", Text: "已按峰值时段补充延迟曲线"}},
			}
		},
	)

	hub, _, root := newTestBgHub(t, eng)
	ctx := context.Background()
	sess, err := hub.CreateSession(ctx, "刚完成续接验证", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 派发任务 A 并等它完成
	metaA, doneA, err := hub.DispatchBackgroundTask(ctx, sess.ID, "慢查询分析", "分析数据库慢查询日志", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitErrChan(t, doneA, "任务A完成"); err != nil {
		t.Fatal(err)
	}

	// 验证近期完成缓存包含任务 A
	recent := hub.RecentFinishedBackgroundTasks(sess.ID)
	if len(recent) != 1 || recent[0].TaskID != metaA.TaskID || !recent[0].HasThread {
		t.Fatalf("近期完成缓存不符合预期: %+v", recent)
	}

	// 对刚完成的任务 A 原脉络追问
	resA, resumeDoneA, err := hub.SendToBackgroundTask(ctx, sess.ID, metaA.TaskID, "顺便把对应的建索引 SQL 写出来")
	if err != nil {
		t.Fatalf("续接刚完成任务A失败: %v", err)
	}
	if resA.Mode != "resumed" || resA.TaskID != metaA.TaskID {
		t.Fatalf("续接回执异常: %+v", resA)
	}
	if err := waitErrChan(t, resumeDoneA, "任务A续接完成"); err != nil {
		t.Fatal(err)
	}

	// 2. 派发任务 B（不返回 threadID）并完成，再续接
	metaB, doneB, err := hub.DispatchBackgroundTask(ctx, sess.ID, "延迟测速", "测算核心接口平均延迟", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitErrChan(t, doneB, "任务B完成"); err != nil {
		t.Fatal(err)
	}
	resB, resumeDoneB, err := hub.SendToBackgroundTask(ctx, sess.ID, metaB.TaskID, "再补一下晚高峰数据")
	if err != nil {
		t.Fatalf("续接无threadID任务B失败: %v", err)
	}
	if resB.Mode != "resumed" {
		t.Fatalf("期望 mode=resumed，实际 %q", resB.Mode)
	}
	if err := waitErrChan(t, resumeDoneB, "任务B续接完成"); err != nil {
		t.Fatal(err)
	}

	calls := eng.getCalls()
	if len(calls) != 4 {
		t.Fatalf("期望 4 次引擎执行，实际 %d", len(calls))
	}
	if calls[1].threadID != "agy_bg_fin_001" {
		t.Fatalf("任务A续接未复用原 agySessionID: got=%q", calls[1].threadID)
	}
	if calls[3].threadID != "" || !strings.Contains(calls[3].prompt, "上轮结论：接口延迟平均 120ms") {
		t.Fatalf("任务B无原生ID续接时未显式衔接上轮结论: %s", calls[3].prompt)
	}

	// 3. 验证服务重启冷加载后，近期完成缓存依然可以从磁盘恢复
	hubReloaded := newCLIHub("agy", eng, root, filepath.Join(root, "chats"), hub.nodes)
	reloadedRecent := hubReloaded.RecentFinishedBackgroundTasks(sess.ID)
	if len(reloadedRecent) != 2 {
		t.Fatalf("冷加载后应恢复 2 条近期完成记录，实际 %+v", reloadedRecent)
	}

	// 4. 不存在的 taskId 返回 ErrBackgroundTaskNotFound
	if _, _, err := hub.SendToBackgroundTask(ctx, sess.ID, "bg_not_exist", "补一下"); !errors.Is(err, ErrBackgroundTaskNotFound) {
		t.Fatalf("不存在的 taskId 应返回 ErrBackgroundTaskNotFound，实际: %v", err)
	}
}

func TestBackgroundTaskSendHTTPAnd404(t *testing.T) {
	eng := newScriptedBgEngine(
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: "agy_http_bg_1",
				parts:    []HubPart{{Type: "text", Text: "HTTP 后台初稿已完成"}},
			}
		},
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: turn.threadID,
				parts:    []HubPart{{Type: "text", Text: "HTTP 后台补充已完成"}},
			}
		},
		func(ctx context.Context, turn *cliTurn) cliResult {
			return cliResult{
				threadID: turn.threadID,
				parts:    []HubPart{{Type: "text", Text: "HTTP 会话级直发补充已完成"}},
			}
		},
	)

	hub, mgr, root := newTestBgHub(t, eng)
	name := "测试研发助理"
	slug := "dev-send-test"
	node := "cloud"
	ast, err := mgr.Create(AssistantInput{Name: &name, Slug: &slug, NodeID: &node})
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := mgr.OpenSession(context.Background(), ast.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 注册助理路由与会话 send 路由（与 main.go 保持一致）
	auth := NewAuthManager("test-pass")
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux, auth, nil)
	mux.HandleFunc("POST /hub/api/sessions/{id}/tasks/{taskId}/send", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		taskID := r.PathValue("taskId")
		var req struct {
			Message string `json:"message"`
			Prompt  string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		res, _, err := hub.SendToBackgroundTask(r.Context(), id, taskID, firstNonEmptyString(req.Message, req.Prompt))
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrBackgroundTaskNotFound) || strings.Contains(err.Error(), "会话不存在") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": res.Mode, "task": res.Task})
	}))

	newAuthedReq := func(method, url, body string) *http.Request {
		var r *http.Request
		if body != "" {
			r = httptest.NewRequest(method, url, bytes.NewBufferString(body))
		} else {
			r = httptest.NewRequest(method, url, nil)
		}
		r.Header.Set("Authorization", "Bearer test-pass")
		return r
	}

	// 1. 不存在的 taskId 在助理路由与会话路由均返回 404
	for _, url := range []string{
		"/hub/api/assistants/" + ast.Slug + "/tasks/bg_missing/send",
		"/hub/api/sessions/" + sess.ID + "/tasks/bg_missing/send",
	} {
		req := newAuthedReq(http.MethodPost, url, `{"message":"补充"}`)
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, req)
		if rr.Code != http.StatusNotFound {
			t.Fatalf("%s 期望 HTTP 404，实际 %d: %s", url, rr.Code, rr.Body.String())
		}
	}

	// 2. 派发并等待第 1 次完成，检查 GET /tasks 返回 recentFinished
	meta, done1, err := hub.DispatchBackgroundTask(context.Background(), sess.ID, "接口压测", "跑一遍基准", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := waitErrChan(t, done1, "HTTP初稿完成"); err != nil {
		t.Fatal(err)
	}

	getReq := newAuthedReq(http.MethodGet, "/hub/api/assistants/"+ast.Slug+"/tasks", "")
	getRR := httptest.NewRecorder()
	mux.ServeHTTP(getRR, getReq)
	if getRR.Code != http.StatusOK {
		t.Fatalf("GET /tasks 失败: %d %s", getRR.Code, getRR.Body.String())
	}
	var tasksResp struct {
		SessionID      string            `json:"sessionId"`
		Tasks          []HubActiveTask   `json:"tasks"`
		RecentFinished []HubFinishedTask `json:"recentFinished"`
	}
	if err := json.Unmarshal(getRR.Body.Bytes(), &tasksResp); err != nil {
		t.Fatal(err)
	}
	if len(tasksResp.RecentFinished) != 1 || tasksResp.RecentFinished[0].TaskID != meta.TaskID {
		t.Fatalf("GET /tasks 应返回 recentFinished，实际: %+v", tasksResp)
	}

	// 3. 通过助理 send 路由使用兼容字段 prompt 触发刚完成续接
	sendReq := newAuthedReq(http.MethodPost, "/hub/api/assistants/"+ast.Slug+"/tasks/"+meta.TaskID+"/send", `{"prompt":"补跑一组高并发"}`)
	sendRR := httptest.NewRecorder()
	mux.ServeHTTP(sendRR, sendReq)
	if sendRR.Code != http.StatusOK {
		t.Fatalf("POST assistant send 失败: %d %s", sendRR.Code, sendRR.Body.String())
	}
	var sendResp struct {
		OK   bool   `json:"ok"`
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(sendRR.Body.Bytes(), &sendResp); err != nil {
		t.Fatal(err)
	}
	if !sendResp.OK || sendResp.Mode != "resumed" {
		t.Fatalf("POST assistant send 响应异常: %+v", sendResp)
	}

	// 等待续接完成
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(eng.getCalls()) >= 2 {
			hub.mu.Lock()
			stillRunning := len(hub.subTurns[sess.ID])
			hub.mu.Unlock()
			if stillRunning == 0 {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(eng.getCalls()) != 2 {
		t.Fatalf("期望续接后共执行 2 轮，实际 %d", len(eng.getCalls()))
	}

	// 4. 再通过 session 级 send 路由验证前端任务条直发接口正常返回 200
	sessSendReq := newAuthedReq(http.MethodPost, "/hub/api/sessions/"+sess.ID+"/tasks/"+meta.TaskID+"/send", `{"message":"再确认一次错误率"}`)
	sessSendRR := httptest.NewRecorder()
	mux.ServeHTTP(sessSendRR, sessSendReq)
	if sessSendRR.Code != http.StatusOK {
		t.Fatalf("POST session send 失败: %d %s", sessSendRR.Code, sessSendRR.Body.String())
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		hub.mu.Lock()
		stillRunning := len(hub.subTurns[sess.ID])
		hub.mu.Unlock()
		if stillRunning == 0 && len(eng.getCalls()) >= 3 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if len(eng.getCalls()) != 3 {
		t.Fatalf("session send 后期望共执行 3 轮，实际 %d", len(eng.getCalls()))
	}
}

func TestBackgroundTaskCancelClearsPendingSteers(t *testing.T) {
	round1Started := make(chan struct{})
	allowRound1Exit := make(chan struct{})
	eng := newScriptedBgEngine(
		func(ctx context.Context, turn *cliTurn) cliResult {
			close(round1Started)
			<-ctx.Done()
			<-allowRound1Exit
			return cliResult{threadID: "agy_cancel_test", err: ctx.Err()}
		},
	)
	hub, _, root := newTestBgHub(t, eng)
	ctx := context.Background()
	sess, err := hub.CreateSession(ctx, "插话后主动取消", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	meta, doneCh, err := hub.DispatchBackgroundTask(ctx, sess.ID, "导出数据", "导出近一月记录", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	<-round1Started
	if _, _, err := hub.SendToBackgroundTask(ctx, sess.ID, meta.TaskID, "加一列时间"); err != nil {
		t.Fatal(err)
	}
	// 在首轮还未退出前用户改为明确取消
	if err := hub.CancelTask(ctx, sess.ID, meta.TaskID); err != nil {
		t.Fatal(err)
	}
	close(allowRound1Exit)

	err = waitErrChan(t, doneCh, "主动取消后台任务")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("主动取消应返回 context.Canceled，实际: %v", err)
	}
	if len(eng.getCalls()) != 1 {
		t.Fatalf("主动取消后不应继续续跑，实际执行 %d 轮", len(eng.getCalls()))
	}
	msgs, _ := hub.GetMessages(ctx, sess.ID)
	if len(msgs) != 1 || msgs[0].Role != "error" || !strings.Contains(msgs[0].Text, "已取消后台任务") {
		t.Fatalf("主动取消后应落盘取消提示卡，实际: %+v", msgs)
	}
}

func TestAssistantPromptsContainSendGuidance(t *testing.T) {
	hub, mgr, root := newTestBgHub(t, newScriptedBgEngine())
	name := "统筹助理"
	slug := "chief-send"
	node := "cloud"
	ast, err := mgr.Create(AssistantInput{Name: &name, Slug: &slug, NodeID: &node})
	if err != nil {
		t.Fatal(err)
	}
	sess, _, err := mgr.OpenSession(context.Background(), ast.ID)
	if err != nil {
		t.Fatal(err)
	}

	wantSendCmd := "link-assistant send " + ast.Slug + " <taskId>"
	fgFull, _ := hub.buildPromptPrefixWithRole(context.Background(), sess.ID, ast.ID, "cloud", root, "查一下", promptInjectState{}, true, false)
	if !strings.Contains(fgFull, wantSendCmd) {
		t.Fatalf("FullBlock 缺少 send 指令引导: want %q", wantSendCmd)
	}
	fgBrief, _ := hub.buildPromptPrefixWithRole(context.Background(), sess.ID, ast.ID, "cloud", root, "追问一下", promptInjectState{}, false, false)
	if !strings.Contains(fgBrief, wantSendCmd) {
		t.Fatalf("BriefReminder 缺少 send 指令引导: want %q", wantSendCmd)
	}

	hub.mu.Lock()
	hub.subTurns[sess.ID] = map[string]*activeSubTurn{
		"bg_live": {
			meta: HubActiveTask{
				TaskID:    "bg_live",
				Label:     "日志核查",
				StartedAt: time.Now().Add(-20 * time.Second).UnixMilli(),
				Parallel:  true,
			},
		},
	}
	hub.recordFinishedSubTurnLocked(sess.ID, &finishedSubTurn{
		TaskID:     "bg_done",
		SessionID:  sess.ID,
		Label:      "压测报告",
		Status:     "succeeded",
		FinishedAt: time.Now().UnixMilli(),
	})
	hub.mu.Unlock()

	workersPrompt := hub.ActiveBackgroundWorkersPrompt(sess.ID)
	if !strings.Contains(workersPrompt, wantSendCmd) {
		t.Fatalf("ActiveBackgroundWorkersPrompt 缺少带真实 slug 的 send 引导: %s", workersPrompt)
	}
	if !strings.Contains(workersPrompt, "bg_live") || !strings.Contains(workersPrompt, "<RECENT_FINISHED_BACKGROUND_WORKERS") || !strings.Contains(workersPrompt, "bg_done") {
		t.Fatalf("ActiveBackgroundWorkersPrompt 未同时展示运行中与近期已完成可续接任务: %s", workersPrompt)
	}
}
