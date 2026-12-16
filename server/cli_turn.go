package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

const (
	maxGlobalParallelSubTurns  = 5
	maxPendingParallelDigests  = 8
	maxQueuedPromptsPerSession = 12
)

type turnRequest struct {
	text         string
	images       []PromptImage
	model        *ModelRef
	interrupt    bool
	background   bool
	dispatchMode string // "" | auto | parallel | queue | interrupt
}

type turnReceipt struct {
	userMessageID string
	mode          string // main | parallel | queued
	taskID        string
	queueID       string
	done          <-chan error
}

// 调度器按本轮回执等待终态，不靠易丢的界面事件或会话最后一条消息推断。
type turnStarter interface {
	startTurn(context.Context, string, turnRequest) (turnReceipt, error)
}

type cliTurn struct {
	hub                    *CLIHub
	sessionID, assistantID string
	workerKey              string
	ephemeral              bool
	taskID                 string
	taskLabel              string
	replyToID              string
	replyPreview           string
	userText               string
	threadID, prompt       string
	model                  *ModelRef
	images                 []PromptImage
}

type cliResult struct {
	threadID string
	parts    []HubPart
	err      error
}

func newShortTaskID(prefix string) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s_%d_%s", prefix, time.Now().UnixMilli()%1000000, hex.EncodeToString(b[:]))
}

func buildPromptPreview(text string, images []PromptImage, maxRunes int) string {
	s := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if s == "" && len(images) > 0 {
		s = fmt.Sprintf("[%d 个附件]", len(images))
	}
	return truncateRunes(s, maxRunes)
}

func formatDisplayText(text string, images []PromptImage) string {
	displayText := strings.TrimSpace(text)
	if len(images) > 0 {
		var attTags []string
		for _, img := range images {
			label := strings.TrimSpace(img.Name)
			if label == "" {
				label = filepath.Base(img.Path)
			}
			if img.Kind == "file" {
				attTags = append(attTags, fmt.Sprintf("[文件: %s]", label))
			} else {
				attTags = append(attTags, fmt.Sprintf("[图片: %s]", label))
			}
		}
		if displayText != "" {
			displayText += "\n" + strings.Join(attTags, " ")
		} else {
			displayText = strings.Join(attTags, " ")
		}
	}
	return displayText
}

func buildAttachmentPromptSection(text string, images []PromptImage, provider string) string {
	var promptBody strings.Builder
	var imgItems []PromptImage
	var fileItems []PromptImage
	for _, img := range images {
		if img.Kind == "file" {
			fileItems = append(fileItems, img)
		} else {
			imgItems = append(imgItems, img)
		}
	}
	if len(imgItems) > 0 && provider != "codex" {
		promptBody.WriteString("[用户随本条消息附带了以下临时图片（位于腾讯云本地临时目录，请直接调用 read_file 查看其图像内容，不要尝试从 Mac/Win 节点读取此路径）]:\n")
		for _, img := range imgItems {
			promptBody.WriteString(fmt.Sprintf("- %s: %s\n", img.Name, img.Path))
		}
		promptBody.WriteString("\n")
	}
	if len(fileItems) > 0 {
		promptBody.WriteString("[用户随本条消息附带了以下临时文件（位于腾讯云本地临时目录；文本/HTML/代码/JSON/CSV 等请直接调用云端本机文件工具 读取，Excel/PDF/Word/压缩包等可用云端 python3/openpyxl/zipfile 解析，不要尝试从 Mac/Win 节点读取此路径；本轮结束后会自动清理）]:\n")
		for _, f := range fileItems {
			promptBody.WriteString(fmt.Sprintf("- %s: %s\n", f.Name, f.Path))
		}
		promptBody.WriteString("\n")
	}
	promptBody.WriteString(text)
	if strings.TrimSpace(text) == "" && len(images) > 0 {
		switch {
		case len(imgItems) > 0 && len(fileItems) > 0:
			promptBody.WriteString("请查看并解析上面附带的图片与文件内容，结合上下文回答。")
		case len(fileItems) > 0:
			promptBody.WriteString("请查看并解析上面附带的文件内容，结合上下文回答。")
		default:
			promptBody.WriteString("请查看上面附带的图片并结合上下文回答。")
		}
	}
	return promptBody.String()
}

