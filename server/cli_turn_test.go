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
