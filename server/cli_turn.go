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
	maxGlobalParallelSubTurns  = 8
	maxSessionBackgroundTasks  = 5
	maxPendingParallelDigests  = 8
	maxQueuedPromptsPerSession = 16
)

// ErrBackgroundTaskNotFound 表示指定的后台任务既不在运行中，也不在近期已完成可续接缓存中。
var ErrBackgroundTaskNotFound = errors.New("后台任务不存在或已过期")

// BackgroundTaskSendResult 表示向运行中或刚完成的后台任务追加消息后的回执。
type BackgroundTaskSendResult struct {
	SessionID string        `json:"sessionId"`
	TaskID    string        `json:"taskId"`
	Mode      string        `json:"mode"` // steered（运行中插话） | resumed（刚完成原脉络续接）
	Task      HubActiveTask `json:"task"`
}

type turnRequest struct {
	onStart      func(HubActiveTask) // 已成功落盘、引擎启动前绑定本轮回调
	text         string
	displayText  string // 可选：仅用于聊天界面展示的用户文案（为空时直接展示 text）
	images       []PromptImage
	model        *ModelRef
	interrupt    bool
	background   bool
	dispatchMode string // "" | auto | coalesce | queue | interrupt
}

type turnReceipt struct {
	userMessageID      string
	assistantMessageID string
	mode               string // main | coalesced | steered | background
	taskID             string
	queueID            string
	done               <-chan error
}

// 调度器按本轮回执等待终态，不靠易丢的界面事件或会话最后一条消息推断。
type turnStarter interface {
	startTurn(context.Context, string, turnRequest) (turnReceipt, error)
}

type cliTurn struct {
	unsubmitted            *queuedPromptItem // 仅在调用引擎前被插话打断时，保留尚未送出的原始要求和附件。
	hub                    *CLIHub
	sessionID, assistantID string
	workerKey              string
	ephemeral              bool
	shouldKeepWorker       func() bool // 仅在 ephemeral 正常结束但已有挂起插话待续跑时返回 true，免去冷重启
	silentStream           bool        // 后台派发子任务静默运行，不在主聊天流刷字，完成后整卡交付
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
			// 仅当调用方显式指定 queue 时走纯排队；其余默认直接「立即插话」（优雅收束当前轮并立刻带着补充续跑）
			if mode == "queue" {
				return a.coalescePromptLocked(rec, req, false)
			}
			return a.coalescePromptLocked(rec, req, true)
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
	return a.startMainTurnLocked(rec, req, "", false)
}

