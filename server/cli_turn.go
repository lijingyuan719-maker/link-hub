package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

type turnRequest struct {
	text       string
	images     []PromptImage
	model      *ModelRef
	interrupt  bool
	background bool
}

type turnReceipt struct {
	userMessageID string
	done          <-chan error
}

// 调度器按本轮回执等待终态，不靠易丢的界面事件或会话最后一条消息推断。
type turnStarter interface {
	startTurn(context.Context, string, turnRequest) (turnReceipt, error)
}

type cliTurn struct {
	hub                    *CLIHub
	sessionID, assistantID string
	threadID, prompt       string
	model                  *ModelRef
	images                 []PromptImage
}

type cliResult struct {
	threadID string
	parts    []HubPart
	err      error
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
	text, images := req.text, req.images
	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return receipt, fmt.Errorf("会话不存在: %s", id)
	}
	if done := a.turnDone[id]; done != nil {
		if !req.interrupt || req.background {
			a.mu.Unlock()
			return receipt, errors.New("该会话正在执行，未打断原任务")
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
	var bridge string
	if pendingFork == "" && (thread.ID == "" || rec.LastEngine != provider) {
		bridge = handoff(rec.Messages, thread.Through)
	}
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

	if err := a.saveLocked(rec); err != nil {
		*rec = old
		a.mu.Unlock()
		return receipt, err
	}
	turnCtx, cancel := context.WithCancel(context.Background())
	a.cancels[id] = cancel
	a.turnDone[id] = doneCh
	a.activeTurns[id] = &HubMessage{
		ID:        assistantMsgID,
		Role:      "assistant",
		CreatedAt: now,
		Model:     useModel,
		Parts:     []HubPart{},
	}
	msgCount := len(rec.Messages)
	a.mu.Unlock()

	if unhid {
		a.publishSSE("session.list.changed", map[string]any{"sessionID": id, "action": "unhidden"})
	}

	// 立刻向所有已连接设备广播本条用户消息，保证跨端 0ms 同步呈现
	a.publishSSE("session.user.message", map[string]any{
		"sessionID":          id,
		"message":            userMsg,
		"assistantMessageID": assistantMsgID,
		"busyStartedAt":      now,
		"messageCount":       msgCount,
	})

	resultCh := make(chan error, 1)
	t := &cliTurn{hub: a, sessionID: id, assistantID: assistantMsgID, threadID: thread.ID, model: useModel, images: images}
	go func() {
		defer cancel()
		a.publishSSE("session.execution.started", map[string]any{"sessionID": id, "busyStartedAt": now, "assistantMessageID": assistantMsgID})
		prefix, nextInject := a.buildPromptPrefix(turnCtx, id, boundAssistantID, nodeID, projectDir, text, prevInject, forceFullRefresh)
		var promptBody strings.Builder
		if pendingFork != "" {
			promptBody.WriteString(pendingFork)
			promptBody.WriteString("\n\n")
		}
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

		t.prompt = bridge + prefix + promptBody.String()
		var result cliResult
		if turnCtx.Err() == nil {
			result = engine.run(turnCtx, t)
		}
		if turnCtx.Err() != nil {
			result.err = context.Canceled
		}
		err := a.finishTurn(t, result, nextInject)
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
	return turnReceipt{userMessageID: userMsg.ID, done: resultCh}, nil
}

func (a *CLIHub) setActiveTurn(sessionID string, msg *HubMessage) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if active := a.activeTurns[sessionID]; active != nil && active.ID == msg.ID {
		a.activeTurns[sessionID] = msg
	}
}

func (a *CLIHub) finishTurn(t *cliTurn, result cliResult, next promptInjectState) error {
	id := t.sessionID
	a.mu.Lock()
	rec := a.sessions[id]
	err := result.err
	if rec == nil || a.activeTurns[id] == nil {
		err = context.Canceled
	} else {
		now := time.Now().UnixMilli()
		if len(result.parts) > 0 {
			rec.Messages = append(rec.Messages, HubMessage{ID: t.assistantID, Role: "assistant", CreatedAt: now, Model: t.model, Parts: result.parts})
		}
		if err != nil {
			note := err.Error()
			if errors.Is(err, context.Canceled) {
				note = "已中止生成"
			}
			rec.Messages = append(rec.Messages, HubMessage{ID: newSessionID(), Role: "error", CreatedAt: now, Text: note})
		} else {
			rec.PendingForkContext = ""
			rec.LastEngine = t.model.ProviderID
			rec.InjectedAgentKey, rec.InjectedAgentTurns = next.agentKey, next.agentTurns
			rec.InjectedSkillsKey, rec.InjectedSkillsTurns = next.skillsKey, next.skillsTurns
			rec.InjectedAssistantKey, rec.InjectedAssistantTurns = next.assistantKey, next.assistantTurns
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
		rec.Busy = false
		rec.BusyStartedAt = 0
		rec.UpdatedAt = now
		if saveErr := a.saveLocked(rec); saveErr != nil {
			err = fmt.Errorf("本轮会话落盘失败: %w", saveErr)
		}
	}
	delete(a.activeTurns, id)
	delete(a.cancels, id)
	event := "session.execution.succeeded"
	data := map[string]any{"sessionID": id, "assistantMessageID": t.assistantID}
	if errors.Is(err, context.Canceled) {
		event = "session.execution.interrupted"
	} else if err != nil {
		event = "session.execution.failed"
		data["error"] = err.Error()
	}
	a.publishSSE(event, data)
	close(a.turnDone[id])
	delete(a.turnDone, id)
	a.mu.Unlock()
	return err
}

func (a *CLIHub) Interrupt(ctx context.Context, id string) error {
	a.mu.Lock()
	if cancel := a.cancels[id]; cancel != nil {
		cancel()
	}
	a.mu.Unlock()
	return nil
}