func (a *CLIHub) resolveModel(ref *ModelRef) (*ModelRef, cliEngine, error) {
	model := ModelRef{ProviderID: a.primary}
	if ref != nil {
		model.ID = ref.ID
		if ref.ProviderID != "" {
			model.ProviderID = ref.ProviderID
		}
	}
	e := a.engines[model.ProviderID]
	if e == nil {
		return nil, nil, fmt.Errorf("未启用引擎 %q，请选择已配置的模型", model.ProviderID)
	}
	return &model, e, nil
}

func (a *CLIHub) SendPrompt(ctx context.Context, id, text string, model *ModelRef) error {
	return a.SendPromptWithImages(ctx, id, text, nil, model)
}
func (a *CLIHub) SendPromptWithImages(ctx context.Context, id, text string, images []PromptImage, model *ModelRef) error {
	_, err := a.startTurn(ctx, id, turnRequest{text: text, model: model, images: images})
	return err
}

func (a *CLIHub) startTurn(ctx context.Context, id string, req turnRequest) (turnReceipt, error) {
	var receipt turnReceipt
	mode := strings.ToLower(strings.TrimSpace(req.dispatchMode))
	if mode == "interrupt" {
		req.interrupt = true
	}

	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return receipt, fmt.Errorf("会话不存在: %s", id)
	}
	if done := a.turnDone[id]; done != nil {
		if req.background {
			a.mu.Unlock()
			return receipt, errors.New("该会话正在执行，未打断原任务")
		}
		if !req.interrupt {
			if mode == "" {
				a.mu.Unlock()
				return receipt, errors.New("该会话正在执行，未打断原任务")
			}
			// 忙时非打断分发：根据助理并发策略与显式模式决定「立即并行子任务」或「进入顺序队列」
			policyMode := "queue"
			maxConc := 3
			if rec.AssistantID != "" && a.assistants != nil {
				policyMode, maxConc = a.assistants.DispatchPolicy(rec.AssistantID)
			}
			wantParallel := mode == "parallel" || (mode == "auto" && policyMode == "parallel")
			activeCount := len(a.activeTasksLocked(id))
			globalSub := a.totalActiveParallelLocked()
			if wantParallel && activeCount < maxConc && globalSub < maxGlobalParallelSubTurns {
				return a.startParallelSubTurnLocked(rec, req)
			}
			return a.enqueuePromptLocked(rec, req)
		}
		if cancel := a.cancels[id]; cancel != nil {
			cancel()
		}
		a.mu.Unlock()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			return receipt, errors.New("正在中止上一轮执行，请稍后再试")
		case <-ctx.Done():
			return receipt, ctx.Err()
		}
		a.mu.Lock()
		rec, ok = a.sessions[id]
		if !ok || a.turnDone[id] != nil {
			a.mu.Unlock()
			return receipt, errors.New("原会话已删除或有新任务，请刷新后重试")
		}
	}
	return a.startMainTurnLocked(rec, req)
}