// coalescePromptLocked 在主线忙时接住用户补充消息：
// steerNow=true（默认）：立即触发优雅插话（收束当前轮次且不报红字错误，1 秒内带着补充要求无缝续跑）；
// steerNow=false（仅显式 queue）：暂存合批队列等当前轮自然结束后处理。
// 调用方必须已持有 a.mu，本方法内部负责解锁。
func (a *CLIHub) coalescePromptLocked(rec *cliSessionRecord, req turnRequest, steerNow bool) (turnReceipt, error) {
	var receipt turnReceipt
	id := rec.ID
	if len(a.queuedTurns[id]) >= maxQueuedPromptsPerSession {
		a.mu.Unlock()
		return receipt, fmt.Errorf("当前待处理补充消息已达上限（%d 条），请稍候", maxQueuedPromptsPerSession)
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
	if err := a.ensureMessagesLoadedLocked(rec); err != nil {
		a.mu.Unlock()
		return receipt, err
	}

	now := time.Now().UnixMilli()
	displayText := formatDisplayText(firstNonEmptyString(req.displayText, req.text), req.images)
	userMsg := HubMessage{
		ID:        newSessionID(),
		Role:      "user",
		CreatedAt: now,
		Model:     useModel,
		Text:      displayText,
	}
	oldMsgs := rec.Messages
	oldUpdated := rec.UpdatedAt
	rec.Messages = append(rec.Messages, userMsg)
	rec.UpdatedAt = now
	qItem := &queuedPromptItem{
		id:            newShortTaskID("q"),
		userMessageID: userMsg.ID,
		text:          req.text,
		images:        append([]PromptImage(nil), req.images...),
		model:         useModel,
		enqueuedAt:    now,
	}
	a.queuedTurns[id] = append(a.queuedTurns[id], qItem)
	if err := a.saveLocked(rec); err != nil {
		a.queuedTurns[id] = a.queuedTurns[id][:len(a.queuedTurns[id])-1]
		rec.Messages = oldMsgs
		rec.UpdatedAt = oldUpdated
		a.mu.Unlock()
		return receipt, err
	}

	var cancelFn context.CancelFunc
	if steerNow {
		a.steering[id] = true
		cancelFn = a.cancels[id]
	}
	msgCount := len(rec.Messages)
	activeTasks := a.activeTasksLocked(id)
	queuedItems := a.queuedItemsLocked(id)
	a.mu.Unlock()

	if steerNow {
		a.publishSSE("session.user.message", map[string]any{
			"sessionID":    id,
			"message":      userMsg,
			"steered":      true,
			"messageCount": msgCount,
			"activeTasks":  activeTasks,
			"queuedItems":  []HubQueuedPrompt{},
		})
		if cancelFn != nil {
			cancelFn()
		}
		doneCh := make(chan error, 1)
		doneCh <- nil
		close(doneCh)
		return turnReceipt{
			userMessageID: userMsg.ID,
			mode:          "steered",
			queueID:       qItem.id,
			done:          doneCh,
		}, nil
	}

	// 显式 queue 模式：立刻广播用户气泡与队列更新
	a.publishSSE("session.user.message", map[string]any{
		"sessionID":    id,
		"message":      userMsg,
		"coalesced":    true,
		"messageCount": msgCount,
		"activeTasks":  activeTasks,
		"queuedItems":  queuedItems,
	})
	a.publishSSE("session.queue.changed", map[string]any{
		"sessionID":   id,
		"queuedItems": queuedItems,
		"activeTasks": activeTasks,
	})

	doneCh := make(chan error, 1)
	doneCh <- nil
	close(doneCh)
	return turnReceipt{
		userMessageID: userMsg.ID,
		mode:          "coalesced",
		queueID:       qItem.id,
		done:          doneCh,
	}, nil
}

// 在同一把会话锁内完成交接；直到下一轮注册完毕，新消息都不会抢占这一批补充。
// 与 startMainTurnLocked 一致，返回前释放会话锁。
func (a *CLIHub) startCoalescedBatchLocked(rec *cliSessionRecord, batch []*queuedPromptItem, steered bool) error {
	var lastModel *ModelRef
	var allImages []PromptImage
	var lastUserMsgID string
	for _, it := range batch {
		if it == nil {
			continue
		}
		if it.model != nil && it.model.ID != "" {
			lastModel = it.model
		}
		if len(it.images) > 0 {
			allImages = append(allImages, it.images...)
		}
		if it.userMessageID != "" {
			lastUserMsgID = it.userMessageID
		}
	}

	var combinedText string
	if len(batch) == 1 && !steered {
		combinedText = batch[0].text
	} else {
		var sb strings.Builder
		astSlug := ""
		if rec.AssistantID != "" && a.assistants != nil {
			astSlug = a.assistants.SlugByID(rec.AssistantID)
		}
		if steered && astSlug != "" {
			sb.WriteString("[用户在你刚才这一轮执行中途发来了新消息（你刚才已经产生的上下文与磁盘修改均已保留）]:\n")
		} else if steered {
			sb.WriteString("[用户在你刚才这一轮执行中途插话补充了以下要求（你刚才已经产生的上下文与磁盘修改均已保留，请立即采纳这些补充调整方向并接着完成，不要重复已完成的工作）]:\n")
		} else {
			sb.WriteString(fmt.Sprintf("[用户在你上一轮回复期间连续发来了 %d 条消息（均已按顺序展示在对话里），请作为一个统一的主助理综合理解、一次性完整回应并自主安排执行，不要拆成重复回复]:\n", len(batch)))
		}
		for i, it := range batch {
			tStr := time.UnixMilli(it.enqueuedAt).Format("15:04:05")
			line := strings.TrimSpace(it.text)
			if line == "" && len(it.images) > 0 {
				line = fmt.Sprintf("[附带 %d 个附件]", len(it.images))
			}
			sb.WriteString(fmt.Sprintf("%d. (%s) %s\n", i+1, tStr, line))
		}
		if steered && astSlug != "" {
			sb.WriteString(fmt.Sprintf("\n[插话分流铁律 — 先判断属于哪种情况再行动]:\n"+
				"- 情况 A（新独立问题或第二件无关任务，例如原任务在跑重活，用户顺口问了别的问题或又派了新活）：\n"+
				"  1) 立刻执行 `cd /opt/remote-agent-hub/workspace && link-assistant dispatch %s --title \"<原任务名>\" --prompt \"<写清原任务目标、刚才已做到哪一步、还剩什么与验收标准>\"` 把未完成的原任务无缝交棒给后台专员继续跑完；\n"+
				"  2) 前台立刻优先专注回复用户这条新消息（若新消息本身也是重活则再派第二个后台专员并简短确认），绝不把两件事搅在同一轮让用户苦等！\n"+
				"- 情况 B（明确是对刚才那件事的补充、调整方向或取消）：直接采纳调整（若后续仍耗时 >15 秒同样可顺手转后台继续）。\n", astSlug))
		}
		combinedText = sb.String()
	}

	id := rec.ID
	_, err := a.startMainTurnLocked(rec, turnRequest{
		text: combinedText, images: allImages, model: lastModel,
	}, lastUserMsgID, true)
	if err != nil {
		a.publishSSE("session.execution.failed", map[string]any{"sessionID": id, "error": "补充未启动：" + err.Error()})
	}
	return err
}

func (a *CLIHub) startMainTurnLocked(rec *cliSessionRecord, req turnRequest, existingUserMsgID string, skipAppendUserMsg bool) (turnReceipt, error) {
	var receipt turnReceipt
	id := rec.ID
	text, images := req.text, req.images

	ref := req.model
	if ref == nil || ref.ID == "" {
		ref = rec.Model
	}
	useModel, engine, err := a.resolveModel(ref)
	if err != nil {
		if skipAppendUserMsg {
			rec.Busy = false
			rec.BusyStartedAt = 0
		}
		a.mu.Unlock()
		return receipt, err
	}
	if err := a.ensureMessagesLoadedLocked(rec); err != nil {
		if skipAppendUserMsg {
			rec.Busy = false
			rec.BusyStartedAt = 0
		}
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
	digestCursor := rec.digestSerial
	pendingDigests := append([]string(nil), rec.PendingParallelDigest...)
	var bridge string
	if pendingFork == "" && (thread.ID == "" || rec.LastEngine != provider) {
		bridge = handoff(rec.Messages, thread.Through)
	}
	displayText := formatDisplayText(firstNonEmptyString(req.displayText, text), images)
	preview := buildPromptPreview(firstNonEmptyString(req.displayText, text), images, 48)
	taskLabel := buildPromptPreview(firstNonEmptyString(req.displayText, text), images, 20)

	now := time.Now().UnixMilli()
	var userMsg HubMessage
	userMsgID := existingUserMsgID
	if !skipAppendUserMsg {
		userMsg = HubMessage{
			ID:        newSessionID(),
			Role:      "user",
			CreatedAt: now,
			Model:     useModel,
			Text:      displayText,
		}
		userMsgID = userMsg.ID
		rec.Messages = append(rec.Messages, userMsg)
	}
	assistantMsgID := newSessionID()
	doneCh := make(chan struct{})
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
	rec.BusyStartedAt = now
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

	a.mainTurnMeta[id] = &HubActiveTask{
		TaskID:             "main",
		AssistantMessageID: assistantMsgID,
		ReplyToID:          userMsgID,
		Label:              taskLabel,
		StartedAt:          now,
		Parallel:           false,
	}
	if err := a.saveLocked(rec); err != nil {
		delete(a.mainTurnMeta, id)
		*rec = old
		if skipAppendUserMsg {
			rec.Busy = false
			rec.BusyStartedAt = 0
		}
		a.mu.Unlock()
		return receipt, err
	}
	turnCtx, cancel := context.WithCancel(context.Background())
	a.cancels[id] = cancel
	a.turnDone[id] = doneCh
	a.activeTurns[id] = &HubMessage{
		ID:           assistantMsgID,
		Role:         "assistant",
		CreatedAt:    now,
		Model:        useModel,
		Parts:        []HubPart{},
		ReplyToID:    userMsgID,
		ReplyPreview: preview,
	}
	msgCount := len(rec.Messages)
	activeTasks := a.activeTasksLocked(id)
	queuedItems := a.queuedItemsLocked(id)
	a.mu.Unlock()

	if req.onStart != nil {
		req.onStart(HubActiveTask{TaskID: "main", AssistantMessageID: assistantMsgID, Label: taskLabel})
	}
	if unhid {
		a.publishSSE("session.list.changed", map[string]any{"sessionID": id, "action": "unhidden"})
	}

	if !skipAppendUserMsg {
		// 立刻向所有已连接设备广播本条用户消息，保证跨端 0ms 同步呈现
		a.publishSSE("session.user.message", map[string]any{
			"sessionID":          id,
			"message":            userMsg,
			"assistantMessageID": assistantMsgID,
			"taskID":             "main",
			"replyToID":          userMsgID,
			"replyPreview":       preview,
			"busyStartedAt":      now,
			"messageCount":       msgCount,
			"activeTasks":        activeTasks,
			"queuedItems":        queuedItems,
		})
	}

	resultCh := make(chan error, 1)
	t := &cliTurn{
		hub:          a,
		sessionID:    id,
		assistantID:  assistantMsgID,
		replyToID:    userMsgID,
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
			"queuedItems":        queuedItems,
		})
		prefix, nextInject := a.buildPromptPrefix(turnCtx, id, boundAssistantID, nodeID, projectDir, text, prevInject, forceFullRefresh)
		var promptBody strings.Builder
		if pendingFork != "" {
			promptBody.WriteString(pendingFork)
			promptBody.WriteString("\n\n")
		}
		if activeWorkersBlock := a.ActiveBackgroundWorkersPrompt(id); activeWorkersBlock != "" {
			promptBody.WriteString(activeWorkersBlock)
			promptBody.WriteByte('\n')
		}
		if len(pendingDigests) > 0 && bridge == "" {
			promptBody.WriteString("[期间你派发的后台子任务状态更新（结果已呈现在对话里，供你知悉并承接用户后续追问，切勿重复执行）]:\n")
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
		} else {
			t.unsubmitted = &queuedPromptItem{userMessageID: userMsgID, text: text, images: images, model: useModel, enqueuedAt: now}
		}
		if turnCtx.Err() != nil {
			result.err = context.Canceled
		}
		err := a.finishTurn(t, result, nextInject, digestCursor)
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
		userMessageID:      userMsgID,
		assistantMessageID: assistantMsgID,
		mode:               "main",
		taskID:             "main",
		done:               resultCh,
	}, nil
}

