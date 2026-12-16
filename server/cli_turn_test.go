package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type recordedEngine struct {
	prompts chan *cliTurn
	results chan cliResult
}

func recordEngine() *recordedEngine {
	return &recordedEngine{make(chan *cliTurn, 8), make(chan cliResult, 8)}
}
func (*recordedEngine) ListModels(context.Context) ([]HubModel, error) { return nil, nil }
func (*recordedEngine) discard(string)                                 {}
func (*recordedEngine) warm(string, *ModelRef) bool                    { return false }
func (*recordedEngine) title(context.Context, string, *ModelRef) (string, error) {
	return "测试", nil
}
func (r *recordedEngine) run(ctx context.Context, turn *cliTurn) cliResult {
	r.prompts <- turn
	select {
	case result := <-r.results:
		return result
	case <-ctx.Done():
		return cliResult{err: ctx.Err()}
	}
}

func testHub(t *testing.T, root string, agy, codex cliEngine) *CLIHub {
	t.Helper()
	t.Setenv("HOME", root)
	nodes := NewNodeManager("", "", "")
	nodes.nodes = []NodeConfig{{ID: "cloud", OS: "linux", DefaultDir: root}}
	hub := newCLIHub("agy", agy, root, filepath.Join(root, "chats"), nodes)
	hub.engines["codex"] = codex
	return hub
}
func waitForTurn(t *testing.T, receipt turnReceipt) error {
	t.Helper()
	select {
	case err, ok := <-receipt.done:
		if !ok {
			t.Fatal("缺少执行结果")
		}
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("轮次未结束")
	}
	return nil
}

func TestEngineSwitchAndColdResume(t *testing.T) {
	root := t.TempDir()
	agy, codex := recordEngine(), recordEngine()
	hub := testHub(t, root, agy, codex)
	ctx := context.Background()
	sess, err := hub.CreateSession(ctx, "联调", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := func(engine *recordedEngine, provider, thread, question, answer string) *cliTurn {
		t.Helper()
		engine.results <- cliResult{threadID: thread, parts: []HubPart{{Type: "tool", Output: "不能传播原始工具结果"}, {Type: "reasoning", Text: "不能传播内部数据"}, {Type: "text", Text: answer}}}
		rec, err := hub.startTurn(ctx, sess.ID, turnRequest{text: question, model: &ModelRef{ProviderID: provider, ID: "model"}})
		if err != nil {
			t.Fatal(err)
		}
		if err = waitForTurn(t, rec); err != nil {
			t.Fatal(err)
		}
		return <-engine.prompts
	}
	run(agy, "agy", "a1", "需求甲", "答复甲")
	turn := run(codex, "codex", "c1", "需求乙", "答复乙")
	if turn.threadID != "" || !strings.Contains(turn.prompt, "需求甲") || !strings.Contains(turn.prompt, "答复甲") || strings.Contains(turn.prompt, "不能传播") {
		t.Fatal("首轮引擎交接有误")
	}
	hub = testHub(t, root, agy, codex)
	turn = run(codex, "codex", "c1", "再问一次", "已回答")
	if turn.threadID != "c1" || strings.Contains(turn.prompt, "需求乙") {
		t.Fatal("原生线程恢复错误或重复回放历史")
	}
	turn = run(agy, "agy", "a1", "切回", "收到")
	if turn.threadID != "a1" || !strings.Contains(turn.prompt, "答复乙") || strings.Contains(turn.prompt, "答复甲") {
		t.Fatal("切回时未按引擎游标增量交接")
	}
	if _, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "不可降级", model: &ModelRef{ProviderID: "wrong", ID: "x"}}); err == nil {
		t.Fatal("未知引擎未报错")
	}
	msgs, _ := hub.GetMessages(ctx, sess.ID)
	if len(msgs) != 8 {
		t.Fatalf("对话发生丢失或多写：%d", len(msgs))
	}
}