func (a *CLIHub) startMainTurnLocked(rec *cliSessionRecord, req turnRequest) (turnReceipt, error) {
	var receipt turnReceipt
	id := rec.ID
	text, images := req.text, req.images

	ref := req.model
	if ref == nil || ref.ID == "" {
		ref = rec.Model
	}
	useModel, engine, err := a.resolveModel(ref)
	if err != nil {
		a.mu.Unlock()
		return receipt, err
	}
	provider := useModel.ProviderID
	thread := rec.Threads[provider]
	old := *rec
	if !req.background && req.model != nil && req.model.ID != "" {
		rec.Model = useModel
	}
	pendingFork := rec.PendingForkContext
	pendingDigests := append([]string(nil), rec.PendingParallelDigest...)
	var bridge string
	if pendingFork == "" && (thread.ID == "" || rec.LastEngine != provider) {
		bridge = handoff(rec.Messages, thread.Through)
	}
	displayText := formatDisplayText(text, images)
	preview := buildPromptPreview(text, images, 48)
	taskLabel := buildPromptPreview(text, images, 20)

	now := time.Now().UnixMilli()
	userMsg := HubMessage{
		ID:        newSessionID(),
		Role:      "user",
		CreatedAt: now,
		Model:     useModel,
		Text:      displayText,
	}
	assistantMsgID := newSessionID()
	doneCh := make(chan struct{})
	rec.Messages = append(rec.Messages, userMsg)
	rec.UpdatedAt = now
	if rec.Archived {
		rec.Archived = false
		rec.ArchivedAt = 0
	}
	// 用户主动在后台隐藏子会话里发送消息时，自动解除隐藏使其进入左侧会话列表，避免切走后找不到对话
	unhid := false
	if !req.background && rec.Hidden {
		rec.Hidden = false
		unhid = true
	}
	rec.Busy = true
	if rec.BusyStartedAt == 0 {
		rec.BusyStartedAt = now
	}
	nodeID := rec.NodeID
	projectDir := rec.ProjectDir
	boundAssistantID := rec.AssistantID

	hasLiveWorker := engine.warm(id, useModel)
	prevHeavyTurn := false
	for i := len(rec.Messages) - 2; i >= 0; i-- {
		if rec.Messages[i].Role == "assistant" {
			toolCnt := 0
			for _, pt := range rec.Messages[i].Parts {
				if pt.Type == "tool" {
					toolCnt++
				}
			}
			prevHeavyTurn = toolCnt >= 12
			break
		}
	}
	// 服务重启/进程冷恢复、或上一轮有大量工具调用（极易触发上下文压缩）时，主动全量重注项目规则与 Skill 索引
	forceFullRefresh := !hasLiveWorker || prevHeavyTurn || pendingFork != "" || bridge != "" || rec.LastEngine != provider
	prevInject := promptInjectState{
		agentKey:       rec.InjectedAgentKey,
		agentTurns:     rec.InjectedAgentTurns,
		skillsKey:      rec.InjectedSkillsKey,
		skillsTurns:    rec.InjectedSkillsTurns,
		assistantKey:   rec.InjectedAssistantKey,
		assistantTurns: rec.InjectedAssistantTurns,
	}

	if err := a.saveLocked(rec); err != nil {
		*rec = old
		a.mu.Unlock()
		return receipt, err
	}
	turnCtx, cancel := context.WithCancel(context.Background())
	a.cancels[id] = cancel
	a.turnDone[id] = doneCh
	a.mainTurnMeta[id] = &HubActiveTask{
		TaskID:             "main",
		AssistantMessageID: assistantMsgID,
		ReplyToID:          userMsg.ID,
		Label:              taskLabel,
		StartedAt:          now,
		Parallel:           false,
	}
	a.activeTurns[id] = &HubMessage{
		ID:           assistantMsgID,
		Role:         "assistant",
		CreatedAt:    now,
		Model:        useModel,
		Parts:        []HubPart{},
		ReplyToID:    userMsg.ID,
		ReplyPreview: preview,
		TaskLabel:    taskLabel,
	}
	msgCount := len(rec.Messages)
	activeTasks := a.activeTasksLocked(id)
	queuedItems := a.queuedItemsLocked(id)
	a.mu.Unlock()

	if unhid {
		a.publishSSE("session.list.changed", map[string]any{"sessionID": id, "action": "unhidden"})
	}

	// 立刻向所有已连接设备广播本条用户消息，保证跨端 0ms 同步呈现
	a.publishSSE("session.user.message", map[string]any{
		"sessionID":          id,
		"message":            userMsg,
		"assistantMessageID": assistantMsgID,
		"taskID":             "main",
		"taskLabel":          taskLabel,
		"replyToID":          userMsg.ID,
		"replyPreview":       preview,
		"parallel":           false,
		"busyStartedAt":      now,
		"messageCount":       msgCount,
		"activeTasks":        activeTasks,
		"queuedItems":        queuedItems,
	})

	resultCh := make(chan error, 1)
	t := &cliTurn{
		hub:          a,
		sessionID:    id,
		assistantID:  assistantMsgID,
		replyToID:    userMsg.ID,
		replyPreview: preview,
		taskLabel:    taskLabel,
		userText:     displayText,
		threadID:     thread.ID,
		model:        useModel,
		images:       images,
	}
	go func() {
		defer cancel()
		a.publishSSE("session.execution.started", map[string]any{
			"sessionID":          id,
			"busyStartedAt":      now,
			"assistantMessageID": assistantMsgID,
			"taskID":             "main",
			"activeTasks":        activeTasks,
		})
		prefix, nextInject := a.buildPromptPrefix(turnCtx, id, boundAssistantID, nodeID, projectDir, text, prevInject, forceFullRefresh)
		var promptBody strings.Builder
		if pendingFork != "" {
			promptBody.WriteString(pendingFork)
			promptBody.WriteString("\n\n")
		}
		if len(pendingDigests) > 0 && bridge == "" {
			promptBody.WriteString("[期间并行子任务已完成汇总（你在执行上一轮时，同一窗口里并行派发的子任务已经先完成并交付给了用户，以下是要点，供后续追问衔接，不要重复执行）]:\n")
			for _, d := range pendingDigests {
				promptBody.WriteString("- ")
				promptBody.WriteString(d)
				promptBody.WriteByte('\n')
			}
			promptBody.WriteByte('\n')
		}
		promptBody.WriteString(buildAttachmentPromptSection(text, images, provider))

		t.prompt = bridge + prefix + promptBody.String()
		var result cliResult
		if turnCtx.Err() == nil {
			result = engine.run(turnCtx, t)
		}
		if turnCtx.Err() != nil {
			result.err = context.Canceled
		}
		err := a.finishTurn(t, result, nextInject, len(pendingDigests))
		if err == nil && a.uploads != nil {
			var paths []string
			for _, img := range images {
				paths = append(paths, img.Path)
			}
			a.uploads.DeletePaths(paths)
		}
		resultCh <- err
		close(resultCh)
	}()
	return turnReceipt{
		userMessageID: userMsg.ID,
		mode:          "main",
		taskID:        "main",
		done:          resultCh,
	}, nil
}