// checkBackgroundTaskCapacityLocked 校验单助理并发上限、全局并发上限及动态内存水位护栏；
// 注意遵守「助理锁与会话锁不反向嵌套」且「持锁期间不阻塞等待内存回收」规则。
// 调用方必须已持有 a.mu；返回 nil 时仍持有 a.mu（且已确认 rec 仍有效），返回非 nil 错误时已释放 a.mu。
func (a *CLIHub) checkBackgroundTaskCapacityLocked(sessionID string, rec *cliSessionRecord) error {
	sessionLimit := maxSessionBackgroundTasks
	expectedAssistantID := rec.AssistantID
	if a.assistants != nil && expectedAssistantID != "" {
		// 助理列表持有助理锁时也会读取会话，不能反向嵌套两把锁。
		manager := a.assistants
		a.mu.Unlock()
		mode, limit := manager.DispatchPolicy(expectedAssistantID)
		a.mu.Lock()
		if current := a.sessions[sessionID]; current != rec || current.AssistantID != expectedAssistantID {
			a.mu.Unlock()
			return errors.New("会话或绑定助理已变化，未启动后台任务")
		}
		sessionLimit = limit
		if mode == "queue" {
			sessionLimit = 1
		}
	}
	if sessionLimit > maxGlobalParallelSubTurns {
		sessionLimit = maxGlobalParallelSubTurns
	}
	if len(a.subTurns[sessionID]) >= sessionLimit {
		a.mu.Unlock()
		return fmt.Errorf("当前助理后台任务已达上限（%d 个），请等待部分完成后再派发", sessionLimit)
	}
	if a.totalActiveParallelLocked() >= maxGlobalParallelSubTurns {
		a.mu.Unlock()
		return fmt.Errorf("云端全局后台任务已达上限（%d 个），请稍后再派发", maxGlobalParallelSubTurns)
	}

	// 动态内存水位护栏：在锁外检查 Linux /proc/meminfo MemAvailable，低于 380 MiB 先驱逐空闲 agy 进程，
	// 回收后仍低于 260 MiB 则温和限流保护语音引擎与系统稳定，随后重新加锁复核并发配额防并发竞态。
	a.mu.Unlock()
	if err := a.checkBackgroundMemoryGuard(); err != nil {
		return err
	}
	a.mu.Lock()
	if current := a.sessions[sessionID]; current != rec || current.AssistantID != expectedAssistantID {
		a.mu.Unlock()
		return errors.New("会话或绑定助理已变化，未启动后台任务")
	}
	if len(a.subTurns[sessionID]) >= sessionLimit {
		a.mu.Unlock()
		return fmt.Errorf("当前助理后台任务已达上限（%d 个），请等待部分完成后再派发", sessionLimit)
	}
	if a.totalActiveParallelLocked() >= maxGlobalParallelSubTurns {
		a.mu.Unlock()
		return fmt.Errorf("云端全局后台任务已达上限（%d 个），请稍后再派发", maxGlobalParallelSubTurns)
	}
	return nil
}

// DispatchBackgroundTask 由主助理自主调用，派发一个独立后台子任务静默执行（不阻塞前台主助理继续和用户对话），
// 完成后将精炼交付卡片写入主对话并把摘要回灌主助理上下文。
func (a *CLIHub) DispatchBackgroundTask(ctx context.Context, sessionID, title, prompt, overrideNode, overrideDir string, model *ModelRef) (HubActiveTask, <-chan error, error) {
	return a.dispatchBackgroundTask(ctx, sessionID, title, prompt, overrideNode, overrideDir, model, nil)
}

func (a *CLIHub) dispatchBackgroundTask(ctx context.Context, sessionID, title, prompt, overrideNode, overrideDir string, model *ModelRef, onStart func(HubActiveTask)) (HubActiveTask, <-chan error, error) {
	title = strings.TrimSpace(title)
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return HubActiveTask{}, nil, errors.New("后台任务内容不能为空")
	}
	if title == "" {
		title = buildPromptPreview(prompt, nil, 18)
	}

	a.mu.Lock()
	rec, ok := a.sessions[sessionID]
	if !ok {
		a.mu.Unlock()
		return HubActiveTask{}, nil, fmt.Errorf("会话不存在: %s", sessionID)
	}
	if err := a.checkBackgroundTaskCapacityLocked(sessionID, rec); err != nil {
		return HubActiveTask{}, nil, err
	}

	ref := model
	if ref == nil || ref.ID == "" {
		ref = rec.Model
	}
	useModel, engine, err := a.resolveModel(ref)
	if err != nil {
		a.mu.Unlock()
		return HubActiveTask{}, nil, err
	}

	nodeID := rec.NodeID
	if strings.TrimSpace(overrideNode) != "" {
		if a.nodes != nil {
			if cfg, ok := a.nodes.ResolveNode(overrideNode); ok {
				nodeID = cfg.ID
			} else {
				nodeID = normalizeAssistantNode(overrideNode)
			}
		} else {
			nodeID = normalizeAssistantNode(overrideNode)
		}
	}
	projectDir := rec.ProjectDir
	if strings.TrimSpace(overrideDir) != "" {
		projectDir = strings.TrimSpace(overrideDir)
	}
	boundAssistantID := rec.AssistantID

	if err := a.ensureMessagesLoadedLocked(rec); err != nil {
		a.mu.Unlock()
		return HubActiveTask{}, nil, err
	}
	recentStart := len(rec.Messages) - 6
	if recentStart < 0 {
		recentStart = 0
	}
	recentCopy := make([]HubMessage, len(rec.Messages)-recentStart)
	copy(recentCopy, rec.Messages[recentStart:])

	now := time.Now().UnixMilli()
	taskID := newShortTaskID("bg")
	assistantMsgID := newSessionID()
	subCtx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	meta := HubActiveTask{
		TaskID:             taskID,
		AssistantMessageID: assistantMsgID,
		Label:              truncateRunes(title, 24),
		StartedAt:          now,
		Parallel:           true,
	}
	liveMsg := &HubMessage{
		ID:        assistantMsgID,
		Role:      "assistant",
		CreatedAt: now,
		Model:     useModel,
		Parts:     []HubPart{},
		TaskID:    taskID,
		TaskLabel: meta.Label,
	}
	if a.subTurns[sessionID] == nil {
		a.subTurns[sessionID] = make(map[string]*activeSubTurn)
	}
	st := &activeSubTurn{
		meta:          meta,
		msg:           liveMsg,
		cancel:        cancel,
		done:          doneCh,
		nodeID:        nodeID,
		projectDir:    projectDir,
		assistantID:   boundAssistantID,
		model:         useModel,
		providerID:    useModel.ProviderID,
		userText:      title + "：" + prompt,
		initialPrompt: prompt,
		displayPrompt: prompt,
	}
	a.subTurns[sessionID][taskID] = st
	if err := a.saveLocked(rec); err != nil {
		delete(a.subTurns[sessionID], taskID)
		cancel()
		a.mu.Unlock()
		return HubActiveTask{}, nil, fmt.Errorf("后台任务启动记录落盘失败: %w", err)
	}
	activeTasks := a.activeTasksLocked(sessionID)
	queuedItems := a.queuedItemsLocked(sessionID)
	a.mu.Unlock()

	if onStart != nil {
		onStart(meta)
	}
	a.publishSSE("session.task.started", map[string]any{
		"sessionID":   sessionID,
		"task":        meta,
		"activeTasks": activeTasks,
		"queuedItems": queuedItems,
	})

	resultCh := make(chan error, 1)
	go a.runSubTurnLoop(engine, sessionID, taskID, sessionID+"#"+taskID, prompt, subCtx, cancel, recentCopy, nil, resultCh)
	return meta, resultCh, nil
}

