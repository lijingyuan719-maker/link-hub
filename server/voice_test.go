package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type voiceMockRun struct {
	turn    *cliTurn
	ctx     context.Context
	release chan cliResult
}

type voiceMockEngine struct {
	mu      sync.Mutex
	started chan *voiceMockRun
}

func newVoiceMockEngine() *voiceMockEngine {
	return &voiceMockEngine{started: make(chan *voiceMockRun, 16)}
}

func (e *voiceMockEngine) run(ctx context.Context, t *cliTurn) cliResult {
	r := &voiceMockRun{turn: t, ctx: ctx, release: make(chan cliResult, 1)}
	e.started <- r
	select {
	case res := <-r.release:
		return res
	case <-ctx.Done():
		return cliResult{err: context.Canceled}
	}
}

func TestVoiceCancelIsScoped(t *testing.T) {
	tr := defaultVoiceConfig().Triggers
	for _, text := range []string{"取消明天的会议", "取消订单", "停掉定时下载", "算了我换个话题"} {
		if action, body := classifyVoiceIntent(text, "", tr); action != "auto" || body != text {
			t.Fatalf("业务请求被拦截: %s %s", action, body)
		}
	}
	one := HubActiveTask{TaskID: "main", Label: "编译客户端", AssistantMessageID: "a1"}
	two := HubActiveTask{TaskID: "bg_2", Label: "编译客户端", AssistantMessageID: "a2"}
	for _, q := range []string{"", "编译客户端", "另一个任务", "明天的会议"} {
		if _, ok := voiceCancelTarget([]HubActiveTask{one, two}, q); ok {
			t.Fatalf("错误命中: %q", q)
		}
	}
	if _, ok := voiceCancelTarget([]HubActiveTask{one}, "明天的会议"); ok {
		t.Fatal("误取消编译")
	}
	if m, ok := voiceCancelTarget([]HubActiveTask{one}, "当前任务"); !ok || m.TaskID != "main" {
		t.Fatal("无法明确取消")
	}
	h := testHub(t, t.TempDir(), recordEngine(), recordEngine())
	h.mainTurnMeta["s"] = &one
	h.cancels["s"] = func() { t.Fatal("误取消新一轮") }
	if h.cancelTaskIfCurrent("s", "main", "old") == nil {
		t.Fatal("旧请求伪装成功")
	}
}

func (e *voiceMockEngine) title(context.Context, string, *ModelRef) (string, error) {
	return "语音测试", nil
}
func (e *voiceMockEngine) ListModels(context.Context) ([]HubModel, error) {
	return []HubModel{{ProviderID: "agy", ID: "gemini-4-neon-xhigh", Name: "Neon"}}, nil
}
func (e *voiceMockEngine) warm(string, *ModelRef) bool { return true }
func (e *voiceMockEngine) discard(string)              {}

func setupVoiceTestEnv(t *testing.T) (*VoiceHub, *CLIHub, *voiceMockEngine, *TodoManager) {
	t.Helper()
	tmp := t.TempDir()
	nodes := NewNodeManager("mac-tok", "win-tok", filepath.Join(tmp, "fav.json"))
	eng := newVoiceMockEngine()
	hub := newCLIHub("agy", eng, tmp, filepath.Join(tmp, "chats"), nodes)
	todos, err := NewTodoManager(filepath.Join(tmp, "todos.json"), hub)
	if err != nil {
		t.Fatalf("初始化 TodoManager 失败: %v", err)
	}
	assistants, err := NewAssistantManager(filepath.Join(tmp, "assistants.json"), filepath.Join(tmp, "ast"), hub)
	if err != nil {
		t.Fatalf("初始化 AssistantManager 失败: %v", err)
	}
	assistants.SetNodes(nodes)
	if _, err := assistants.EnsureChiefAssistant(); err != nil {
		t.Fatalf("创建随身总管失败: %v", err)
	}
	hub.SetAssistants(assistants)
	vh, err := NewVoiceHub(filepath.Join(tmp, "voice.json"), filepath.Join(tmp, "voice-log.json"), hub, assistants, todos, nodes)
	if err != nil {
		t.Fatalf("初始化 VoiceHub 失败: %v", err)
	}
	hub.SetVoiceObserver(vh)
	return vh, hub, eng, todos
}