// startParallelSubTurnLocked 在主会话正在执行时，拉起同一窗口下的并发子任务（独立临时 worker，不打断主线，完成后带引用回流同一时间线）。
// 调用方必须已持有 a.mu，本方法内部负责解锁。
func (a *CLIHub) startParallelSubTurnLocked(rec *cliSessionRecord, req turnRequest) (turnReceipt, error) {
	var receipt turnReceipt
	id := rec.ID
	text, images := req.text, req.images

	ref := req.model
	if ref == nil || ref.ID == "" {
		ref = rec.Model
	}
	useModel, engine, err := a.resolveModel(ref)
	if err != nil {
		a.mu.Unlock()
		return receipt, err
	}
	provider := useModel.ProviderID
	displayText := formatDisplayText(text, images)
	preview := buildPromptPreview(text, images, 48)
	taskLabel := buildPromptPreview(text, images, 20)
	taskID := newShortTaskID("sub")

	// 截取近期对话背景（最近 8 条已落盘消息）供并行子任务理解近期语境，避免与主线大日志互相污染
	recentStart := len(rec.Messages) - 8
	if recentStart < 0 {
		recentStart = 0
	}
	recentCopy := make([]HubMessage, len(rec.Messages)-recentStart)
	copy(recentCopy, rec.Messages[recentStart:])

	now := time.Now().UnixMilli()
	userMsg := HubMessage{
		ID:        newSessionID(),
		Role:      "user",
		CreatedAt: now,
		Model:     useModel,
		Text:      displayText,
		TaskID:    taskID,
		TaskLabel: taskLabel,
	}
	assistantMsgID := newSessionID()
	oldMsgs := rec.Messages
	oldUpdated := rec.UpdatedAt
	rec.Messages = append(rec.Messages, userMsg)
	rec.UpdatedAt = now
	rec.Busy = true
	if rec.BusyStartedAt == 0 {
		rec.BusyStartedAt = now
	}
	nodeID := rec.NodeID
	projectDir := rec.ProjectDir
	boundAssistantID := rec.AssistantID

	if err := a.saveLocked(rec); err != nil {
		rec.Messages = oldMsgs
		rec.UpdatedAt = oldUpdated
		a.mu.Unlock()
		return receipt, err
	}

	subCtx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	meta := HubActiveTask{
		TaskID:             taskID,
		AssistantMessageID: assistantMsgID,
		ReplyToID:          userMsg.ID,
		Label:              taskLabel,
		StartedAt:          now,
		Parallel:           true,
	}
	liveMsg := &HubMessage{
		ID:           assistantMsgID,
		Role:         "assistant",
		CreatedAt:    now,
		Model:        useModel,
		Parts:        []HubPart{},
		ReplyToID:    userMsg.ID,
		ReplyPreview: preview,
		TaskID:       taskID,
		TaskLabel:    taskLabel,
	}
	if a.subTurns[id] == nil {
		a.subTurns[id] = make(map[string]*activeSubTurn)
	}
	a.subTurns[id][taskID] = &activeSubTurn{
		meta:   meta,
		msg:    liveMsg,
		cancel: cancel,
		done:   doneCh,
	}
	msgCount := len(rec.Messages)
	activeTasks := a.activeTasksLocked(id)
	queuedItems := a.queuedItemsLocked(id)
	a.mu.Unlock()

	a.publishSSE("session.user.message", map[string]any{
		"sessionID":          id,
		"message":            userMsg,
		"assistantMessageID": assistantMsgID,
		"taskID":             taskID,
		"taskLabel":          taskLabel,
		"replyToID":          userMsg.ID,
		"replyPreview":       preview,
		"parallel":           true,
		"busyStartedAt":      now,
		"messageCount":       msgCount,
		"activeTasks":        activeTasks,
		"queuedItems":        queuedItems,
	})
	a.publishSSE("session.task.started", map[string]any{
		"sessionID":   id,
		"task":        meta,
		"activeTasks": activeTasks,
		"queuedItems": queuedItems,
	})

	resultCh := make(chan error, 1)
	t := &cliTurn{
		hub:          a,
		sessionID:    id,
		assistantID:  assistantMsgID,
		workerKey:    id + "#" + taskID,
		ephemeral:    true,
		taskID:       taskID,
		taskLabel:    taskLabel,
		replyToID:    userMsg.ID,
		replyPreview: preview,
		userText:     displayText,
		model:        useModel,
		images:       images,
	}
	go func() {
		defer cancel()
		prefix, _ := a.buildPromptPrefix(subCtx, id, boundAssistantID, nodeID, projectDir, text, promptInjectState{}, true)
		var promptBody strings.Builder
		if recentBridge := handoff(recentCopy, ""); recentBridge != "" {
			promptBody.WriteString(recentBridge)
		}
		promptBody.WriteString("[并行子任务说明]: 你的主助理当前正在处理另一条并发任务，你是主助理立即派出的独立并行子代理，专注解决下面这一条用户请求即可。完成后直接给出清晰精炼的结论；如涉及浏览器操作请优先新开标签页（new_page）避免抢占他人页面，尽量不修改无关文件。\n\n")
		promptBody.WriteString(buildAttachmentPromptSection(text, images, provider))

		t.prompt = prefix + promptBody.String()
		var result cliResult
		if subCtx.Err() == nil {
			result = engine.run(subCtx, t)
		}
		if subCtx.Err() != nil {
			result.err = context.Canceled
		}
		err := a.finishSubTurn(t, result)
		if err == nil && a.uploads != nil {
			var paths []string
			for _, img := range images {
				paths = append(paths, img.Path)
			}
			a.uploads.DeletePaths(paths)
		}
		resultCh <- err
		close(resultCh)
	}()
	return turnReceipt{
		userMessageID: userMsg.ID,
		mode:          "parallel",
		taskID:        taskID,
		done:          resultCh,
	}, nil
}