// SendToBackgroundTask 向指定后台任务追加补充/调整指令：
// (a) 任务正在运行：优雅插话（合并并发连发、保留上下文与磁盘状态、不触发取消/失败卡片），最终全部完成后只交付一张结果卡并释放临时进程；
// (b) 任务已结束但仍在近期完成缓存中：基于原引擎会话 ID（或显式上轮结论衔接）拉起原脉络继续执行，完成后照旧释放临时进程；
// (c) 任务不存在：返回 ErrBackgroundTaskNotFound。
func (a *CLIHub) SendToBackgroundTask(ctx context.Context, sessionID, taskID, message string) (BackgroundTaskSendResult, <-chan error, error) {
	var res BackgroundTaskSendResult
	taskID = strings.TrimSpace(taskID)
	message = strings.TrimSpace(message)
	if taskID == "" {
		return res, nil, fmt.Errorf("%w: 缺少 taskId", ErrBackgroundTaskNotFound)
	}
	if message == "" {
		return res, nil, errors.New("补充消息不能为空")
	}

	a.mu.Lock()
	rec, ok := a.sessions[sessionID]
	if !ok {
		a.mu.Unlock()
		return res, nil, fmt.Errorf("会话不存在: %s", sessionID)
	}
	if rec.Archived {
		a.mu.Unlock()
		return res, nil, errors.New("对话已归档，无法向后台任务追加消息")
	}

	now := time.Now().UnixMilli()

	// 分支 (a)：目标后台任务仍在运行中 -> 优雅插话并合并并发连发
	if subs := a.subTurns[sessionID]; subs != nil {
		if st := subs[taskID]; st != nil {
			if len(st.pendingSteers) >= maxQueuedPromptsPerSession {
				a.mu.Unlock()
				return res, nil, fmt.Errorf("该后台任务待采纳补充消息已达上限（%d 条），请稍候", maxQueuedPromptsPerSession)
			}
			st.pendingSteers = append(st.pendingSteers, pendingSubSteer{
				message:    message,
				enqueuedAt: now,
			})
			st.steering = true
			st.meta.LiveState = &HubLiveState{
				Kind:           "thinking",
				Title:          "Thinking",
				Detail:         "已收到补充指令，正在采纳并继续",
				LastActivityAt: now,
			}
			cancelFn := st.cancel
			doneCh := st.done
			meta := st.meta
			meta.LiveState = cloneHubLiveState(st.meta.LiveState)
			hasMain := a.turnDone[sessionID] != nil || a.activeTurns[sessionID] != nil
			busyStartedAt := a.earliestBusyStartedLocked(sessionID)
			activeTasks := a.activeTasksLocked(sessionID)
			queuedItems := a.queuedItemsLocked(sessionID)
			a.mu.Unlock()

			a.publishSSE("session.status", map[string]any{
				"sessionID":     sessionID,
				"busy":          hasMain,
				"busyStartedAt": busyStartedAt,
				"activeTasks":   activeTasks,
				"queuedItems":   queuedItems,
			})
			if cancelFn != nil {
				cancelFn()
			}
			waitCh := make(chan error, 1)
			go func() {
				if doneCh != nil {
					<-doneCh
				}
				waitCh <- nil
				close(waitCh)
			}()
			res = BackgroundTaskSendResult{
				SessionID: sessionID,
				TaskID:    taskID,
				Mode:      "steered",
				Task:      meta,
			}
			return res, waitCh, nil
		}
	}

	// 分支 (b)：不在运行中，先查近期完成缓存（最近 20 条轻量元数据），若已滑出缓存则回退查会话历史落盘消息
	var fin *finishedSubTurn
	for _, item := range a.finishedSubTurns[sessionID] {
		if item != nil && item.TaskID == taskID {
			cp := *item
			if item.Model != nil {
				mc := *item.Model
				cp.Model = &mc
			}
			cp.SteerHistory = cloneBgSteers(item.SteerHistory)
			if len(item.LastParts) > 0 {
				cp.LastParts = sanitizePartsForTaskDetail(item.LastParts)
			}
			fin = &cp
			break
		}
	}
	if fin == nil {
		if err := a.ensureMessagesLoadedLocked(rec); err != nil {
			a.mu.Unlock()
			return res, nil, err
		}
		if astMsg, errMsg := findTaskMessagesLocked(rec, taskID, ""); astMsg != nil || errMsg != nil {
			fin = &finishedSubTurn{
				TaskID:      taskID,
				SessionID:   sessionID,
				AssistantID: rec.AssistantID,
				NodeID:      rec.NodeID,
				ProjectDir:  rec.ProjectDir,
				Model:       rec.Model,
				Status:      "succeeded",
			}
			if astMsg != nil {
				fin.MessageID = astMsg.ID
				fin.Label = astMsg.TaskLabel
				fin.FinishedAt = astMsg.CreatedAt
				fin.LastDelivery = truncateRunes(extractMessagePlainText(*astMsg), 4000)
				if len(astMsg.Parts) > 0 {
					fin.LastParts = sanitizePartsForTaskDetail(astMsg.Parts)
				}
			}
			if errMsg != nil && (astMsg == nil || errMsg.CreatedAt >= astMsg.CreatedAt) {
				if fin.Label == "" {
					fin.Label = errMsg.TaskLabel
				}
				if fin.FinishedAt == 0 {
					fin.FinishedAt = errMsg.CreatedAt
				}
				if strings.Contains(errMsg.Text, "已取消") {
					fin.Status = "interrupted"
				} else {
					fin.Status = "failed"
				}
				if fin.LastDelivery == "" {
					fin.LastDelivery = truncateRunes(errMsg.Text, 4000)
				}
			}
		}
	}
	if fin == nil {
		a.mu.Unlock()
		return res, nil, fmt.Errorf("%w: %s", ErrBackgroundTaskNotFound, taskID)
	}

	if err := a.checkBackgroundTaskCapacityLocked(sessionID, rec); err != nil {
		return res, nil, err
	}
	// 容量检查期间锁曾短暂释放，复核一次同 taskID 是否刚被其他请求拉起
	if subs := a.subTurns[sessionID]; subs != nil && subs[taskID] != nil {
		a.mu.Unlock()
		return a.SendToBackgroundTask(ctx, sessionID, taskID, message)
	}

	ref := fin.Model
	if ref == nil || ref.ID == "" {
		ref = rec.Model
	}
	useModel, engine, err := a.resolveModel(ref)
	if err != nil {
		a.mu.Unlock()
		return res, nil, err
	}

	nodeID := strings.TrimSpace(fin.NodeID)
	if nodeID == "" {
		nodeID = rec.NodeID
	}
	projectDir := fin.ProjectDir
	if strings.TrimSpace(projectDir) == "" {
		projectDir = rec.ProjectDir
	}
	boundAssistantID := strings.TrimSpace(fin.AssistantID)
	if boundAssistantID == "" {
		boundAssistantID = rec.AssistantID
	}
	// 若切到了与原完成任务不同的引擎，不复用旧引擎 threadID，改为显式衔接上轮结论
	resumeThreadID := strings.TrimSpace(fin.ThreadID)
	if fin.ProviderID != "" && fin.ProviderID != useModel.ProviderID {
		resumeThreadID = ""
	}

	assistantMsgID := newSessionID()
	subCtx, cancel := context.WithCancel(context.Background())
	doneCh := make(chan struct{})
	label := strings.TrimSpace(fin.Label)
	if label == "" {
		label = buildPromptPreview(message, nil, 20)
	}
	meta := HubActiveTask{
		TaskID:             taskID,
		AssistantMessageID: assistantMsgID,
		Label:              truncateRunes(label, 24),
		StartedAt:          now,
		Parallel:           true,
		LiveState: &HubLiveState{
			Kind:           "thinking",
			Title:          "Thinking",
			Detail:         "正在续接原任务脉络",
			LastActivityAt: now,
		},
	}
	liveMsg := &HubMessage{
		ID:        assistantMsgID,
		Role:      "assistant",
		CreatedAt: now,
		Model:     useModel,
		Parts:     []HubPart{},
		TaskID:    taskID,
		TaskLabel: meta.Label,
	}
	if a.subTurns[sessionID] == nil {
		a.subTurns[sessionID] = make(map[string]*activeSubTurn)
	}
	combinedUserText := label + "（续接）：" + message
	steerHist := cloneBgSteers(fin.SteerHistory)
	steerHist = append(steerHist, HubBackgroundTaskSteer{
		Message:    truncateRunes(message, 400),
		EnqueuedAt: now,
		Applied:    true,
	})
	if len(steerHist) > maxTaskDetailSteerHistory {
		steerHist = steerHist[len(steerHist)-maxTaskDetailSteerHistory:]
	}
	priorParts := fin.LastParts
	if len(priorParts) == 0 {
		_ = a.ensureMessagesLoadedLocked(rec)
		if astMsg, _ := findTaskMessagesLocked(rec, taskID, fin.MessageID); astMsg != nil && len(astMsg.Parts) > 0 {
			priorParts = sanitizePartsForTaskDetail(astMsg.Parts)
		}
	}
	st := &activeSubTurn{
		meta:          meta,
		msg:           liveMsg,
		cancel:        cancel,
		done:          doneCh,
		nodeID:        nodeID,
		projectDir:    projectDir,
		assistantID:   boundAssistantID,
		model:         useModel,
		providerID:    useModel.ProviderID,
		threadID:      resumeThreadID,
		userText:      combinedUserText,
		initialPrompt: message,
		displayPrompt: firstNonEmptyString(fin.InitialPrompt, fin.UserText, message),
		steerHistory:  steerHist,
		priorParts:    priorParts,
	}
	a.subTurns[sessionID][taskID] = st
	if err := a.saveLocked(rec); err != nil {
		delete(a.subTurns[sessionID], taskID)
		cancel()
		a.mu.Unlock()
		return res, nil, fmt.Errorf("后台任务续接落盘失败: %w", err)
	}
	activeTasks := a.activeTasksLocked(sessionID)
	queuedItems := a.queuedItemsLocked(sessionID)
	a.mu.Unlock()

	a.publishSSE("session.task.started", map[string]any{
		"sessionID":   sessionID,
		"task":        meta,
		"resumed":     true,
		"activeTasks": activeTasks,
		"queuedItems": queuedItems,
	})

	resultCh := make(chan error, 1)
	go a.runSubTurnLoop(engine, sessionID, taskID, sessionID+"#"+taskID, message, subCtx, cancel, nil, fin, resultCh)
	res = BackgroundTaskSendResult{
		SessionID: sessionID,
		TaskID:    taskID,
		Mode:      "resumed",
		Task:      meta,
	}
	return res, resultCh, nil
}