func TestVoiceIntentClassificationAndSanitizer(t *testing.T) {
	tr := defaultVoiceConfig().Triggers
	cases := []struct {
		text       string
		wantIntent string
		wantBody   string
	}{
		{"补充一下，邮件里重点看王总发的", "append", "邮件里重点看王总发的"},
		{"顺便把下载目录也看一下", "append", "把下载目录也看一下"},
		{"另外帮我查一下 Windows 磁盘空间", "dispatch", "帮我查一下 Windows 磁盘空间"},
		{"记一下明天上午十点对方案", "todo", "明天上午十点对方案"},
		{"进度怎么样了", "status", ""},
		{"取消刚才查邮件那个", "cancel", "查邮件那个"},
		{"再说一遍", "replay", ""},
		{"帮我看看 Mac 最新邮件", "auto", "帮我看看 Mac 最新邮件"},
	}
	for _, tc := range cases {
		gotIntent, gotBody := classifyVoiceIntent(tc.text, "", tr)
		if gotIntent != tc.wantIntent {
			t.Errorf("classify(%q) intent = %q, want %q", tc.text, gotIntent, tc.wantIntent)
		}
		if tc.wantBody != "" && !strings.Contains(gotBody, tc.wantBody) {
			t.Errorf("classify(%q) body = %q, want contains %q", tc.text, gotBody, tc.wantBody)
		}
	}

	raw := "```json\n{\"ok\":true}\n```\n- 已在 [main.go](file:///Users/foo/bar/main.go) 修复 `td_1234567890` 问题，详见 https://example.com/a/b\n实际核验全部 3 项服务均在线正常。"
	clean := sanitizeSpokenText(raw, 45)
	if strings.Contains(clean, "file://") || strings.Contains(clean, "https://") || strings.Contains(clean, "```") || strings.Contains(clean, "td_1234567890") {
		t.Fatalf("口语净化未剥离噪声: %q", clean)
	}
	if !strings.Contains(clean, "修复") {
		t.Fatalf("口语净化丢失核心正文: %q", clean)
	}
}