// enqueuePromptLocked 将忙时收到的消息加入会话 FIFO 队列，待主线结束后自动顺序派发。
// 调用方必须已持有 a.mu，本方法内部负责解锁。
func (a *CLIHub) enqueuePromptLocked(rec *cliSessionRecord, req turnRequest) (turnReceipt, error) {
	var receipt turnReceipt
	id := rec.ID
	if len(a.queuedTurns[id]) >= maxQueuedPromptsPerSession {
		a.mu.Unlock()
		return receipt, fmt.Errorf("当前排队消息已达上限（%d 条），请稍候或取消部分排队项", maxQueuedPromptsPerSession)
	}
	ref := req.model
	if ref == nil || ref.ID == "" {
		ref = rec.Model
	}
	useModel, _, err := a.resolveModel(ref)
	if err != nil {
		a.mu.Unlock()
		return receipt, err
	}
	qItem := &queuedPromptItem{
		id:         newShortTaskID("q"),
		text:       req.text,
		images:     append([]PromptImage(nil), req.images...),
		model:      useModel,
		enqueuedAt: time.Now().UnixMilli(),
	}
	a.queuedTurns[id] = append(a.queuedTurns[id], qItem)
	queuedItems := a.queuedItemsLocked(id)
	activeTasks := a.activeTasksLocked(id)
	a.mu.Unlock()

	a.publishSSE("session.queue.changed", map[string]any{
		"sessionID":   id,
		"queuedItems": queuedItems,
		"activeTasks": activeTasks,
	})
	doneCh := make(chan error, 1)
	doneCh <- nil
	close(doneCh)
	return turnReceipt{
		mode:    "queued",
		queueID: qItem.id,
		done:    doneCh,
	}, nil
}

func (a *CLIHub) setActiveTurn(sessionID string, msg *HubMessage) {
	if msg == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if active := a.activeTurns[sessionID]; active != nil && active.ID == msg.ID {
		active.Parts = msg.Parts
		if msg.Model != nil {
			active.Model = msg.Model
		}
		return
	}
	for _, st := range a.subTurns[sessionID] {
		if st != nil && st.msg != nil && st.msg.ID == msg.ID {
			st.msg.Parts = msg.Parts
			if msg.Model != nil {
				st.msg.Model = msg.Model
			}
			return
		}
	}
}