func TestCodexEffortSelection(t *testing.T) {
	c := &codexRuntime{model: "model", effort: "medium", efforts: []string{"low", "medium", "high"}}
	list, err := c.ListModels(context.Background())
	if err != nil || len(list) != 3 || list[0].ID != "model" || !list[0].DefaultEffort {
		t.Fatalf("默认档位错误：%v", list)
	}
	for _, m := range list {
		if level, err := c.resolveEffort(m.ID); err != nil || level != m.Effort {
			t.Fatalf("档位未正确传给 CLI：%v", m)
		}
	}
	if _, err := c.resolveEffort("model@unknown"); err == nil {
		t.Fatal("不应将未知档位改为默认档")
	}
}

func TestLegacyThreadHandoff(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "chats"), 0700); err != nil {
		t.Fatal(err)
	}
	data := `{"id":"agy_old","nodeId":"cloud","agyConversationId":"original","messages":[{"id":"m1","role":"user","text":"之前的消息"}]}`
	if err := os.WriteFile(filepath.Join(root, "chats", "agy_old.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	h := testHub(t, root, recordEngine(), recordEngine())
	rec := h.sessions["agy_old"]
	if rec == nil || rec.LastEngine != "agy" || rec.Threads["agy"].ID != "original" || rec.Threads["agy"].Through != "m1" {
		t.Fatalf("旧会话恢复失败：%+v", rec)
	}
}

func TestAutomationOwnsTurnUntilResult(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	agy, codex := recordEngine(), recordEngine()
	hub := testHub(t, root, agy, codex)
	model := &ModelRef{ProviderID: "codex", ID: "astra"}
	sess, err := hub.CreateSession(ctx, "工作", "cloud", root, model)
	if err != nil {
		t.Fatal(err)
	}
	foreground, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "继续开发"})
	if err != nil {
		t.Fatal(err)
	}
	<-codex.prompts
	mgr, err := NewAutomationManager(filepath.Join(root, "automations.json"), hub, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	name, prompt := "巡检", "检查"
	task, err := mgr.Create(AutomationInput{Name: &name, Prompt: &prompt, SessionID: &sess.ID, Model: &ModelRef{ProviderID: "agy", ID: "low"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = mgr.RunNow(ctx, task.ID, "manual"); err == nil {
		t.Fatal("后台任务不应抢占前台")
	}
	codex.results <- cliResult{threadID: "c1", parts: []HubPart{{Type: "text", Text: "完成"}}}
	if err = waitForTurn(t, foreground); err != nil {
		t.Fatal(err)
	}
	_, snap, err := mgr.RunNow(ctx, task.ID, "schedule")
	if err != nil || snap.LastStatus != "running" || snap.RecentRuns[0].FinishedAt != 0 {
		t.Fatalf("派发后状态错误：%v %v", snap, err)
	}
	<-agy.prompts
	if _, _, err = mgr.RunNow(ctx, task.ID, "schedule"); err == nil {
		t.Fatal("同一任务不应重入")
	}
	agy.results <- cliResult{err: errors.New("模拟执行失败")}
	until := time.Now().Add(3 * time.Second)
	for time.Now().Before(until) && mgr.List()[0].LastStatus == "running" {
		time.Sleep(time.Millisecond)
	}
	got := mgr.List()[0]
	if got.LastStatus != "error" || got.LastError != "模拟执行失败" || got.RecentRuns[0].FinishedAt == 0 {
		t.Fatalf("执行失败未回写：%+v", got)
	}
	cur, _ := hub.GetSession(ctx, sess.ID)
	if cur.Model.ProviderID != "codex" {
		t.Fatal("后台任务覆盖了前台默认模型")
	}
}

func TestHiddenSessionAutoUnhideOnUserMessage(t *testing.T) {
	root := t.TempDir()
	engine := recordEngine()
	hub := testHub(t, root, engine, engine)
	ctx := context.Background()

	hid, err := hub.CreateHiddenSession(ctx, "后台巡检子会话", "cloud", root, nil)
	if err != nil {
		t.Fatalf("CreateHiddenSession failed: %v", err)
	}
	if !hid.Hidden {
		t.Fatal("新建后台子会话应默认 Hidden=true")
	}

	// 后台自动化执行不改变 Hidden 状态
	bg, err := hub.startTurn(ctx, hid.ID, turnRequest{text: "后台巡检", background: true})
	if err != nil {
		t.Fatalf("background startTurn failed: %v", err)
	}
	<-engine.prompts
	engine.results <- cliResult{parts: []HubPart{{Type: "text", Text: "巡检完成"}}}
	if err := waitForTurn(t, bg); err != nil {
		t.Fatalf("background turn failed: %v", err)
	}
	afterBG, _ := hub.GetSession(ctx, hid.ID)
	if !afterBG.Hidden {
		t.Fatal("后台自动化执行不应解除隐藏")
	}

	// 用户前台主动发消息后自动解除隐藏，出现在左侧列表
	fg, err := hub.startTurn(ctx, hid.ID, turnRequest{text: "用户主动续聊"})
	if err != nil {
		t.Fatalf("foreground startTurn failed: %v", err)
	}
	<-engine.prompts
	engine.results <- cliResult{parts: []HubPart{{Type: "text", Text: "已收到"}}}
	if err := waitForTurn(t, fg); err != nil {
		t.Fatalf("foreground turn failed: %v", err)
	}
	afterFG, _ := hub.GetSession(ctx, hid.ID)
	if afterFG.Hidden {
		t.Fatal("用户前台发消息后应自动取消隐藏")
	}
}

func TestExplicitInterruption(t *testing.T) {
	root := t.TempDir()
	engine := recordEngine()
	hub := testHub(t, root, engine, engine)
	ctx := context.Background()
	sess, _ := hub.CreateSession(ctx, "测试", "cloud", root, nil)
	first, _ := hub.startTurn(ctx, sess.ID, turnRequest{text: "第一轮"})
	<-engine.prompts
	second, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "第二轮", interrupt: true})
	if err != nil {
		t.Fatal(err)
	}
	if !errors.Is(waitForTurn(t, first), context.Canceled) {
		t.Fatal("未收到上一轮中断回执")
	}
	<-engine.prompts
	if len(hub.BusySessions()) != 1 {
		t.Fatal("旧轮次清理影响新轮次")
	}
	engine.results <- cliResult{parts: []HubPart{{Type: "text", Text: "第二轮结果"}}}
	if err := waitForTurn(t, second); err != nil {
		t.Fatal(err)
	}
}

func TestCodexProtocol(t *testing.T) {
	for _, mode := range []string{"completed", "failed", "eof", "resumeFailure"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			script := `#!/bin/sh
set -eu
read -r init
case "$init" in *initialize*) ;; *) exit 1;; esac
echo '{"id":1,"result":{}}'
read -r initialized
read -r thread
case "$thread" in *thread/resume*thread-a*) ;; *) exit 2;; esac
case "$thread" in *on-request*auto_review*) ;; *) exit 4;; esac
if [ "MODE" = "resumeFailure" ]; then
 echo '{"id":2,"error":{"message":"无法恢复"}}'
 exit 0
fi
echo '{"id":2,"result":{"thread":{"id":"thread-a"},"model":"chosen"}}'
read -r turn
case "$turn" in *localImage*) ;; *) exit 3;; esac
echo '{"id":3,"result":{"turn":{"id":"T"}}}'
echo '{"method":"turn/completed","params":{"turn":{"id":"T","status":"failed"},"threadId":"另一个线程"}}'
echo '{"method":"item/started","params":{"threadId":"thread-a","turnId":"T","item":{"id":"tool","type":"commandExecution","command":"echo test"}}}'
echo '{"method":"item/completed","params":{"threadId":"thread-a","turnId":"T","item":{"id":"tool","type":"commandExecution","status":"completed","exitCode":1}}}'
echo '{"method":"item/agentMessage/delta","params":{"threadId":"thread-a","turnId":"T","itemId":"msg","delta":"正常"}}'
echo '{"method":"item/completed","params":{"threadId":"thread-a","turnId":"T","item":{"id":"msg","type":"agentMessage","text":"正常回复"}}}'
if [ "MODE" = "eof" ]; then exit 0; fi
echo '{"method":"turn/completed","params":{"threadId":"thread-a","turn":{"id":"T","status":"MODE"}}}'
`
			bin := filepath.Join(root, "codex")
			if err := os.WriteFile(bin, []byte(strings.ReplaceAll(script, "MODE", mode)), 0700); err != nil {
				t.Fatal(err)
			}
			c := &codexRuntime{bin: bin, workspace: root, nodes: &NodeManager{}, model: "chosen", effort: "high"}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			r := c.run(ctx, &cliTurn{hub: &CLIHub{}, threadID: "thread-a", model: &ModelRef{ID: "chosen"}, images: []PromptImage{{Kind: "image", Path: "/tmp/test.png"}}})
			if mode != "completed" {
				if r.err == nil {
					t.Fatal("不能伪装成功")
				}
				if mode == "resumeFailure" && !strings.Contains(r.err.Error(), "无法恢复") {
					t.Fatal(r.err)
				}
				return
			}
			if r.err != nil || r.threadID != "thread-a" || len(r.parts) != 2 || r.parts[0].Status != "error" || r.parts[1].Text != "正常回复" {
				t.Fatalf("协议处理异常：%+v", r)
			}
		})
	}
}