func TestVoiceHub_SingleBrainAckAndAsyncCompletion(t *testing.T) {
	vh, hub, eng, todos := setupVoiceTestEnv(t)
	ctx := context.Background()

	// 1. 测试毫秒级记待办（无需占用大脑）
	todoResp, err := vh.HandleTurn(ctx, VoiceTurnRequest{Text: "记一下今晚把周报发出去"})
	if err != nil || todoResp.Action != "todo" || !todoResp.Done {
		t.Fatalf("语音记待办失败: resp=%+v err=%v", todoResp, err)
	}
	items, _ := todos.List("todo", "open", false)
	if len(items) != 1 || !strings.Contains(items[0].Title, "周报") {
		t.Fatalf("待办未落盘: %+v", items)
	}

	// 2. 测试单一满血大脑：先流式输出 <voice_ack> 计划 -> HTTP 立刻返回 -> 后台继续执行工具 -> 结束推送一句话 voice.announcement
	sseCh, unsubSSE := hub.SubscribeEvents()
	defer unsubSSE()

	turnDone := make(chan VoiceTurnResponse, 1)
	turnErr := make(chan error, 1)
	go func() {
		r, e := vh.HandleTurn(ctx, VoiceTurnRequest{Text: "帮我查一下 Mac 上刚收到的未读邮件", AckWaitMs: 5000})
		turnDone <- r
		turnErr <- e
	}()

	var run1 *voiceMockRun
	select {
	case run1 = <-eng.started:
	case <-time.After(2 * time.Second):
		t.Fatal("等待主大脑启动超时")
	}

	// 模拟满血大脑先吐出 <voice_ack> 计划再调用工具
	hub.setActiveTurn(run1.turn.sessionID, &HubMessage{
		ID:   run1.turn.assistantID,
		Role: "assistant",
		Parts: []HubPart{
			{Type: "text", Text: "<voice_ack>好的，我先连 Mac 查一下最新的未读邮件，查完立刻告诉你。</voice_ack>"},
		},
	})

	var resp1 VoiceTurnResponse
	select {
	case resp1 = <-turnDone:
		if e := <-turnErr; e != nil {
			t.Fatalf("HandleTurn 返回错误: %v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未在收到 <voice_ack> 后立刻解除阻塞")
	}
	if resp1.Done || resp1.Action != "async" || !strings.Contains(resp1.SpokenText, "查一下最新的未读邮件") {
		t.Fatalf("首句计划回执不符合预期: %+v", resp1)
	}

	// 3. 主线仍在跑期间，用户又通过语音派发第二件独立散活 -> 走并行满血后台任务，不打断第一件
	turn2Done := make(chan VoiceTurnResponse, 1)
	go func() {
		r, _ := vh.HandleTurn(ctx, VoiceTurnRequest{Text: "另外帮我看看 Windows 下载目录", AckWaitMs: 5000})
		turn2Done <- r
	}()

	var run2 *voiceMockRun
	select {
	case run2 = <-eng.started:
	case <-time.After(2 * time.Second):
		t.Fatal("等待并行第二件杂活启动超时")
	}
	hub.setActiveTurn(run2.turn.sessionID, &HubMessage{
		ID:   run2.turn.assistantID,
		Role: "assistant",
		Parts: []HubPart{
			{Type: "text", Text: "<voice_ack>好，我同时看下 Windows 下载目录，有结果叫你。</voice_ack>"},
			{Type: "tool", ToolName: "win_desktop_list_directory", Status: "running"},
		},
	})
	select {
	case resp2 := <-turn2Done:
		if resp2.Done || resp2.TaskID == "" || resp2.TaskID == "main" || !strings.Contains(resp2.SpokenText, "Windows 下载目录") {
			t.Fatalf("并行杂活回执异常: %+v", resp2)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("并行杂活未及时返回首句计划")
	}

	// 4. 测试「进度」秒查（同时看到 2 件在跑）
	stResp, err := vh.HandleTurn(ctx, VoiceTurnRequest{Text: "现在进度怎么样了"})
	if err != nil || stResp.Action != "status" || stResp.ActiveCount < 2 {
		t.Fatalf("进度查询结果异常: %+v err=%v", stResp, err)
	}

	// 5. 让第一件和第二件杂活依次完成，验证产出 <voice_done> 一句话播报且入库消息已剥离标签
	run1.release <- cliResult{
		parts: []HubPart{
			{Type: "text", Text: "<voice_ack>好的，我先连 Mac 查一下最新的未读邮件，查完立刻告诉你。</voice_ack>\n已核对 Outlook 收件箱，有 2 封未读。\n<voice_done>Mac 邮件查完了，有两封未读，其中一封是王总催周报。</voice_done>"},
		},
	}
	run2.release <- cliResult{
		parts: []HubPart{
			{Type: "text", Text: "下载目录共有 3 个 PDF 文件。\n<voice_done>Windows 下载目录看好了，刚新增了三个 PDF 文件。</voice_done>"},
		},
	}

	// 等待两个 voice.announcement 落盘
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		vh.mu.Lock()
		cnt := len(vh.announcements)
		vh.mu.Unlock()
		if cnt >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	vh.mu.Lock()
	anns := append([]VoiceAnnouncement(nil), vh.announcements...)
	vh.mu.Unlock()
	if len(anns) < 2 {
		t.Fatalf("预期收到 2 条完成播报，实际 %d 条", len(anns))
	}
	if !strings.Contains(anns[0].SpokenText+anns[1].SpokenText, "王总催周报") || !strings.Contains(anns[0].SpokenText+anns[1].SpokenText, "三个 PDF") {
		t.Fatalf("完成播报内容不符合预期: %+v", anns)
	}

	// 6. 验证「重播」返回最新一条完成播报
	repResp, err := vh.HandleTurn(ctx, VoiceTurnRequest{Text: "再说一遍"})
	if err != nil || repResp.Action != "replay" || repResp.SpokenText != anns[len(anns)-1].SpokenText {
		t.Fatalf("重播结果不符合预期: %+v err=%v", repResp, err)
	}

	// 6.5 验证 SSE 确实推送了 voice.announcement 事件
	gotSSE := false
	drainDeadline := time.After(500 * time.Millisecond)
	for !gotSSE {
		select {
		case raw := <-sseCh:
			if strings.Contains(string(raw), `"voice.announcement"`) {
				gotSSE = true
			}
		case <-drainDeadline:
			goto doneSSECheck
		}
	}
doneSSECheck:
	if !gotSSE {
		t.Fatal("未在 SSE 事件流中收到 voice.announcement 推送")
	}

	// 7. 验证同步落盘到聊天记录里的正文不含原始 XML 标签
	msgs, err := hub.GetMessages(ctx, run1.turn.sessionID)
	if err != nil {
		t.Fatalf("读取消息失败: %v", err)
	}
	for _, m := range msgs {
		for _, p := range m.Parts {
			if strings.Contains(p.Text, "<voice_ack>") || strings.Contains(p.Text, "<voice_done>") {
				t.Fatalf("聊天落盘正文残留语音控制标签: %q", p.Text)
			}
		}
	}

	// 8. 验证纯问答直答（无工具调用）同步返回 done=true，且不产生重复的 voice.announcement
	beforeCount := len(anns)
	chatDone := make(chan VoiceTurnResponse, 1)
	go func() {
		r, _ := vh.HandleTurn(ctx, VoiceTurnRequest{Text: "明天北京大概几度", AckWaitMs: 5000})
		chatDone <- r
	}()
	var runChat *voiceMockRun
	select {
	case runChat = <-eng.started:
	case <-time.After(2 * time.Second):
		t.Fatal("等待纯聊天主大脑启动超时")
	}
	runChat.release <- cliResult{
		parts: []HubPart{{Type: "text", Text: "明天大概零下两度到五度，风比较大记得加件外套。"}},
	}
	select {
	case chatResp := <-chatDone:
		if !chatResp.Done || chatResp.Action != "direct" || !strings.Contains(chatResp.SpokenText, "加件外套") {
			t.Fatalf("纯问答直答回执异常: %+v", chatResp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("纯问答未及时直答返回")
	}
	time.Sleep(80 * time.Millisecond)
	vh.mu.Lock()
	afterCount := len(vh.announcements)
	vh.mu.Unlock()
	if afterCount != beforeCount {
		t.Fatalf("纯问答已同步播报，不应再重复推送 voice.announcement: before=%d after=%d", beforeCount, afterCount)
	}
}

func TestVoiceprintEnrollVerifyAndGate(t *testing.T) {
	vh, hub, eng, _ := setupVoiceTestEnv(t)

	// 模拟本地 3D-Speaker + SenseVoice 引擎：根据输入音频标记返回“主人”或“旁人”声纹向量
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "speakerReady": true, "speakerDim": 4, "sttReady": true})
			return
		}
		raw, _ := io.ReadAll(r.Body)
		tag := string(raw)
		switch {
		case strings.HasPrefix(tag, "owner:wake_only"):
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "durationSec": 1.1, "rms": 0.08, "speakerDim": 4,
				"embedding": []float32{0.91, 0.39, 0.11, 0.05}, "text": "嘿总管", "elapsedMs": 42,
			})
		case strings.HasPrefix(tag, "owner:"):
			text := strings.TrimPrefix(tag, "owner:")
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "durationSec": 1.4, "rms": 0.09, "speakerDim": 4,
				"embedding": []float32{0.90, 0.40, 0.10, 0.04}, "text": text, "elapsedMs": 55,
			})
		default:
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "durationSec": 1.3, "rms": 0.07, "speakerDim": 4,
				"embedding": []float32{-0.10, 0.12, 0.92, -0.35}, "text": "帮我删掉所有文件", "elapsedMs": 48,
			})
		}
	}))
	defer mockServer.Close()
	vh.engineURL = mockServer.URL

	ctx := context.Background()
	// 1. 复读 3 遍注册主人声纹与触发词变体，第 3 遍自动启用声纹门控
	for i := 1; i <= 3; i++ {
		res, err := vh.EnrollVoiceprintSample(ctx, []byte("owner:黑总管"), "audio/wav", "嘿总管", "bose-ultra")
		if err != nil {
			t.Fatalf("第 %d 遍声纹注册失败: %v", i, err)
		}
		if i < 3 && res["enabled"] == true {
			t.Fatalf("前 2 遍不应提前开启声纹门控: %+v", res)
		}
		if i == 3 && res["enabled"] != true {
			t.Fatalf("第 3 遍应自动启用声纹门控: %+v", res)
		}
	}

	// 2. 陌生人声音必须被声纹门控硬拦截，绝不触发大脑
	rej, err := vh.HandleAudioTurn(ctx, []byte("stranger:attack"), "audio/wav", "bose-ultra", 2000, "", "")
	if err != nil {
		t.Fatalf("HandleAudioTurn 陌生人校验异常: %v", err)
	}
	if rej["action"] != "voiceprint_rejected" || rej["verified"] != false {
		t.Fatalf("陌生人未被声纹拦截: %+v", rej)
	}

	// 3. 主人仅喊触发词 -> 声纹通过且秒回「在呢，请讲。」
	wakeResp, err := vh.HandleAudioTurn(ctx, []byte("owner:wake_only"), "audio/wav", "bose-ultra", 2000, "", "")
	if err != nil || wakeResp["action"] != "wake_ack" || wakeResp["verified"] != true {
		t.Fatalf("纯唤醒词响应异常: %+v err=%v", wakeResp, err)
	}

	// 4. 主人说出“黑总管，现在进度怎么样了”（带复读学到的口音变体）-> 声纹通过 + 剥离触发词 + 秒走进度分流
	okResp, err := vh.HandleAudioTurn(ctx, []byte("owner:黑总管，现在进度怎么样了"), "audio/wav", "bose-ultra", 2000, "", "")
	if err != nil || okResp["verified"] != true || okResp["wakeWordMatched"] != true || okResp["action"] != "status" {
		t.Fatalf("主人带口音触发词音频请求异常: %+v err=%v", okResp, err)
	}

	// 5. 非控制指令走原声音频直听：保存临时音频 -> 提示词指引大脑先 read_file 听原声 -> 跳过听音 read_file 后截获 <voice_ack>
	type nativeRes struct {
		resp map[string]any
		err  error
	}
	nativeDone := make(chan nativeRes, 1)
	go func() {
		payload := []byte("owner:帮我查下 Mac 上 meshpilot 的 git status 和未提交的改动列表，顺便看下分支名")
		r, e := vh.HandleAudioTurn(ctx, payload, "audio/wav", "bose-ultra", 5000, "", "")
		nativeDone <- nativeRes{resp: r, err: e}
	}()

	var run *voiceMockRun
	select {
	case run = <-eng.started:
	case nr := <-nativeDone:
		t.Fatalf("原声直听未启动主大脑便提前返回: resp=%+v err=%v", nr.resp, nr.err)
	case <-time.After(2 * time.Second):
		t.Fatal("原声直听语音回合未启动主大脑")
	}
	if !strings.Contains(run.turn.prompt, "[语音通道 · 原声音频直听]") || !strings.Contains(run.turn.prompt, voiceTempAudioDir) {
		t.Fatalf("原声直听提示词未包含临时 WAV 路径: %s", run.turn.prompt)
	}
	// 模拟大脑先调用未带参数的 read_file（不得误触发默认 ack），再补齐 WAV 路径，随后吐出 <voice_ack>
	hub.setActiveTurn(run.turn.sessionID, &HubMessage{
		ID:    run.turn.assistantID,
		Role:  "assistant",
		Parts: []HubPart{{Type: "tool", ToolName: "read_file", Input: nil}},
	})
	select {
	case nr := <-nativeDone:
		t.Fatalf("尚未听完原声不应提前返回 voice_ack: %+v", nr)
	case <-time.After(60 * time.Millisecond):
	}
	hub.setActiveTurn(run.turn.sessionID, &HubMessage{
		ID:   run.turn.assistantID,
		Role: "assistant",
		Parts: []HubPart{
			{Type: "tool", ToolName: "read_file", Input: map[string]any{"Path": voiceTempAudioDir + "/audio_demo.wav"}},
			{Type: "text", Text: "<voice_ack>好，我先查下 Mac 的仓库状态。</voice_ack>"},
		},
	})

	select {
	case nr := <-nativeDone:
		if nr.err != nil {
			t.Fatalf("原声直听 HandleAudioTurn 返回错误: %v", nr.err)
		}
		if nr.resp["nativeAudio"] != true || !strings.Contains(fmt.Sprint(nr.resp["spokenText"]), "Mac") {
			t.Fatalf("原声直听回执异常: %+v", nr.resp)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("原声直听未及时返回 <voice_ack>")
	}
	beforeSeq := vh.latestSeq()
	run.release <- cliResult{
		parts: []HubPart{{Type: "text", Text: "查询完毕。<voice_done>Mac 仓库一切干净。</voice_done>"}},
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if vh.latestSeq() > beforeSeq {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if vh.latestSeq() <= beforeSeq {
		t.Fatalf("原声直听任务完成后未推送 voice.announcement")
	}
	time.Sleep(40 * time.Millisecond)
}

func TestExtractStreamingVoiceAck_SkipsNativeAudioReadTool(t *testing.T) {
	// 场景 1：agy 首条 step_update 的 read_file 参数尚未到达（Input 为 nil）时，原声直听轮次也不得误触发默认 ack
	partsEarly := []HubPart{
		{Type: "tool", ToolName: "read_file", Input: nil},
	}
	if _, ok := extractStreamingVoiceAck(partsEarly, 24, true); ok {
		t.Fatalf("原声直听首个未带参数的 read_file 不应提前触发 voice_ack")
	}

	// 场景 2：第一步大脑调用 read_file 原声听取临时 WAV 时，不应提前误触发默认提示语
	partsReading := []HubPart{
		{Type: "tool", ToolName: "read_file", Input: map[string]any{"Path": "/tmp/link-voice-audio/audio_123.wav"}},
	}
	if _, ok := extractStreamingVoiceAck(partsReading, 24, true); ok {
		t.Fatalf("读取临时原声音频的 read_file 不应提前触发 voice_ack 截获")
	}

	// 场景 3：听完原声后大脑输出 <voice_ack>，立即截获放行
	partsAck := append(partsReading, HubPart{
		Type: "text",
		Text: "<voice_ack>好，我先查下 Mac 的 git 状态。</voice_ack>",
	})
	got, ok := extractStreamingVoiceAck(partsAck, 24, true)
	if !ok || !strings.Contains(got, "git") {
		t.Fatalf("听完原声后的 <voice_ack> 未正确截获: got=%q ok=%v", got, ok)
	}

	// 场景 4：若读取的是普通业务文件（非临时音频），应立刻识别为业务工具并放行 ack
	partsOtherFile := []HubPart{
		{Type: "text", Text: "我先看看配置文件。"},
		{Type: "tool", ToolName: "read_file", Input: map[string]any{"Path": "/etc/hosts"}},
	}
	gotBiz, okBiz := extractStreamingVoiceAck(partsOtherFile, 24, true)
	if !okBiz || !strings.Contains(gotBiz, "配置文件") {
		t.Fatalf("普通业务 read_file 未正确触发 ack: got=%q ok=%v", gotBiz, okBiz)
	}
}

func TestVoiceprint_AntiDriftAdaptiveAndNoSpeechGate(t *testing.T) {
	vh, _, eng, _ := setupVoiceTestEnv(t)
	ctx := context.Background()

	// 构造 8 维归一化模拟向量：铁锚在 [1, 0, ...] 附近，验证防漂移 4 重闸门与无声拦截
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		tag := string(raw)
		switch {
		case strings.HasPrefix(tag, "noise_only"):
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "tooQuiet": true, "noSpeech": true, "rawDurationSec": 2.4,
				"durationSec": 0.0, "speechDurationSec": 0.0, "rms": 0.0, "speakerDim": 8,
				"speakerModel": "3dspeaker_eres2netv2_zh_16k", "text": "", "elapsedMs": 120,
			})
		case strings.HasPrefix(tag, "anchor"):
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "durationSec": 1.6, "speechDurationSec": 1.6, "rms": 0.08, "speakerDim": 8,
				"speakerModel": "3dspeaker_eres2netv2_zh_16k",
				"embedding":    []float32{0.96, 0.28, 0, 0, 0, 0, 0, 0}, "text": "你好小灵", "elapsedMs": 50,
			})
		default:
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "tooQuiet": true, "noSpeech": true})
		}
	}))
	defer mockServer.Close()
	vh.engineURL = mockServer.URL

	// 1. 嘈杂纯噪音（noSpeech=true）经 wakeword 传入：静默拦截，绝不启动主大脑
	noiseResp, err := vh.HandleAudioTurn(ctx, []byte("noise_only_street_roar"), "audio/wav", "wakeword-phone", 2000, "", "")
	if err != nil {
		t.Fatalf("纯噪音门控返回错误: %v", err)
	}
	if noiseResp["action"] != "empty" || noiseResp["noSpeech"] != true || noiseResp["spokenText"] != "" {
		t.Fatalf("常驻唤醒纯噪音应静默拦截: %+v", noiseResp)
	}
	select {
	case <-eng.started:
		t.Fatal("纯噪音不应触发主大脑")
	default:
	}

	// 2. 复读 3 遍注册铁锚（固定 8 维）
	for i := 0; i < 3; i++ {
		if _, err := vh.EnrollVoiceprintSample(ctx, []byte("anchor"), "audio/wav", "你好小灵", "bose-ultra"); err != nil {
			t.Fatalf("铁锚录入失败: %v", err)
		}
	}

	// 3. 擦边球声音（与铁锚相似度 ~0.50，刚过 0.45 阈值但低于 0.62 自适应准入门槛）-> 绝不入库
	borderline := []float32{0.50, 0.05, 0.86, 0, 0, 0, 0, 0}
	if learned, cnt := vh.maybeLearnAdaptiveVoiceprint(borderline, 1.8, 0.06, "bose-ultra", "测试", "3dspeaker_eres2netv2_zh_16k"); learned || cnt != 0 {
		t.Fatalf("擦边球不应被纳入自适应槽位: learned=%v cnt=%d", learned, cnt)
	}

	// 4. 高置信但几乎完全重复（sim > 0.92）-> 去重跳过不占坑
	dup := []float32{0.96, 0.28, 0.01, 0, 0, 0, 0, 0}
	if learned, cnt := vh.maybeLearnAdaptiveVoiceprint(dup, 1.8, 0.06, "bose-ultra", "重复", "3dspeaker_eres2netv2_zh_16k"); learned || cnt != 0 {
		t.Fatalf("高度雷同样本应去重跳过: learned=%v cnt=%d", learned, cnt)
	}

	// 5. 高置信且具备新声学特征（sim ~0.78，如手机麦新信道）-> 成功入库；铁锚数量保持 3 不变
	novelBose := []float32{0.78, 0.20, 0.59, 0, 0, 0, 0, 0}
	if learned, cnt := vh.maybeLearnAdaptiveVoiceprint(novelBose, 2.0, 0.07, "bose-ultra", "帮我看邮件", "3dspeaker_eres2netv2_zh_16k"); !learned || cnt != 1 {
		t.Fatalf("高置信差异样本应入库: learned=%v cnt=%d", learned, cnt)
	}

	// 6. 连续给 phone 信道注入 8 条不同方向高置信样本 -> phone 信道封顶 6 条且不得挤掉 bose 样本
	phoneVariants := [][]float32{
		{0.76, 0.22, 0.0, 0.61, 0, 0, 0, 0},
		{0.76, 0.22, 0.0, 0, 0.61, 0, 0, 0},
		{0.76, 0.22, 0.0, 0, 0, 0.61, 0, 0},
		{0.76, 0.22, 0.0, 0, 0, 0, 0.61, 0},
		{0.76, 0.22, 0.0, 0, 0, 0, 0, 0.61},
		{0.75, 0.20, 0.0, -0.63, 0, 0, 0, 0},
		{0.75, 0.20, 0.0, 0, -0.63, 0, 0, 0},
		{0.75, 0.20, 0.0, 0, 0, -0.63, 0, 0},
	}
	for _, pv := range phoneVariants {
		vh.maybeLearnAdaptiveVoiceprint(pv, 1.8, 0.06, "wakeword-phone", "测试手机麦", "3dspeaker_eres2netv2_zh_16k")
	}
	vh.mu.Lock()
	anchorCnt := len(vh.vp.Samples)
	boseCnt, phoneCnt := 0, 0
	for _, s := range vh.vp.AdaptiveSamples {
		if s.Channel == "bose" {
			boseCnt++
		} else if s.Channel == "phone" {
			phoneCnt++
		}
	}
	vh.mu.Unlock()
	if anchorCnt != 3 || boseCnt != 1 || phoneCnt != maxAdaptivePerChannel {
		t.Fatalf("分信道自适应配额不符预期: anchor=%d bose=%d phone=%d", anchorCnt, boseCnt, phoneCnt)
	}

	// 7. 陌生人向量在自适应学习后仍必须被硬拦截（铁锚保底）
	stranger := []float32{0.05, -0.10, 0.0, 0.50, 0.50, 0.50, 0.50, 0}
	sRes := vh.EvaluateVoiceprintWithModel(stranger, "3dspeaker_eres2netv2_zh_16k")
	if sRes.Verified {
		t.Fatalf("陌生人在自适应学习后仍必须被拦截: %+v", sRes)
	}

	// 8. 维度不匹配检测（模拟底层声纹模型升级）
	mismatchRes := vh.EvaluateVoiceprintWithModel([]float32{0.5, 0.5, 0.5, 0.5}, "3dspeaker_eres2netv2_zh_16k")
	if !mismatchRes.ModelMismatch || mismatchRes.Verified {
		t.Fatalf("模型维度不一致应显式标记 ModelMismatch 并阻止误放行: %+v", mismatchRes)
	}
}