func (a *CLIHub) finishTurn(t *cliTurn, result cliResult, next promptInjectState, consumedDigests int) error {
	id := t.sessionID
	a.mu.Lock()
	rec := a.sessions[id]
	err := result.err
	var worklogAssistantID, worklogAnswer string
	var nextQueued *queuedPromptItem
	if rec == nil || a.activeTurns[id] == nil {
		err = context.Canceled
	} else {
		now := time.Now().UnixMilli()
		var savedAssistant HubMessage
		if len(result.parts) > 0 {
			savedAssistant = HubMessage{
				ID:           t.assistantID,
				Role:         "assistant",
				CreatedAt:    now,
				Model:        t.model,
				Parts:        result.parts,
				ReplyToID:    t.replyToID,
				ReplyPreview: t.replyPreview,
				TaskLabel:    t.taskLabel,
			}
			rec.Messages = append(rec.Messages, savedAssistant)
		}
		if err != nil {
			note := err.Error()
			if errors.Is(err, context.Canceled) {
				note = "已中止生成"
			}
			rec.Messages = append(rec.Messages, HubMessage{
				ID:           newSessionID(),
				Role:         "error",
				CreatedAt:    now,
				Text:         note,
				ReplyToID:    t.replyToID,
				ReplyPreview: t.replyPreview,
			})
		} else {
			rec.PendingForkContext = ""
			if consumedDigests > 0 {
				if consumedDigests >= len(rec.PendingParallelDigest) {
					rec.PendingParallelDigest = nil
				} else {
					rec.PendingParallelDigest = rec.PendingParallelDigest[consumedDigests:]
				}
			}
			rec.LastEngine = t.model.ProviderID
			rec.InjectedAgentKey, rec.InjectedAgentTurns = next.agentKey, next.agentTurns
			rec.InjectedSkillsKey, rec.InjectedSkillsTurns = next.skillsKey, next.skillsTurns
			rec.InjectedAssistantKey, rec.InjectedAssistantTurns = next.assistantKey, next.assistantTurns
			if rec.AssistantID != "" {
				worklogAssistantID = rec.AssistantID
				worklogAnswer = extractMessagePlainText(savedAssistant)
			}
		}
		if result.threadID != "" {
			if rec.Threads == nil {
				rec.Threads = make(map[string]engineThread)
			}
			th := rec.Threads[t.model.ProviderID]
			th.ID = result.threadID
			if err == nil {
				th.Through = rec.Messages[len(rec.Messages)-1].ID
			}
			rec.Threads[t.model.ProviderID] = th
			if t.model.ProviderID == "agy" {
				rec.AGYConversationID = th.ID
			}
		}
		rec.UpdatedAt = now
	}

	delete(a.activeTurns, id)
	delete(a.mainTurnMeta, id)
	delete(a.cancels, id)
	remainingActive := a.activeTasksLocked(id)
	if rec != nil {
		rec.Busy = len(remainingActive) > 0
		rec.BusyStartedAt = a.earliestBusyStartedLocked(id)
		if saveErr := a.saveLocked(rec); saveErr != nil && err == nil {
			err = fmt.Errorf("本轮会话落盘失败: %w", saveErr)
		}
		// 若队列有待发消息且当前未归档，则弹出下一条准备自动接续
		if !rec.Archived && len(a.queuedTurns[id]) > 0 {
			nextQueued = a.queuedTurns[id][0]
			a.queuedTurns[id] = a.queuedTurns[id][1:]
			if len(a.queuedTurns[id]) == 0 {
				delete(a.queuedTurns, id)
			}
		}
	}
	queuedItems := a.queuedItemsLocked(id)

	event := "session.execution.succeeded"
	data := map[string]any{
		"sessionID":          id,
		"assistantMessageID": t.assistantID,
		"taskID":             "main",
		"parallel":           false,
		"remainingActive":    len(remainingActive),
		"activeTasks":        remainingActive,
		"queuedItems":        queuedItems,
	}
	if errors.Is(err, context.Canceled) {
		event = "session.execution.interrupted"
	} else if err != nil {
		event = "session.execution.failed"
		data["error"] = err.Error()
	}
	a.publishSSE(event, data)
	if nextQueued != nil {
		a.publishSSE("session.queue.changed", map[string]any{
			"sessionID":   id,
			"queuedItems": queuedItems,
			"activeTasks": remainingActive,
		})
	}
	if done := a.turnDone[id]; done != nil {
		close(done)
		delete(a.turnDone, id)
	}
	a.mu.Unlock()

	if worklogAssistantID != "" && a.assistants != nil && strings.TrimSpace(worklogAnswer) != "" {
		go a.assistants.AppendWorklog(worklogAssistantID, id, t.userText, worklogAnswer, false)
	}
	if nextQueued != nil {
		go func(q *queuedPromptItem) {
			_, _ = a.startTurn(context.Background(), id, turnRequest{
				text:         q.text,
				images:       q.images,
				model:        q.model,
				dispatchMode: "auto",
			})
		}(nextQueued)
	}
	return err
}