type keyedRun struct {
	turn   *cliTurn
	result chan cliResult
}

type keyedEngine struct {
	started chan keyedRun
}

func newKeyedEngine() *keyedEngine {
	return &keyedEngine{started: make(chan keyedRun, 16)}
}
func (*keyedEngine) ListModels(context.Context) ([]HubModel, error)           { return nil, nil }
func (*keyedEngine) discard(string)                                           {}
func (*keyedEngine) warm(string, *ModelRef) bool                              { return false }
func (*keyedEngine) title(context.Context, string, *ModelRef) (string, error) { return "测试", nil }
func (k *keyedEngine) run(ctx context.Context, turn *cliTurn) cliResult {
	ch := make(chan cliResult, 1)
	k.started <- keyedRun{turn: turn, result: ch}
	select {
	case res := <-ch:
		return res
	case <-ctx.Done():
		return cliResult{err: ctx.Err()}
	}
}

func TestInboxCoalescingSingleVoiceReply(t *testing.T) {
	root := t.TempDir()
	eng := newKeyedEngine()
	hub := testHub(t, root, eng, eng)
	mgr, err := NewAssistantManager(filepath.Join(root, "hub-assistants.json"), filepath.Join(root, "assistants"), hub)
	if err != nil {
		t.Fatal(err)
	}
	hub.SetAssistants(mgr)

	ctx := context.Background()
	sess, _, err := mgr.OpenSession(ctx, "ast_office")
	if err != nil {
		t.Fatal(err)
	}

	// 1. 启动主线第 1 轮
	rec1, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "先看看这个界面", dispatchMode: "auto"})
	if err != nil || rec1.mode != "main" {
		t.Fatalf("主线启动异常: rec=%+v err=%v", rec1, err)
	}
	run1 := <-eng.started

	// 2. 主线运行期间用户连发 3 句话，应全部合批进入收件箱，绝不盲目裂变重复分身
	for _, msg := range []string{"感觉按钮太多有点乱", "呈现方式也有点乱", "应该由你统一来调配"} {
		r, err := hub.startTurn(ctx, sess.ID, turnRequest{text: msg, dispatchMode: "auto"})
		if err != nil || r.mode != "coalesced" || r.userMessageID == "" {
			t.Fatalf("忙时连发应进入合批收件箱: rec=%+v err=%v", r, err)
		}
	}
	select {
	case extra := <-eng.started:
		t.Fatalf("忙时连发不应擅自裂变额外分身: %+v", extra.turn)
	case <-time.After(40 * time.Millisecond):
	}

	// 3. 第 1 轮完成后，3 条连发消息应被合并为唯一一轮发给同一个主助理
	run1.result <- cliResult{threadID: "main_t1", parts: []HubPart{{Type: "text", Text: "好的我先看一下"}}}
	if err := waitForTurn(t, rec1); err != nil {
		t.Fatal(err)
	}
	var run2 keyedRun
	select {
	case run2 = <-eng.started:
	case <-time.After(3 * time.Second):
		t.Fatal("主线结束后未触发合批轮次")
	}
	for _, want := range []string{"按钮太多", "呈现方式", "统一来调配"} {
		if !strings.Contains(run2.turn.prompt, want) {
			t.Fatalf("合批轮次缺少用户消息 %q:\n%s", want, run2.turn.prompt)
		}
	}
	run2.result <- cliResult{threadID: "main_t1", parts: []HubPart{{Type: "text", Text: "收到，三条意见我一次合并处理"}}}

	// 等待空闲并校验消息条数（1+3 用户消息 + 2 助理消息 = 6 条，绝无重复用户气泡或重复分身回复）
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		info, _ := hub.GetSession(ctx, sess.ID)
		if !info.Busy && info.QueuedCount == 0 {
			msgs, _ := hub.GetMessages(ctx, sess.ID)
			if len(msgs) != 6 {
				t.Fatalf("期望 6 条消息（4 问 + 2 统一答），实际 %d: %+v", len(msgs), msgs)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("合批轮次结束后会话未回归空闲")
}

func TestAssistantControlledBackgroundDispatch(t *testing.T) {
	root := t.TempDir()
	eng := newKeyedEngine()
	hub := testHub(t, root, eng, eng)
	mgr, err := NewAssistantManager(filepath.Join(root, "hub-assistants.json"), filepath.Join(root, "assistants"), hub)
	if err != nil {
		t.Fatal(err)
	}
	hub.SetAssistants(mgr)
	ctx := context.Background()

	sess, _, err := mgr.OpenSession(ctx, "ast_office")
	if err != nil {
		t.Fatal(err)
	}

	// 1. 主助理自主派发后台静默任务
	meta, bgDone, err := hub.DispatchBackgroundTask(ctx, sess.ID, "查飞书席位", "核对飞书企业席位余量", "", "", nil)
	if err != nil || !meta.Parallel || meta.TaskID == "" {
		t.Fatalf("后台派发失败: meta=%+v err=%v", meta, err)
	}
	bgRun := <-eng.started
	if !bgRun.turn.ephemeral || !bgRun.turn.silentStream || bgRun.turn.threadID != "" {
		t.Fatalf("后台任务应为静默临时独立进程: %+v", bgRun.turn)
	}

	// 前台不阻塞，且热更新守卫 BusySessions 能正确识别后台任务
	info, _ := hub.GetSession(ctx, sess.ID)
	if info.Busy || len(info.ActiveTasks) != 1 || !info.ActiveTasks[0].Parallel {
		t.Fatalf("后台任务不应锁死前台状态: %+v", info)
	}
	if len(hub.BusySessions()) != 1 {
		t.Fatal("热更新守卫应感知后台进行中任务")
	}
	// 运行中不往前台聊天流刷半成品气泡
	if liveMsgs, _ := hub.GetMessages(ctx, sess.ID); len(liveMsgs) != 0 {
		t.Fatalf("静默后台任务运行中不应污染前台聊天流: %+v", liveMsgs)
	}

	// 2. 后台任务运行期间用户继续聊，主助理可实时感知 <ACTIVE_BACKGROUND_WORKERS>
	fg1, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "顺便问下飞书那个在跑吗", dispatchMode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	fgRun1 := <-eng.started
	if !strings.Contains(fgRun1.turn.prompt, "<ACTIVE_BACKGROUND_WORKERS") || !strings.Contains(fgRun1.turn.prompt, "查飞书席位") {
		t.Fatalf("主助理未实时感知后台任务:\n%s", fgRun1.turn.prompt)
	}
	fgRun1.result <- cliResult{threadID: "m1", parts: []HubPart{{Type: "text", Text: "正在后台查着呢"}}}
	if err := waitForTurn(t, fg1); err != nil {
		t.Fatal(err)
	}

	// 3. 后台任务完成：整卡交付到主对话，并在下一轮把结论摘要回灌主助理
	bgRun.result <- cliResult{parts: []HubPart{{Type: "text", Text: "飞书增补包还剩 4 席"}}}
	if err := <-bgDone; err != nil {
		t.Fatalf("后台任务执行异常: %v", err)
	}
	msgsAfter, _ := hub.GetMessages(ctx, sess.ID)
	foundDeliverable := false
	for _, m := range msgsAfter {
		if m.Role == "assistant" && m.TaskID == meta.TaskID && m.TaskLabel == "查飞书席位" {
			foundDeliverable = true
		}
	}
	if !foundDeliverable {
		t.Fatalf("后台任务完成后未生成交付卡片: %+v", msgsAfter)
	}

	fg2, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "把徐江平加进那 4 个席位", dispatchMode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	fgRun2 := <-eng.started
	if !strings.Contains(fgRun2.turn.prompt, "飞书增补包还剩 4 席") {
		t.Fatalf("后台任务结论未自动回灌主助理:\n%s", fgRun2.turn.prompt)
	}
	fgRun2.result <- cliResult{threadID: "m1", parts: []HubPart{{Type: "text", Text: "好的已处理"}}}
	if err := waitForTurn(t, fg2); err != nil {
		t.Fatal(err)
	}
}

func TestCoalescedMessagesStayAfterActiveTurn(t *testing.T) {
	eng := newKeyedEngine()
	hub := testHub(t, t.TempDir(), eng, eng)
	ctx := context.Background()
	sess, err := hub.CreateSession(ctx, "顺序验证", "cloud", "/tmp", nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 第一轮开始执行（尚未结束）
	r1, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "第一条长任务", dispatchMode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	run1 := <-eng.started

	// 2. 第一轮仍在执行时，用户连续发来两条排队消息
	r2, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "第二条补充", dispatchMode: "auto"})
	if err != nil || r2.mode != "coalesced" {
		t.Fatalf("期望第二条进入排队合批: mode=%q err=%v", r2.mode, err)
	}
	r3, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "第三条补充", dispatchMode: "auto"})
	if err != nil || r3.mode != "coalesced" {
		t.Fatalf("期望第三条进入排队合批: mode=%q err=%v", r3.mode, err)
	}

	// 3. 验证第一轮执行期间，GetMessages 返回的顺序严格为 [u1, a1(live), u2, u3]（绝不能把 u2/u3 顶到 a1 上面）
	liveMsgs, err := hub.GetMessages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(liveMsgs) != 4 {
		t.Fatalf("期望忙时共 4 条消息 [u1, a1, u2, u3]，实际=%d: %+v", len(liveMsgs), liveMsgs)
	}
	if liveMsgs[0].Role != "user" || liveMsgs[1].Role != "assistant" || liveMsgs[2].ID != r2.userMessageID || liveMsgs[3].ID != r3.userMessageID {
		t.Fatalf("忙时消息顺序错位，新消息被顶到了旧回复上面: [%s:%s, %s:%s, %s:%s, %s:%s]",
			liveMsgs[0].Role, liveMsgs[0].ID, liveMsgs[1].Role, liveMsgs[1].ID, liveMsgs[2].Role, liveMsgs[2].ID, liveMsgs[3].Role, liveMsgs[3].ID)
	}

	// 校验 session 摘要中 queuedItems 带有 userMessageId
	hs, err := hub.GetSession(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(hs.QueuedItems) != 2 || hs.QueuedItems[0].UserMessageID != r2.userMessageID || hs.QueuedItems[1].UserMessageID != r3.userMessageID {
		t.Fatalf("queuedItems 缺少精确 userMessageId: %+v", hs.QueuedItems)
	}

	// 4. 第一轮结束落盘，紧接着自动触发第二轮合批，验证最终永久顺序仍为 [u1, a1, u2, u3, a2]
	run1.result <- cliResult{threadID: "th1", parts: []HubPart{{Type: "text", Text: "第一条回复完成"}}}
	if err := waitForTurn(t, r1); err != nil {
		t.Fatal(err)
	}
	run2 := <-eng.started
	run2.result <- cliResult{threadID: "th1", parts: []HubPart{{Type: "text", Text: "第二三条合并回复完成"}}}
	// 等待第二轮落盘结束
	for i := 0; i < 60; i++ {
		finalMsgs, _ := hub.GetMessages(ctx, sess.ID)
		if len(finalMsgs) == 5 && finalMsgs[4].Role == "assistant" && extractMessagePlainText(finalMsgs[4]) != "" {
			if finalMsgs[0].Role != "user" || finalMsgs[1].Role != "assistant" || finalMsgs[2].ID != r2.userMessageID || finalMsgs[3].ID != r3.userMessageID {
				t.Fatalf("完成后最终落盘顺序错位: %+v", finalMsgs)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("等待合批回复完成超时")
}

func TestSteerQueuedInterruptsAndContinuesWithSupplement(t *testing.T) {
	eng := newKeyedEngine()
	hub := testHub(t, t.TempDir(), eng, eng)
	ctx := context.Background()
	sess, err := hub.CreateSession(ctx, "立即插话验证", "cloud", "/tmp", nil)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 第一轮长任务运行中
	r1, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "长任务开发中", dispatchMode: "auto"})
	if err != nil {
		t.Fatal(err)
	}
	run1 := <-eng.started

	// 2. 用户发一条紧急补充消息进入排队
	r2, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "先别动手机测试，只写代码", dispatchMode: "auto"})
	if err != nil || r2.mode != "coalesced" {
		t.Fatalf("期望进入排队合批: mode=%q err=%v", r2.mode, err)
	}

	// 3. 用户点击「立即插话」：优雅中止第一轮，且立刻带着补充消息续跑第二轮
	_ = run1
	if err := hub.SteerQueued(ctx, sess.ID); err != nil {
		t.Fatalf("SteerQueued 失败: %v", err)
	}
	_ = waitForTurn(t, r1)

	// 4. 立刻自动触发续跑，且 prompt 包含插话衔接说明和用户补充内容
	run2 := <-eng.started
	if !strings.Contains(run2.turn.prompt, "中途插话补充") || !strings.Contains(run2.turn.prompt, "先别动手机测试") {
		t.Fatalf("续跑 prompt 缺少立即插话上下文:\n%s", run2.turn.prompt)
	}
	run2.result <- cliResult{threadID: "th-steer", parts: []HubPart{{Type: "text", Text: "收到，不碰手机，继续完成代码"}}}

	for i := 0; i < 60; i++ {
		msgs, _ := hub.GetMessages(ctx, sess.ID)
		if len(msgs) == 3 && msgs[2].Role == "assistant" && extractMessagePlainText(msgs[2]) != "" {
			// 验证没有红字 error 卡片，且顺序严格为 [u1, u2(补充), a2(续跑)]
			if msgs[0].Role != "user" || msgs[1].ID != r2.userMessageID || msgs[2].Role != "assistant" {
				t.Fatalf("立即插话后消息顺序异常: %+v", msgs)
			}
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("等待立即插话续跑完成超时")
}