// runSubTurnLoop 统一驱动后台专员的执行与中途插话续跑闭环：
// 只要中途有追加消息，就优雅中断当前步并在同一 taskID / workerKey / 原生 threadID 上无缝续跑；
// 全部完成后只交付唯一一张最终结果卡，并销毁 ephemeral 进程释放云端内存。
func (a *CLIHub) runSubTurnLoop(
	engine cliEngine,
	sessionID, taskID, workerKey, initialPrompt string,
	initialCtx context.Context,
	initialCancel context.CancelFunc,
	recentCopy []HubMessage,
	resumeFrom *finishedSubTurn,
	resultCh chan error,
) {
	var finalErr error
	defer func() {
		a.discardWorker(workerKey)
		resultCh <- finalErr
		close(resultCh)
	}()

	curCtx := initialCtx
	curCancel := initialCancel
	curPrompt := initialPrompt
	firstRound := true
	var lastPartialText string

	for {
		a.mu.Lock()
		var st *activeSubTurn
		if subs := a.subTurns[sessionID]; subs != nil {
			st = subs[taskID]
		}
		if st == nil {
			a.mu.Unlock()
			curCancel()
			finalErr = context.Canceled
			return
		}
		curMeta := st.meta
		curThreadID := st.threadID
		curNodeID := st.nodeID
		curProjectDir := st.projectDir
		curAssistantID := st.assistantID
		curModel := st.model
		curUserText := st.userText
		origPrompt := st.initialPrompt
		a.mu.Unlock()

		t := &cliTurn{
			hub:          a,
			sessionID:    sessionID,
			assistantID:  curMeta.AssistantMessageID,
			workerKey:    workerKey,
			ephemeral:    true,
			silentStream: true,
			taskID:       taskID,
			taskLabel:    curMeta.Label,
			userText:     curUserText,
			threadID:     curThreadID,
			model:        curModel,
			shouldKeepWorker: func() bool {
				a.mu.Lock()
				defer a.mu.Unlock()
				if subs := a.subTurns[sessionID]; subs != nil {
					if cur := subs[taskID]; cur != nil {
						return cur.steering || len(cur.pendingSteers) > 0
					}
				}
				return false
			},
		}

		if firstRound {
			prefix, _ := a.buildPromptPrefixWithRole(curCtx, sessionID, curAssistantID, curNodeID, curProjectDir, curPrompt, promptInjectState{}, true, true)
			var promptBody strings.Builder
			if resumeFrom != nil {
				if curThreadID != "" {
					promptBody.WriteString(fmt.Sprintf(
						"[后台任务「%s」原脉络续接]\n你刚才已完成该后台任务的上一阶段（原会话上下文与磁盘修改均已保留）。现在用户追加了以下补充/追问，请直接基于既有成果继续处理，不要重头重做已完成部分，完成后直接输出精炼、结构化的最终交付结果：\n\n%s",
						curMeta.Label, curPrompt,
					))
				} else {
					prevGoal := strings.TrimSpace(resumeFrom.UserText)
					if prevGoal == "" {
						prevGoal = curMeta.Label
					}
					prevOut := strings.TrimSpace(resumeFrom.LastDelivery)
					if prevOut == "" {
						prevOut = "（上轮未产出文本结论，请先核查目标磁盘/状态）"
					}
					promptBody.WriteString(fmt.Sprintf(
						"[后台任务「%s」原脉络续接（未捕获原引擎会话 ID，以下显式附上原任务目标与上轮交付结论供你无缝衔接）]\n- 原任务目标：%s\n- 上轮交付结论：%s\n\n[用户本次追加的补充/追问]\n请直接基于以上既有成果和当前磁盘状态继续处理，不要重头重做已完成部分，完成后直接输出精炼、结构化的最终交付结果：\n\n%s",
						curMeta.Label, truncateRunes(prevGoal, 800), truncateRunes(prevOut, 2400), curPrompt,
					))
				}
			} else {
				if recentBridge := handoff(recentCopy, ""); recentBridge != "" {
					promptBody.WriteString(recentBridge)
				}
				promptBody.WriteString(fmt.Sprintf("[后台委派任务：%s]\n请立即独立完成下面这项任务，完成后直接输出精炼、结构化、可直接向用户交付的结论（先给结论与关键数据/产物路径，避免冗长流水账）。\n\n%s", curMeta.Label, curPrompt))
			}
			t.prompt = prefix + promptBody.String()
		} else if curThreadID == "" {
			// 上一轮尚未捕获原生会话 ID 即被插话打断：必须重新带上角色前缀并保留原始目标，绝不静默丢上下文
			prefix, _ := a.buildPromptPrefixWithRole(curCtx, sessionID, curAssistantID, curNodeID, curProjectDir, curPrompt, promptInjectState{}, true, true)
			t.prompt = prefix + curPrompt
		} else {
			t.prompt = curPrompt
		}

		var result cliResult
		submitted := false
		if curCtx.Err() == nil {
			submitted = true
			result = engine.run(curCtx, t)
		}
		if curCtx.Err() != nil {
			result.err = context.Canceled
		}
		curCancel()

		if partTxt := strings.TrimSpace(extractPartsPlainText(result.parts)); partTxt != "" {
			lastPartialText = partTxt
		}

		// 持锁决策：是否有中途插话需要无缝续跑，还是彻底落盘交付唯一最终结果卡
		a.mu.Lock()
		rec := a.sessions[sessionID]
		var curSt *activeSubTurn
		if subs := a.subTurns[sessionID]; subs != nil {
			curSt = subs[taskID]
		}
		if curSt != nil && strings.TrimSpace(result.threadID) != "" {
			curSt.threadID = strings.TrimSpace(result.threadID)
		}

		if rec != nil && !rec.Archived && curSt != nil && len(curSt.pendingSteers) > 0 {
			batch := curSt.pendingSteers
			curSt.pendingSteers = nil
			curSt.steering = false
			curSt.steerCount++
			steerNum := curSt.steerCount

			var sb strings.Builder
			if !submitted {
				sb.WriteString("[原始后台任务要求（尚未开始执行，请与下方补充一并完成）]:\n")
				if strings.TrimSpace(origPrompt) != "" {
					sb.WriteString(origPrompt)
				} else {
					sb.WriteString(curPrompt)
				}
				sb.WriteString("\n\n")
			} else if curSt.threadID == "" {
				sb.WriteString("[原后台任务目标与已产出进展（未捕获原引擎会话 ID，以下显式附上上下文避免丢失进度）]:\n")
				if strings.TrimSpace(origPrompt) != "" {
					sb.WriteString("- 原任务要求：")
					sb.WriteString(truncateRunes(origPrompt, 800))
					sb.WriteByte('\n')
				}
				if lastPartialText != "" {
					sb.WriteString("- 已产出部分内容：")
					sb.WriteString(truncateRunes(lastPartialText, 1600))
					sb.WriteByte('\n')
				}
				sb.WriteByte('\n')
			}
			sb.WriteString(fmt.Sprintf("[你在执行后台任务「%s」中途收到了用户的补充/调整指令（你刚才已产生的上下文与磁盘修改均已保留，请立即采纳并接着完成，不要重头再来）]:\n", curSt.meta.Label))
			var briefParts []string
			for i, item := range batch {
				tStr := time.UnixMilli(item.enqueuedAt).Format("15:04:05")
				sb.WriteString(fmt.Sprintf("%d. (%s) %s\n", i+1, tStr, item.message))
				briefParts = append(briefParts, item.message)
				curSt.steerHistory = append(curSt.steerHistory, HubBackgroundTaskSteer{
					Message:    truncateRunes(item.message, 400),
					EnqueuedAt: item.enqueuedAt,
					Applied:    true,
				})
			}
			if len(curSt.steerHistory) > maxTaskDetailSteerHistory {
				curSt.steerHistory = curSt.steerHistory[len(curSt.steerHistory)-maxTaskDetailSteerHistory:]
			}

			if joined := strings.Join(briefParts, "；"); joined != "" {
				curSt.userText = truncateRunes(curSt.userText+" | 补充："+joined, 1200)
			}
			// 将插话切轮前已产出的工具/阶段进展沉淀进 priorParts，供实时详情抽屉完整查看前序轨迹
			prevRoundParts := result.parts
			if len(prevRoundParts) == 0 && curSt.msg != nil && len(curSt.msg.Parts) > 0 {
				prevRoundParts = curSt.msg.Parts
			}
			if len(prevRoundParts) > 0 {
				archived := finalizeToolPartStatuses(sanitizePartsForTaskDetail(prevRoundParts), "interrupted")
				curSt.priorParts = append(curSt.priorParts, archived...)
				if len(curSt.priorParts) > maxTaskDetailParts {
					curSt.priorParts = curSt.priorParts[len(curSt.priorParts)-maxTaskDetailParts:]
				}
			}
			nextCtx, nextCancel := context.WithCancel(context.Background())
			curSt.cancel = nextCancel
			if curSt.msg != nil {
				curSt.msg.Parts = []HubPart{}
			}
			nowMs := time.Now().UnixMilli()
			curSt.meta.LiveState = &HubLiveState{
				Kind:           "thinking",
				Title:          "Thinking",
				Detail:         fmt.Sprintf("已采纳补充（第 %d 次），继续执行中", steerNum),
				LastActivityAt: nowMs,
			}
			hasMain := a.turnDone[sessionID] != nil || a.activeTurns[sessionID] != nil
			busyStartedAt := a.earliestBusyStartedLocked(sessionID)
			activeTasks := a.activeTasksLocked(sessionID)
			queuedItems := a.queuedItemsLocked(sessionID)
			a.mu.Unlock()

			a.publishSSE("session.status", map[string]any{
				"sessionID":     sessionID,
				"busy":          hasMain,
				"busyStartedAt": busyStartedAt,
				"activeTasks":   activeTasks,
				"queuedItems":   queuedItems,
			})
			curCtx = nextCtx
			curCancel = nextCancel
			curPrompt = sb.String()
			firstRound = false
			continue
		}

		// 彻底收尾并交付唯一一张最终结果卡（finishSubTurnLocked 内部负责释放 a.mu）
		finalErr = a.finishSubTurnLocked(t, result)
		return
	}
}