func (a *CLIHub) finishSubTurn(t *cliTurn, result cliResult) error {
	id := t.sessionID
	taskID := t.taskID
	a.mu.Lock()
	rec := a.sessions[id]
	var st *activeSubTurn
	if subs := a.subTurns[id]; subs != nil {
		st = subs[taskID]
		delete(subs, taskID)
		if len(subs) == 0 {
			delete(a.subTurns, id)
		}
	}
	err := result.err
	var worklogAssistantID, worklogAnswer string
	if rec == nil || st == nil {
		err = context.Canceled
	} else {
		now := time.Now().UnixMilli()
		var savedAssistant HubMessage
		if len(result.parts) > 0 {
			savedAssistant = HubMessage{
				ID:           t.assistantID,
				Role:         "assistant",
				CreatedAt:    now,
				Model:        t.model,
				Parts:        result.parts,
				ReplyToID:    t.replyToID,
				ReplyPreview: t.replyPreview,
				TaskID:       taskID,
				TaskLabel:    t.taskLabel,
			}
			rec.Messages = append(rec.Messages, savedAssistant)
		}
		if err != nil {
			note := err.Error()
			if errors.Is(err, context.Canceled) {
				note = "已中止该并行子任务"
			}
			rec.Messages = append(rec.Messages, HubMessage{
				ID:           newSessionID(),
				Role:         "error",
				CreatedAt:    now,
				Text:         note,
				ReplyToID:    t.replyToID,
				ReplyPreview: t.replyPreview,
				TaskID:       taskID,
				TaskLabel:    t.taskLabel,
			})
		} else {
			ansText := extractMessagePlainText(savedAssistant)
			if ansText != "" {
				digest := fmt.Sprintf("(%s) 问「%s」→ 结论：%s",
					time.Now().Format("15:04"),
					truncateRunes(strings.Join(strings.Fields(t.userText), " "), 80),
					truncateRunes(strings.Join(strings.Fields(ansText), " "), 360),
				)
				rec.PendingParallelDigest = append(rec.PendingParallelDigest, digest)
				if len(rec.PendingParallelDigest) > maxPendingParallelDigests {
					rec.PendingParallelDigest = rec.PendingParallelDigest[len(rec.PendingParallelDigest)-maxPendingParallelDigests:]
				}
				if rec.AssistantID != "" {
					worklogAssistantID = rec.AssistantID
					worklogAnswer = ansText
				}
			}
		}
		rec.UpdatedAt = now
	}

	remainingActive := a.activeTasksLocked(id)
	queuedItems := a.queuedItemsLocked(id)
	if rec != nil {
		rec.Busy = len(remainingActive) > 0
		rec.BusyStartedAt = a.earliestBusyStartedLocked(id)
		if saveErr := a.saveLocked(rec); saveErr != nil && err == nil {
			err = fmt.Errorf("并行子任务落盘失败: %w", saveErr)
		}
	}

	event := "session.execution.succeeded"
	status := "succeeded"
	data := map[string]any{
		"sessionID":          id,
		"assistantMessageID": t.assistantID,
		"taskID":             taskID,
		"taskLabel":          t.taskLabel,
		"replyToID":          t.replyToID,
		"replyPreview":       t.replyPreview,
		"parallel":           true,
		"remainingActive":    len(remainingActive),
		"activeTasks":        remainingActive,
		"queuedItems":        queuedItems,
	}
	if errors.Is(err, context.Canceled) {
		event = "session.execution.interrupted"
		status = "interrupted"
	} else if err != nil {
		event = "session.execution.failed"
		status = "failed"
		data["error"] = err.Error()
	}
	a.publishSSE(event, data)
	a.publishSSE("session.task.finished", map[string]any{
		"sessionID":       id,
		"taskID":          taskID,
		"status":          status,
		"remainingActive": len(remainingActive),
		"activeTasks":     remainingActive,
		"queuedItems":     queuedItems,
	})
	if st != nil && st.done != nil {
		close(st.done)
	}
	a.mu.Unlock()

	if worklogAssistantID != "" && a.assistants != nil && strings.TrimSpace(worklogAnswer) != "" {
		go a.assistants.AppendWorklog(worklogAssistantID, id, t.userText, worklogAnswer, true)
	}
	return err
}

