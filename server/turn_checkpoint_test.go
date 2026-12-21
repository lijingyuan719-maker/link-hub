package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRestartRecordsProgressWithoutReplay(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	eng := newKeyedEngine()
	h := testHub(t, root, eng, eng)
	s, err := h.CreateSession(ctx, "中断", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	r, err := h.startTurn(ctx, s.ID, turnRequest{text: "只执行一次"})
	if err != nil {
		t.Fatal(err)
	}
	run := <-eng.started
	defer func() { _ = h.Interrupt(ctx, s.ID); _ = waitForTurn(t, r) }()
	h.setTurnLiveState(s.ID, run.turn.assistantID, &HubLiveState{Title: "核对", Detail: "正在回读", SubagentSteps: 8}, false)
	for i := 0; i < 2; i++ {
		q, err := h.startTurn(ctx, s.ID, turnRequest{text: "补充", dispatchMode: "queue"})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err = h.CancelQueuedPrompt(s.ID, q.queueID); err != nil {
				t.Fatal(err)
			}
		}
	}
	h.setTurnLiveState(s.ID, run.turn.assistantID, &HubLiveState{Title: "交付", Detail: "最后确认", SubagentSteps: 9}, false)
	for i := 0; i < 2; i++ {
		cold := newKeyedEngine()
		h2 := testHub(t, root, cold, cold)
		rec := h2.sessions[s.ID]
		if rec == nil || rec.Busy || len(rec.ActiveTasks) != 0 || len(rec.QueuedItems) != 0 || len(cold.started) > 0 {
			t.Fatal("不应自动重放或残留忙碌状态")
		}
		msgs, err := h2.GetMessages(ctx, s.ID)
		if err != nil {
			t.Fatalf("按需读取重启后会话消息失败: %v", err)
		}
		count := 0
		for _, m := range msgs {
			if m.Role == "error" {
				count++
				if !strings.Contains(m.Text, "第 9 步") || !strings.Contains(m.Text, "有 1 条补充") {
					t.Fatalf("中断提示不对: %s", m.Text)
				}
			}
		}
		if count != 1 {
			t.Fatalf("中断记录条数 %d", count)
		}
	}
}

func TestDigestWindowRetainsNewResults(t *testing.T) {
	var r cliSessionRecord
	for range maxPendingParallelDigests {
		r.addDigest("已送出")
	}
	cursor := r.digestSerial
	r.addDigest("中途完成")
	r.addDigest("中途失败")
	r.consumeDigests(cursor)
	if strings.Join(r.PendingParallelDigest, ",") != "中途完成,中途失败" {
		t.Fatalf("误删新结果: %v", r.PendingParallelDigest)
	}
	r.consumeDigests(r.digestSerial)
	if len(r.PendingParallelDigest) != 0 {
		t.Fatal("已消费摘要重复出现")
	}
}

func TestVoiceTimeoutStillAnnounces(t *testing.T) {
	v, _, _, _ := setupVoiceTestEnv(t)
	w, _, bind := v.voiceBinding("ast", "sess", "超时", "", "", "")
	bind(HubActiveTask{TaskID: "main", AssistantMessageID: "late"})
	defer v.removeWaiter(w)
	if _, timeout := v.awaitAckOrDone(context.Background(), w, 0); !timeout {
		t.Fatal("应当超时")
	}
	v.OnVoiceTurnFinished("sess", "ast", "main", "超时", "late", "", "完成确认", nil, false)
	if len(w.ch) != 0 || len(v.announcements) != 1 {
		t.Fatal("超时后回报被未移除的等待者误取")
	}
}

func TestVoiceAckOutOfOrder(t *testing.T) {
	v, _, _, _ := setupVoiceTestEnv(t)
	a, _, bindA := v.voiceBinding("ast", "sess", "甲", "", "", "")
	b, _, bindB := v.voiceBinding("ast", "sess", "乙", "", "", "")
	bindA(HubActiveTask{TaskID: "main", AssistantMessageID: "a"})
	bindB(HubActiveTask{TaskID: "bg", AssistantMessageID: "b"})
	defer v.removeWaiter(a)
	defer v.removeWaiter(b)
	v.OnVoiceTurnFinished("sess", "ast", "bg", "乙", "b", "", "乙完成", nil, false)
	if len(a.ch) != 0 || len(b.ch) != 1 || !strings.Contains((<-b.ch).spokenText, "乙") {
		t.Fatal("乙串入甲")
	}
	v.OnVoiceTurnFinished("sess", "ast", "main", "甲", "a", "", "甲完成", nil, false)
	if len(a.ch) != 1 || !strings.Contains((<-a.ch).spokenText, "甲") || len(v.trackedTurns) != 0 {
		t.Fatal("甲串台或记录未释放")
	}
}

func TestDispatchWhileListingHonorsSerialPolicy(t *testing.T) {
	root := t.TempDir()
	ctx := context.Background()
	eng := newKeyedEngine()
	h := testHub(t, root, eng, eng)
	mgr, err := NewAssistantManager(filepath.Join(root, "hub-assistants.json"), filepath.Join(root, "assistants"), h)
	if err != nil {
		t.Fatal(err)
	}
	h.SetAssistants(mgr)
	sess, _, err := mgr.OpenSession(ctx, "ast_link_dev")
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for range 40 {
			mgr.mu.Lock()
			_ = mgr.buildViewLocked(mgr.items["ast_link_dev"])
			mgr.mu.Unlock()
		}
	}()
	result := make(chan error, 1)
	go func() {
		_, done, err := h.DispatchBackgroundTask(ctx, sess.ID, "任务一", "检查一", "", "", nil)
		if err != nil {
			result <- err
			return
		}
		run := <-eng.started
		_, _, secondErr := h.DispatchBackgroundTask(ctx, sess.ID, "任务二", "检查二", "", "", nil)
		if secondErr == nil || !strings.Contains(secondErr.Error(), "1 个") {
			t.Error("串行助理错误接受第二个任务")
		}
		run.result <- cliResult{}
		result <- <-done
	}()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "没有返回交付内容") {
			t.Fatalf("后台空结果不应成功: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("助理列表和派发相互阻塞")
	}
	<-finished
}