func (a *CLIHub) setActiveTurn(sessionID string, msg *HubMessage) {
	if msg == nil {
		return
	}
	var obs voiceTurnObserver
	var taskID string
	a.mu.Lock()
	obs = a.voiceObs
	if active := a.activeTurns[sessionID]; active != nil && active.ID == msg.ID {
		active.Parts = msg.Parts
		if msg.Model != nil {
			active.Model = msg.Model
		}
		taskID = "main"
	} else {
		for tid, st := range a.subTurns[sessionID] {
			if st != nil && st.msg != nil && st.msg.ID == msg.ID {
				st.msg.Parts = msg.Parts
				if msg.Model != nil {
					st.msg.Model = msg.Model
				}
				taskID = tid
				break
			}
		}
	}
	a.mu.Unlock()
	if obs != nil && taskID != "" {
		obs.OnVoiceTurnProgress(sessionID, taskID, msg.ID, msg.Parts)
	}
}

// setTurnLiveState 更新当前运行轮次的真实等待/执行态势，并在状态发生变化时轻量广播给全端
func (a *CLIHub) setTurnLiveState(sessionID, assistantMsgID string, st *HubLiveState, broadcast bool) {
	if sessionID == "" || assistantMsgID == "" {
		return
	}
	var shouldBroadcast bool
	var hasMain bool
	var busyStartedAt int64
	var activeTasks []HubActiveTask
	var queuedItems []HubQueuedPrompt

	a.mu.Lock()
	var target *HubActiveTask
	if meta := a.mainTurnMeta[sessionID]; meta != nil && meta.AssistantMessageID == assistantMsgID {
		target = meta
	} else {
		for _, sub := range a.subTurns[sessionID] {
			if sub != nil && sub.meta.AssistantMessageID == assistantMsgID {
				target = &sub.meta
				break
			}
		}
	}
	if target != nil && !hubLiveStateEqual(target.LiveState, st) {
		prev := target.LiveState
		target.LiveState = cloneHubLiveState(st)
		a.checkpointLocked(sessionID, assistantMsgID, prev, st)
		if broadcast {
			shouldBroadcast = true
			hasMain = a.turnDone[sessionID] != nil || a.activeTurns[sessionID] != nil
			busyStartedAt = a.earliestBusyStartedLocked(sessionID)
			activeTasks = a.activeTasksLocked(sessionID)
			queuedItems = a.queuedItemsLocked(sessionID)
		}
	}
	a.mu.Unlock()

	if shouldBroadcast {
		a.publishSSE("session.status", map[string]any{
			"sessionID":     sessionID,
			"busy":          hasMain,
			"busyStartedAt": busyStartedAt,
			"activeTasks":   activeTasks,
			"queuedItems":   queuedItems,
		})
	}
}