// CancelTask 中止指定会话中的单条运行任务（taskID="main" 中止主线，其他值仅中止对应的并行子任务，互不影响）。
func (a *CLIHub) CancelTask(ctx context.Context, id, taskID string) error {
	taskID = strings.TrimSpace(taskID)
	a.mu.Lock()
	var cancelFn context.CancelFunc
	if taskID == "" || taskID == "main" {
		cancelFn = a.cancels[id]
	} else if subs := a.subTurns[id]; subs != nil {
		if st := subs[taskID]; st != nil {
			cancelFn = st.cancel
		}
	}
	a.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
	}
	return nil
}

// CancelQueuedPrompt 取消排队中的某条待发指令。
func (a *CLIHub) CancelQueuedPrompt(id, queueID string) error {
	queueID = strings.TrimSpace(queueID)
	a.mu.Lock()
	q := a.queuedTurns[id]
	idx := -1
	for i, item := range q {
		if item != nil && item.id == queueID {
			idx = i
			break
		}
	}
	if idx < 0 {
		a.mu.Unlock()
		return fmt.Errorf("未找到排队项: %s", queueID)
	}
	removed := q[idx]
	nextQ := append(q[:idx], q[idx+1:]...)
	if len(nextQ) == 0 {
		delete(a.queuedTurns, id)
	} else {
		a.queuedTurns[id] = nextQ
	}
	queuedItems := a.queuedItemsLocked(id)
	activeTasks := a.activeTasksLocked(id)
	a.mu.Unlock()

	if removed != nil && a.uploads != nil && len(removed.images) > 0 {
		var paths []string
		for _, img := range removed.images {
			paths = append(paths, img.Path)
		}
		a.uploads.DeletePaths(paths)
	}
	a.publishSSE("session.queue.changed", map[string]any{
		"sessionID":   id,
		"queuedItems": queuedItems,
		"activeTasks": activeTasks,
	})
	return nil
}

// PromoteQueuedToParallel 将某条排队消息立即提权为并行子任务执行（若主线刚好空闲则直接走主线）。
func (a *CLIHub) PromoteQueuedToParallel(ctx context.Context, id, queueID string) (turnReceipt, error) {
	queueID = strings.TrimSpace(queueID)
	a.mu.Lock()
	q := a.queuedTurns[id]
	idx := -1
	for i, item := range q {
		if item != nil && item.id == queueID {
			idx = i
			break
		}
	}
	if idx < 0 {
		a.mu.Unlock()
		return turnReceipt{}, fmt.Errorf("未找到排队项: %s", queueID)
	}
	picked := q[idx]
	nextQ := append(q[:idx], q[idx+1:]...)
	if len(nextQ) == 0 {
		delete(a.queuedTurns, id)
	} else {
		a.queuedTurns[id] = nextQ
	}
	queuedItems := a.queuedItemsLocked(id)
	activeTasks := a.activeTasksLocked(id)
	a.mu.Unlock()

	a.publishSSE("session.queue.changed", map[string]any{
		"sessionID":   id,
		"queuedItems": queuedItems,
		"activeTasks": activeTasks,
	})
	return a.startTurn(ctx, id, turnRequest{
		text:         picked.text,
		images:       picked.images,
		model:        picked.model,
		dispatchMode: "parallel",
	})
}

func (a *CLIHub) Interrupt(ctx context.Context, id string) error {
	a.mu.Lock()
	var cancelFns []context.CancelFunc
	if cancel := a.cancels[id]; cancel != nil {
		cancelFns = append(cancelFns, cancel)
	}
	for _, st := range a.subTurns[id] {
		if st != nil && st.cancel != nil {
			cancelFns = append(cancelFns, st.cancel)
		}
	}
	hadQueue := len(a.queuedTurns[id]) > 0
	if hadQueue {
		delete(a.queuedTurns, id)
	}
	activeTasks := a.activeTasksLocked(id)
	a.mu.Unlock()
	for _, fn := range cancelFns {
		fn()
	}
	if hadQueue {
		a.publishSSE("session.queue.changed", map[string]any{
			"sessionID":   id,
			"queuedItems": []HubQueuedPrompt{},
			"activeTasks": activeTasks,
		})
	}
	return nil
}