func (a *CLIHub) finishTurn(t *cliTurn, result cliResult, next promptInjectState, digestCursor uint64) error {
	id := t.sessionID
	a.mu.Lock()
	rec := a.sessions[id]
	err := result.err
	delete(a.lastCheckpoint, t.assistantID)
	wasSteered := a.steering[id]
	if wasSteered {
		delete(a.steering, id)
	}
	var worklogAssistantID, worklogAnswer string
	var voiceRawAnswer string
	var boundAstID string
	var obs voiceTurnObserver
	var coalescedBatch []*queuedPromptItem
	obs = a.voiceObs
	if rec == nil || a.activeTurns[id] == nil {
		err = context.Canceled
	} else {
		boundAstID = rec.AssistantID
		_ = a.ensureMessagesLoadedLocked(rec)
		now := time.Now().UnixMilli()
		var savedAssistant HubMessage
		var toInsert []HubMessage
		if len(result.parts) > 0 {
			voiceRawAnswer = extractPartsPlainText(result.parts)
			cleanedParts := capPartsForPersist(cleanVoiceTagsForDisplay(result.parts))
			savedAssistant = HubMessage{
				ID:           t.assistantID,
				Role:         "assistant",
				CreatedAt:    now,
				Model:        t.model,
				Parts:        cleanedParts,
				ReplyToID:    t.replyToID,
				ReplyPreview: t.replyPreview,
			}
			toInsert = append(toInsert, savedAssistant)
		}
		if err != nil {
			// 若是用户主动点击「立即插话」触发的平滑切换，不向聊天流写入红字报错卡片
			if !(wasSteered && errors.Is(err, context.Canceled)) {
				note := err.Error()
				if errors.Is(err, context.Canceled) {
					note = "已中止生成"
				}
				toInsert = append(toInsert, HubMessage{
					ID:        newSessionID(),
					Role:      "error",
					CreatedAt: now,
					Text:      note,
				})
			}
		} else {
			rec.PendingForkContext = ""
			rec.consumeDigests(digestCursor)
			rec.LastEngine = t.model.ProviderID
			rec.InjectedAgentKey, rec.InjectedAgentTurns = next.agentKey, next.agentTurns
			rec.InjectedSkillsKey, rec.InjectedSkillsTurns = next.skillsKey, next.skillsTurns
			rec.InjectedAssistantKey, rec.InjectedAssistantTurns = next.assistantKey, next.assistantTurns
			if rec.AssistantID != "" {
				worklogAssistantID = rec.AssistantID
				worklogAnswer = extractMessagePlainText(savedAssistant)
			}
		}
		// 将本轮结果精准插在忙时排队的新用户消息之前，彻底避免旧回复落到新问题下面造成错位
		insIdx := a.insertBeforeQueuedIdxLocked(rec, id)
		if len(toInsert) > 0 {
			nextMsgs := make([]HubMessage, 0, len(rec.Messages)+len(toInsert))
			nextMsgs = append(nextMsgs, rec.Messages[:insIdx]...)
			nextMsgs = append(nextMsgs, toInsert...)
			nextMsgs = append(nextMsgs, rec.Messages[insIdx:]...)
			rec.Messages = nextMsgs
		}
		if result.threadID != "" {
			if rec.Threads == nil {
				rec.Threads = make(map[string]engineThread)
			}
			th := rec.Threads[t.model.ProviderID]
			th.ID = result.threadID
			if err == nil || wasSteered {
				if savedAssistant.ID != "" {
					th.Through = savedAssistant.ID
				} else if insIdx > 0 {
					th.Through = rec.Messages[insIdx-1].ID
				}
			}
			rec.Threads[t.model.ProviderID] = th
			if t.model.ProviderID == "agy" {
				rec.AGYConversationID = th.ID
			}
		}
		rec.Busy = false
		rec.BusyStartedAt = 0
		rec.UpdatedAt = now
	}

	delete(a.activeTurns, id)
	delete(a.mainTurnMeta, id)
	delete(a.cancels, id)
	if rec != nil {
		// 若主线忙碌期间收到默认插话或队列补充消息，提前取出并在落盘前保持 Busy=true，避免中间出现 1ms 的虚假空闲窗口
		if !rec.Archived && (!errors.Is(err, context.Canceled) || wasSteered) && len(a.queuedTurns[id]) > 0 {
			coalescedBatch = a.queuedTurns[id]
			if wasSteered && t.unsubmitted != nil {
				coalescedBatch = append([]*queuedPromptItem{t.unsubmitted}, coalescedBatch...)
			}
			delete(a.queuedTurns, id)
			rec.Busy = true
			if rec.BusyStartedAt == 0 {
				rec.BusyStartedAt = time.Now().UnixMilli()
			}
		}
		// 合批时由下一轮启动一次性落盘，消除中间「无任务、无队列」的空快照。
		if len(coalescedBatch) == 0 {
			if saveErr := a.saveLocked(rec); saveErr != nil {
				err = errors.Join(err, fmt.Errorf("本轮会话落盘失败: %w", saveErr))
			}
		}
	}
	activeTasks := a.activeTasksLocked(id)
	queuedItems := a.queuedItemsLocked(id)

	event := "session.execution.succeeded"
	data := map[string]any{
		"sessionID":          id,
		"assistantMessageID": t.assistantID,
		"taskID":             "main",
		"parallel":           false,
		"hasCoalescedNext":   len(coalescedBatch) > 0,
		"activeTasks":        activeTasks,
		"queuedItems":        queuedItems,
	}
	if errors.Is(err, context.Canceled) && !wasSteered {
		event = "session.execution.interrupted"
	} else if err != nil && !wasSteered {
		event = "session.execution.failed"
		data["error"] = err.Error()
	}
	a.publishSSE(event, data)
	if len(coalescedBatch) > 0 {
		a.publishSSE("session.queue.changed", map[string]any{
			"sessionID":   id,
			"queuedItems": queuedItems,
			"activeTasks": activeTasks,
		})
	}
	if done := a.turnDone[id]; done != nil {
		close(done)
		delete(a.turnDone, id)
	}
	if len(coalescedBatch) > 0 {
		if nextErr := a.startCoalescedBatchLocked(rec, coalescedBatch, wasSteered); nextErr != nil {
			err = nextErr
		}
	} else {
		a.mu.Unlock()
	}

	if worklogAssistantID != "" && a.assistants != nil && strings.TrimSpace(worklogAnswer) != "" {
		go a.assistants.AppendWorklog(worklogAssistantID, id, t.userText, worklogAnswer, false)
	}
	if obs != nil {
		go obs.OnVoiceTurnFinished(id, boundAstID, "main", t.taskLabel, t.assistantID, t.replyToID, voiceRawAnswer, err, wasSteered)
	}
	return err
}

// finishSubTurnLocked 在调用方已持有 a.mu 的前提下完成后台任务最终交付、记录近期完成缓存、清理活跃表并释放 a.mu。
func (a *CLIHub) finishSubTurnLocked(t *cliTurn, result cliResult) error {
	id := t.sessionID
	taskID := t.taskID
	obs := a.voiceObs
	delete(a.lastCheckpoint, t.assistantID)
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
	var voiceRawAnswer string
	var boundAstID string
	var deliveredMsg *HubMessage
	var lastDelivery string
	now := time.Now().UnixMilli()

	status := "succeeded"
	if rec == nil || st == nil {
		err = context.Canceled
		status = "interrupted"
	} else {
		boundAstID = rec.AssistantID
		_ = a.ensureMessagesLoadedLocked(rec)
		var savedAssistant HubMessage
		if err == nil && len(result.parts) == 0 {
			err = errors.New("后台没有返回交付内容")
		}
		if len(result.parts) > 0 && !errors.Is(err, context.Canceled) {
			voiceRawAnswer = extractPartsPlainText(result.parts)
			cleanedParts := capPartsForPersist(cleanVoiceTagsForDisplay(result.parts))
			savedAssistant = HubMessage{
				ID:        t.assistantID,
				Role:      "assistant",
				CreatedAt: now,
				Model:     t.model,
				Parts:     cleanedParts,
				TaskID:    taskID,
				TaskLabel: t.taskLabel,
			}
			rec.Messages = append(rec.Messages, savedAssistant)
			cp := cloneHubMessage(&savedAssistant)
			deliveredMsg = &cp
			lastDelivery = extractMessagePlainText(savedAssistant)
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				status = "interrupted"
			} else {
				status = "failed"
			}
			note := fmt.Sprintf("后台任务「%s」执行失败：%s", t.taskLabel, err.Error())
			if errors.Is(err, context.Canceled) {
				note = fmt.Sprintf("已取消后台任务「%s」", t.taskLabel)
			}
			errMsg := HubMessage{
				ID:        newSessionID(),
				Role:      "error",
				CreatedAt: now,
				Text:      note,
				TaskID:    taskID,
				TaskLabel: t.taskLabel,
			}
			rec.Messages = append(rec.Messages, errMsg)
			rec.addDigest(truncateRunes(note, 360))
			cp := errMsg
			deliveredMsg = &cp
			if lastDelivery == "" {
				lastDelivery = note
			}
		} else {
			ansText := lastDelivery
			if ansText != "" {
				digest := fmt.Sprintf("(%s) 后台任务「%s」已完成 → 结论：%s",
					time.Now().Format("15:04"),
					t.taskLabel,
					truncateRunes(strings.Join(strings.Fields(ansText), " "), 360),
				)
				rec.addDigest(digest)
				if rec.AssistantID != "" {
					worklogAssistantID = rec.AssistantID
					worklogAnswer = ansText
				}
			}
		}

		// 将本次已完成后台任务的纯轻量元数据存入近期完成缓存（零常驻进程，支持用户随后按原脉络追问续接与详情查看）
		finalThreadID := strings.TrimSpace(result.threadID)
		if finalThreadID == "" {
			finalThreadID = strings.TrimSpace(st.threadID)
		}
		providerID := st.providerID
		if providerID == "" && t.model != nil {
			providerID = t.model.ProviderID
		}
		deliveredMsgID := savedAssistant.ID
		if deliveredMsgID == "" && deliveredMsg != nil {
			deliveredMsgID = deliveredMsg.ID
		}
		var combinedParts []HubPart
		if len(st.priorParts) > 0 {
			combinedParts = append(combinedParts, st.priorParts...)
		}
		if len(savedAssistant.Parts) > 0 {
			combinedParts = append(combinedParts, savedAssistant.Parts...)
		} else if len(result.parts) > 0 {
			combinedParts = append(combinedParts, cleanVoiceTagsForDisplay(result.parts)...)
		} else if st.msg != nil && len(st.msg.Parts) > 0 {
			combinedParts = append(combinedParts, st.msg.Parts...)
		}
		termToolStatus := "completed"
		if status == "interrupted" {
			termToolStatus = "interrupted"
		} else if status == "failed" {
			termToolStatus = "error"
		}
		combinedParts = finalizeToolPartStatuses(combinedParts, termToolStatus)

		a.recordFinishedSubTurnLocked(id, &finishedSubTurn{
			TaskID:        taskID,
			SessionID:     id,
			AssistantID:   st.assistantID,
			MessageID:     deliveredMsgID,
			Label:         t.taskLabel,
			NodeID:        st.nodeID,
			ProjectDir:    st.projectDir,
			Model:         st.model,
			ProviderID:    providerID,
			ThreadID:      finalThreadID,
			Status:        status,
			StartedAt:     st.meta.StartedAt,
			FinishedAt:    now,
			LastDelivery:  truncateRunes(lastDelivery, 4000),
			InitialPrompt: truncateRunes(firstNonEmptyString(st.displayPrompt, st.initialPrompt), 1200),
			UserText:      truncateRunes(st.userText, 1200),
			SteerHistory:  cloneBgSteers(st.steerHistory),
			LastParts:     combinedParts,
		})

		rec.UpdatedAt = now
		if saveErr := a.saveLocked(rec); saveErr != nil && err == nil {
			err = fmt.Errorf("后台任务落盘失败: %w", saveErr)
			status = "failed"
		}
	}

	activeTasks := a.activeTasksLocked(id)
	queuedItems := a.queuedItemsLocked(id)
	if errors.Is(err, context.Canceled) {
		status = "interrupted"
	} else if err != nil {
		status = "failed"
	}
	payload := map[string]any{
		"sessionID":   id,
		"taskID":      taskID,
		"taskLabel":   t.taskLabel,
		"status":      status,
		"activeTasks": activeTasks,
		"queuedItems": queuedItems,
	}
	if deliveredMsg != nil {
		payload["message"] = deliveredMsg
	}
	a.publishSSE("session.task.finished", payload)
	if st != nil && st.done != nil {
		close(st.done)
	}
	a.mu.Unlock()

	if worklogAssistantID != "" && a.assistants != nil && strings.TrimSpace(worklogAnswer) != "" {
		go a.assistants.AppendWorklog(worklogAssistantID, id, t.userText, worklogAnswer, true)
	}
	if obs != nil {
		go obs.OnVoiceTurnFinished(id, boundAstID, taskID, t.taskLabel, t.assistantID, "", voiceRawAnswer, err, false)
	}
	return err
}

// CancelTask 中止指定会话中的单条任务（taskID="main" 中止主线，其他值仅中止对应的后台派发任务，互不影响）。
func (a *CLIHub) CancelTask(ctx context.Context, id, taskID string) error {
	return a.cancelTaskIfCurrent(id, taskID, "")
}

func (a *CLIHub) cancelTaskIfCurrent(id, taskID, expectedMessageID string) error {
	taskID = strings.TrimSpace(taskID)
	a.mu.Lock()
	var cancelFn context.CancelFunc
	if taskID == "" || taskID == "main" {
		if meta := a.mainTurnMeta[id]; expectedMessageID == "" || meta != nil && meta.AssistantMessageID == expectedMessageID {
			cancelFn = a.cancels[id]
		}
	} else if subs := a.subTurns[id]; subs != nil {
		if st := subs[taskID]; st != nil && (expectedMessageID == "" || st.meta.AssistantMessageID == expectedMessageID) {
			// 明确主动取消时清空挂起的插话补充队列，防止被误当作插话续跑
			st.steering = false
			st.pendingSteers = nil
			cancelFn = st.cancel
		}
	}
	a.mu.Unlock()
	if cancelFn == nil {
		return errors.New("任务已结束或不存在，未取消")
	}
	cancelFn()
	return nil
}

// CancelQueuedPrompt 取消待合批收件箱中的某条指令。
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
		return fmt.Errorf("未找到待处理项: %s", queueID)
	}
	removed := q[idx]
	nextQ := append(q[:idx:idx], q[idx+1:]...)
	if len(nextQ) == 0 {
		delete(a.queuedTurns, id)
	} else {
		a.queuedTurns[id] = nextQ
	}
	if rec := a.sessions[id]; rec != nil {
		if err := a.saveLocked(rec); err != nil {
			a.queuedTurns[id] = q
			a.mu.Unlock()
			return err
		}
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

// SteerQueued 立即插话：优雅结束当前主线轮次（保留已落盘进展与上下文），并把排队中的补充消息立刻合并喂给同一个会话续跑。
func (a *CLIHub) SteerQueued(ctx context.Context, id string) error {
	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return fmt.Errorf("会话不存在: %s", id)
	}
	queued := a.queuedTurns[id]
	if len(queued) == 0 {
		a.mu.Unlock()
		return errors.New("当前没有等待处理的补充消息")
	}
	done := a.turnDone[id]
	cancelFn := a.cancels[id]
	if done == nil {
		if rec.Archived {
			a.mu.Unlock()
			return errors.New("对话已归档")
		}
		delete(a.queuedTurns, id)
		return a.startCoalescedBatchLocked(rec, queued, true)
	}
	a.steering[id] = true
	a.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	select {
	case <-done:
		return nil
	case <-time.After(5 * time.Second):
		return errors.New("正在切换并采纳补充消息，请稍候")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Interrupt 仅中止当前主线并清空待合批缓冲，不影响独立后台任务。
func (a *CLIHub) Interrupt(ctx context.Context, id string) error {
	a.mu.Lock()
	cancelFn := a.cancels[id]
	hadQueue := len(a.queuedTurns[id]) > 0
	if hadQueue {
		q := a.queuedTurns[id]
		delete(a.queuedTurns, id)
		if rec := a.sessions[id]; rec != nil {
			if err := a.saveLocked(rec); err != nil {
				a.queuedTurns[id] = q
				a.mu.Unlock()
				return err
			}
		}
	}
	activeTasks := a.activeTasksLocked(id)
	a.mu.Unlock()
	if cancelFn != nil {
		cancelFn()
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

func (r *cliSessionRecord) addDigest(note string) {
	r.digestSerial++
	r.PendingParallelDigest = append(r.PendingParallelDigest, note)
	if n := len(r.PendingParallelDigest); n > maxPendingParallelDigests {
		r.PendingParallelDigest = r.PendingParallelDigest[n-maxPendingParallelDigests:]
	}
}

func (r *cliSessionRecord) consumeDigests(cursor uint64) {
	n := len(r.PendingParallelDigest)
	if delta := r.digestSerial - cursor; delta < uint64(n) {
		r.PendingParallelDigest = r.PendingParallelDigest[n-int(delta):]
	}
}
