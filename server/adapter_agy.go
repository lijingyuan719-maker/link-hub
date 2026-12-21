package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// 空闲 agy 常驻池上限：仅保留 1 个最热窗口秒响、空闲超 5 分钟回收，腾出约 200~350 MiB 给活跃并发任务
	agyMaxIdleWorkers = 1
	agyIdleWorkerTTL  = 5 * time.Minute
)

// agyRuntime 只负责 Antigravity 的进程、流式协议、模型与配额。
type agyRuntime struct {
	mu               sync.Mutex
	agyBin           string
	workspaceDir     string
	proxyURL         string
	workers          map[string]*agyWorker
	modelsMu         sync.Mutex
	cachedModels     []HubModel
	modelsFetched    time.Time
	modelsRefreshing bool

	quotaMu         sync.Mutex
	cachedQuota     *HubQuota
	quotaFetched    time.Time
	quotaRefreshing bool
}

type agyWorker struct {
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	lines    chan string
	done     chan struct{}
	cancel   context.CancelFunc
	convID   string
	modelID  string
	lastUsed time.Time
	busy     bool
	errMu    sync.Mutex
	stderr   strings.Builder
}

func (w *agyWorker) isAlive() bool {
	if w == nil {
		return false
	}
	select {
	case <-w.done:
		return false
	default:
		return true
	}
}

func (w *agyWorker) close() {
	if w == nil {
		return
	}
	if w.stdin != nil {
		_ = w.stdin.Close()
	}
	if w.cancel != nil {
		w.cancel()
	}
}

func (w *agyWorker) stderrText() string {
	w.errMu.Lock()
	defer w.errMu.Unlock()
	return strings.TrimSpace(w.stderr.String())
}

func NewAGYAdapter(agyBin, workspaceDir, proxyURL, chatsDir string, nodes *NodeManager) *CLIHub {
	agy := &agyRuntime{agyBin: agyBin, workspaceDir: workspaceDir, proxyURL: strings.TrimSpace(proxyURL), workers: make(map[string]*agyWorker)}
	go agy.reapIdleWorkers()
	return newCLIHub("agy", agy, workspaceDir, chatsDir, nodes)
}
func (a *agyRuntime) discard(id string) {
	prefix := id + "#"
	var toClose []*agyWorker
	a.mu.Lock()
	for k, w := range a.workers {
		if k == id || strings.HasPrefix(k, prefix) {
			if w != nil {
				toClose = append(toClose, w)
			}
			delete(a.workers, k)
		}
	}
	a.mu.Unlock()
	for _, w := range toClose {
		w.close()
	}
}

// discardWorker 仅关闭并移除指定 workerKey 对应的单个常驻进程，不影响同一会话的其他并发任务。
func (a *agyRuntime) discardWorker(workerKey string) {
	workerKey = strings.TrimSpace(workerKey)
	if workerKey == "" {
		return
	}
	a.mu.Lock()
	w := a.workers[workerKey]
	if w != nil {
		delete(a.workers, workerKey)
	}
	a.mu.Unlock()
	if w != nil {
		w.close()
	}
}
func (a *agyRuntime) warm(id string, model *ModelRef) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	w := a.workers[id]
	return w != nil && w.isAlive() && w.modelID == model.ID
}

// evictIdleWorkersLocked 在持有 a.mu 的前提下清理已退出进程，并按最近活跃时间从旧到新回收超出 maxKeep 的空闲进程。
// 返回待在锁外关闭的进程切片及本次被回收的存活空闲进程数量。
func (a *agyRuntime) evictIdleWorkersLocked(maxKeep int) ([]*agyWorker, int) {
	if maxKeep < 0 {
		maxKeep = 0
	}
	var toClose []*agyWorker
	type idleEntry struct {
		sid      string
		lastUsed time.Time
		w        *agyWorker
	}
	var idles []idleEntry
	for sid, w := range a.workers {
		if w == nil || !w.isAlive() {
			if w != nil {
				toClose = append(toClose, w)
			}
			delete(a.workers, sid)
			continue
		}
		if !w.busy {
			idles = append(idles, idleEntry{sid: sid, lastUsed: w.lastUsed, w: w})
		}
	}
	liveEvicted := 0
	if len(idles) > maxKeep {
		sort.Slice(idles, func(i, j int) bool {
			if !idles[i].lastUsed.Equal(idles[j].lastUsed) {
				return idles[i].lastUsed.Before(idles[j].lastUsed)
			}
			return idles[i].sid < idles[j].sid
		})
		drop := len(idles) - maxKeep
		for i := 0; i < drop; i++ {
			toClose = append(toClose, idles[i].w)
			delete(a.workers, idles[i].sid)
			liveEvicted++
		}
	}
	return toClose, liveEvicted
}

// EvictIdleWorkers 主动回收空闲常驻 agy 进程，仅保留最近活跃的 maxKeep 个（传 0 回收全部空闲进程），不中断运行中任务。
func (a *agyRuntime) EvictIdleWorkers(maxKeep int) int {
	a.mu.Lock()
	toClose, liveEvicted := a.evictIdleWorkersLocked(maxKeep)
	a.mu.Unlock()
	for _, w := range toClose {
		w.close()
	}
	return liveEvicted
}

func (a *agyRuntime) reapIdleWorkers() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		cutoff := time.Now().Add(-agyIdleWorkerTTL)
		var toClose []*agyWorker
		a.mu.Lock()
		for sid, w := range a.workers {
			if !w.isAlive() || (!w.busy && w.lastUsed.Before(cutoff)) {
				toClose = append(toClose, w)
				delete(a.workers, sid)
			}
		}
		extra, _ := a.evictIdleWorkersLocked(agyMaxIdleWorkers)
		toClose = append(toClose, extra...)
		a.mu.Unlock()
		for _, w := range toClose {
			w.close()
		}
	}
}

func (a *agyRuntime) cmdEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+6)
	for _, e := range env {
		up := strings.ToUpper(e)
		if strings.HasPrefix(up, "HTTP_PROXY=") ||
			strings.HasPrefix(up, "HTTPS_PROXY=") ||
			strings.HasPrefix(up, "ALL_PROXY=") ||
			strings.HasPrefix(up, "NO_PROXY=") {
			continue
		}
		out = append(out, e)
	}
	if a.proxyURL != "" {
		out = append(out,
			"HTTP_PROXY="+a.proxyURL,
			"HTTPS_PROXY="+a.proxyURL,
			"ALL_PROXY="+a.proxyURL,
			"http_proxy="+a.proxyURL,
			"https_proxy="+a.proxyURL,
			"all_proxy="+a.proxyURL,
			"NO_PROXY=127.0.0.1,localhost",
			"no_proxy=127.0.0.1,localhost",
		)
	}
	return out
}

// pickFastTitleModel 优先选取轻量低思考档位模型用于快速生成会话标题
func (a *agyRuntime) pickFastTitleModel(fallback *ModelRef) string {
	a.modelsMu.Lock()
	models := make([]HubModel, len(a.cachedModels))
	copy(models, a.cachedModels)
	a.modelsMu.Unlock()

	for _, prefer := range []string{"hydrogen-low", "flash", "-low"} {
		for _, m := range models {
			idLower := strings.ToLower(m.ID)
			if strings.Contains(idLower, prefer) && !strings.Contains(idLower, "claude") {
				return m.ID
			}
		}
	}
	if len(models) > 0 {
		return models[0].ID
	}
	if fallback != nil && strings.TrimSpace(fallback.ID) != "" {
		return fallback.ID
	}
	return ""
}

func (a *agyRuntime) title(ctx context.Context, prompt string, fallbackModel *ModelRef) (string, error) {
	modelID := a.pickFastTitleModel(fallbackModel)
	tctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	// agy 的 --print 参数需要紧跟 prompt（--print=...），否则会吞掉紧随其后的布尔开关参数
	args := []string{
		"--disable-slash-commands",
		"--output-format", "text",
		"--effort", "low",
	}
	if modelID != "" {
		args = append(args, "--model", modelID)
	}
	args = append(args, "--print="+prompt)
	cmd := exec.CommandContext(tctx, a.agyBin, args...)
	cmd.Dir = a.workspaceDir
	cmd.Env = a.cmdEnv()
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf
	if err := cmd.Run(); err != nil {
		errDetail := strings.TrimSpace(stderrBuf.String())
		if errDetail == "" {
			errDetail = strings.TrimSpace(stdoutBuf.String())
		}
		return "", fmt.Errorf("生成智能标题失败: %v (%s)", err, truncateRunes(errDetail, 160))
	}

	return stdoutBuf.String(), nil
}
func (a *agyRuntime) startWorker(convID, modelID string) (*agyWorker, error) {
	wctx, wcancel := context.WithCancel(context.Background())
	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--dangerously-skip-permissions",
	}
	if convID != "" {
		args = append(args, "--conversation", convID)
	}
	if modelID != "" {
		args = append(args, "--model", modelID)
	}
	cmd := exec.CommandContext(wctx, a.agyBin, args...)
	cmd.Dir = a.workspaceDir
	cmd.Env = a.cmdEnv()

	stdin, err := cmd.StdinPipe()
	if err != nil {
		wcancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		wcancel()
		return nil, err
	}

	w := &agyWorker{
		cmd:      cmd,
		stdin:    stdin,
		lines:    make(chan string, 128),
		done:     make(chan struct{}),
		cancel:   wcancel,
		convID:   convID,
		modelID:  modelID,
		lastUsed: time.Now(),
	}
	cmd.Stderr = &workerStderrWriter{w: w}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		wcancel()
		return nil, err
	}

	go func() {
		defer close(w.lines)
		defer close(w.done)
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
		for sc.Scan() {
			select {
			case w.lines <- sc.Text():
			case <-wctx.Done():
				_ = cmd.Wait()
				return
			}
		}
		_ = cmd.Wait()
	}()
	return w, nil
}

type workerStderrWriter struct {
	w *agyWorker
}

func (s *workerStderrWriter) Write(p []byte) (int, error) {
	s.w.errMu.Lock()
	if s.w.stderr.Len() < 64*1024 {
		s.w.stderr.Write(p)
	}
	s.w.errMu.Unlock()
	return len(p), nil
}

func (a *agyRuntime) acquireWorker(sessionID, convID, modelID string) (*agyWorker, error) {
	var stale *agyWorker
	var evictList []*agyWorker

	a.mu.Lock()
	if cur, ok := a.workers[sessionID]; ok {
		if cur.isAlive() && cur.modelID == modelID && (convID == "" || cur.convID == convID) {
			cur.busy = true
			cur.lastUsed = time.Now()
			a.mu.Unlock()
			return cur, nil
		}
		stale = cur
		delete(a.workers, sessionID)
	}
	// 空闲热进程池收紧至 agyMaxIdleWorkers（默认 1 个），仅保留最热主窗口秒响，腾出内存给活跃并发子任务
	evictList, _ = a.evictIdleWorkersLocked(agyMaxIdleWorkers)
	a.mu.Unlock()

	if stale != nil {
		stale.close()
	}
	for _, ew := range evictList {
		ew.close()
	}

	w, err := a.startWorker(convID, modelID)
	if err != nil {
		return nil, err
	}
	w.busy = true
	a.mu.Lock()
	a.workers[sessionID] = w
	a.mu.Unlock()
	return w, nil
}

func (a *agyRuntime) run(ctx context.Context, t *cliTurn) cliResult {
	sessionID, convID, assistantMsgID, model, fullPrompt := t.sessionID, t.threadID, t.assistantID, t.model, t.prompt
	workerKey := strings.TrimSpace(t.workerKey)
	if workerKey == "" {
		workerKey = sessionID
	}
	ephemeral := t.ephemeral
	var w *agyWorker
	var turnCompletedCleanly bool
	defer func() {
		keepAlive := !ephemeral
		if !keepAlive && turnCompletedCleanly && t.shouldKeepWorker != nil && t.shouldKeepWorker() {
			keepAlive = true
		}
		shouldClose := !keepAlive || !turnCompletedCleanly
		var extraEvict []*agyWorker
		a.mu.Lock()
		if w != nil {
			w.busy = false
			w.lastUsed = time.Now()
			if shouldClose || !w.isAlive() {
				if a.workers[workerKey] == w {
					delete(a.workers, workerKey)
				}
			} else {
				// 归还空闲热池时同步收紧上限，确保稳态下仅保留最热的 agyMaxIdleWorkers 个空闲进程
				extraEvict, _ = a.evictIdleWorkersLocked(agyMaxIdleWorkers)
			}
		}

		a.mu.Unlock()
		if w != nil && shouldClose {
			w.close()
		}
		for _, ew := range extraEvict {
			ew.close()
		}
	}()

	modelID := ""
	if model != nil {
		modelID = model.ID
	}

	var err error
	w, err = a.acquireWorker(workerKey, convID, modelID)
	if err != nil {
		return cliResult{err: fmt.Errorf("启动 AGY 失败: %v", err)}
	}

	// 发送本轮 user 消息到常驻 stdin 管道；若遇到已关闭的陈旧进程则重建一次
	inObj := map[string]any{
		"event":   "user",
		"message": map[string]any{"content": fullPrompt},
	}
	inLine, _ := json.Marshal(inObj)
	inLine = append(inLine, '\n')
	if _, werr := w.stdin.Write(inLine); werr != nil {
		w.close()
		a.mu.Lock()
		if a.workers[workerKey] == w {
			delete(a.workers, workerKey)
		}
		a.mu.Unlock()
		w, err = a.acquireWorker(workerKey, convID, modelID)
		if err != nil {
			return cliResult{err: fmt.Errorf("重启 AGY 会话失败: %v", err)}
		}
		if _, werr2 := w.stdin.Write(inLine); werr2 != nil {
			return cliResult{err: fmt.Errorf("写入 AGY 输入流失败: %v", werr2)}
		}
	}

	parts := make([]HubPart, 0, 8)
	toolIdxByStep := make(map[int]int)
	activeReasoningIdx := -1
	activeTextIdx := -1
	hasAnyText := false
	newConvID := convID
	var resultErr string
	var resultStatus string
	gotResult := false

	syncActive := func() {
		cpParts := make([]HubPart, len(parts))
		for i, p := range parts {
			cpParts[i] = p
			if len(p.SubTools) > 0 {
				cpParts[i].SubTools = append([]string(nil), p.SubTools...)
			}
		}
		t.hub.setActiveTurn(sessionID, &HubMessage{
			ID:        assistantMsgID,
			Role:      "assistant",
			CreatedAt: time.Now().UnixMilli(),
			Model:     model,
			Parts:     cpParts,
		})
	}
	syncActive()

	pubSSE := func(evType string, data map[string]any) {
		if t.silentStream {
			return
		}
		t.hub.publishSSE(evType, data)
	}

	appendReasoning := func(delta string) {
		if delta == "" {
			return
		}
		// 严格按真实时间线分段：若中间穿插了正文或工具调用，则新开一段 reasoning，绝不回填到旧段落
		if activeReasoningIdx < 0 || activeReasoningIdx != len(parts)-1 {
			parts = append(parts, HubPart{Type: "reasoning", Text: delta})
			activeReasoningIdx = len(parts) - 1
			activeTextIdx = -1
			pubSSE("session.reasoning.started", map[string]any{
				"sessionID":          sessionID,
				"assistantMessageID": assistantMsgID,
			})
		} else {
			parts[activeReasoningIdx].Text += delta
		}
		pubSSE("session.reasoning.delta", map[string]any{
			"sessionID":          sessionID,
			"assistantMessageID": assistantMsgID,
			"delta":              delta,
		})
	}

	appendText := func(delta string) {
		if delta == "" {
			return
		}
		hasAnyText = true
		// 严格按真实时间线分段：工具执行后的新正文独立成段，排在对应工具下方
		if activeTextIdx < 0 || activeTextIdx != len(parts)-1 {
			parts = append(parts, HubPart{Type: "text", Text: delta})
			activeTextIdx = len(parts) - 1
			activeReasoningIdx = -1
			pubSSE("session.text.started", map[string]any{
				"sessionID":          sessionID,
				"assistantMessageID": assistantMsgID,
			})
		} else {
			parts[activeTextIdx].Text += delta
		}
		pubSSE("session.text.delta", map[string]any{
			"sessionID":          sessionID,
			"assistantMessageID": assistantMsgID,
			"delta":              delta,
		})
	}

	tracker := newAGYLiveTracker(time.Now().UnixMilli())
	var lastSubProbeMs int64
	publishLiveState := func() {
		// 后台静默任务也推送轻量状态变更（仅在状态变化时广播 activeTasks，不向主聊天流刷工具细节）
		t.hub.setTurnLiveState(sessionID, assistantMsgID, tracker.snapshot(), true)
	}
	publishLiveState()

	probeTicker := time.NewTicker(3 * time.Second)
	defer probeTicker.Stop()

readLoop:
	for {
		select {
		case <-ctx.Done():
			break readLoop
		case <-probeTicker.C:
			if tracker.hasActiveSubagents() {
				lastSubProbeMs = time.Now().UnixMilli()
				tracker.probeSubagents()
				publishLiveState()
			}
		case line, ok := <-w.lines:
			if !ok {
				break readLoop
			}
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var ev map[string]any
			if json.Unmarshal([]byte(line), &ev) != nil {
				continue
			}
			evType, _ := ev["event"].(string)
			if cid, _ := ev["conversation_id"].(string); cid != "" {
				newConvID = cid
			}

			switch evType {
			case "init":
				if initObj, ok := ev["init"].(map[string]any); ok {
					if cid, _ := initObj["conversation_id"].(string); cid != "" {
						newConvID = cid
					}
				}
			case "step_update":
				su, _ := ev["step_update"].(map[string]any)
				if su == nil {
					continue
				}
				if cid, _ := su["conversation_id"].(string); cid != "" {
					newConvID = cid
				}
				stepType, _ := su["step_type"].(string)
				stepState, _ := su["state"].(string)
				upperState := strings.ToUpper(strings.TrimSpace(stepState))
				stepIndex := -1
				if f, ok := su["step_index"].(float64); ok {
					stepIndex = int(f)
				}
				nowMs := time.Now().UnixMilli()
				tracker.onEvent(nowMs, stepType, stepIndex)

				for _, tk := range []string{"thinking_delta", "reasoning_delta", "thought"} {
					if td, _ := su[tk].(string); td != "" {
						appendReasoning(td)
					}
				}

				switch stepType {
				case "thinking", "reasoning", "planner_thought":
					if td, _ := su["text_delta"].(string); td != "" {
						appendReasoning(td)
					} else if td, _ := su["text"].(string); td != "" && (activeReasoningIdx < 0 || activeReasoningIdx != len(parts)-1) {
						appendReasoning(td)
					}
					if tracker.hasActiveSubagents() && nowMs-lastSubProbeMs >= 1500 {
						lastSubProbeMs = nowMs
						tracker.probeSubagents()
					}
				case "agent_response":
					delta, _ := su["text_delta"].(string)
					appendText(delta)
					if tracker.hasActiveSubagents() && nowMs-lastSubProbeMs >= 1500 {
						lastSubProbeMs = nowMs
						tracker.probeSubagents()
					}
				case "tool":
					toolName, _ := su["tool_name"].(string)
					toolInfo, _ := su["tool_info"].(map[string]any)
					if toolName == "" && toolInfo != nil {
						toolName, _ = toolInfo["name"].(string)
					}
					if toolName == "" {
						toolName = "工具执行"
					}
					toolID := fmt.Sprintf("%s-step-%d", assistantMsgID, stepIndex)
					idx, exists := toolIdxByStep[stepIndex]
					if !exists {
						activeTextIdx = -1
						activeReasoningIdx = -1
						tp := HubPart{
							Type:     "tool",
							ToolID:   toolID,
							ToolName: toolName,
							Status:   "running",
						}
						if toolInfo != nil {
							tp.Input = toolInfo["parameters"]
						}
						parts = append(parts, tp)
						idx = len(parts) - 1
						toolIdxByStep[stepIndex] = idx

						pubSSE("session.tool.called", map[string]any{
							"sessionID":          sessionID,
							"assistantMessageID": assistantMsgID,
							"id":                 toolID,
							"input":              tp.Input,
						})
						pubSSE("session.tool.progress", map[string]any{
							"sessionID":          sessionID,
							"assistantMessageID": assistantMsgID,
							"id":                 toolID,
							"metadata": map[string]any{
								"toolCalls": []map[string]any{{"tool": toolName}},
							},
						})
					} else {
						if toolName != "" && toolName != "工具执行" && (parts[idx].ToolName == "" || parts[idx].ToolName == "工具执行") {
							parts[idx].ToolName = toolName
						}
						if toolInfo != nil && toolInfo["parameters"] != nil {
							parts[idx].Input = toolInfo["parameters"]
							// 工具参数可能晚于首次 step_update 才完整到达，实时补推给前端确保步骤节点卡与参数摘要即时刷新
							pubSSE("session.tool.called", map[string]any{
								"sessionID":          sessionID,
								"assistantMessageID": assistantMsgID,
								"id":                 toolID,
								"input":              parts[idx].Input,
							})
						}
					}

					isActive := upperState == "" || upperState == "ACTIVE" || upperState == "RUNNING" || upperState == "PENDING" || upperState == "IN_PROGRESS"
					if isActive {
						tracker.onToolStarted(nowMs, stepIndex, parts[idx].ToolName, parts[idx].Input)
					} else {
						var output string
						var errObj map[string]any
						if toolInfo != nil {
							output, _ = toolInfo["output"].(string)
							errObj, _ = toolInfo["error"].(map[string]any)
						}
						isFailed := upperState == "ERROR" || upperState == "FAILED" || upperState == "CANCELLED" || upperState == "CANCELED" || errObj != nil
						if errObj != nil {
							msg, _ := errObj["message"].(string)
							if msg != "" {
								output = strings.TrimSpace(output + "\nERROR: " + msg)
							}
						}
						tracker.onToolFinished(nowMs, stepIndex, parts[idx].ToolName, parts[idx].Input, output, isFailed)
						if !isFailed && parts[idx].ToolName == "invoke_subagent" {
							lastSubProbeMs = nowMs
							tracker.probeSubagents()
						}
						// 在追踪器解析完原始输出后，对超大工具输出执行头尾截断护栏，避免单步大日志撑爆内存与落盘 JSON
						cappedOut := truncateUTF8HeadTail(output, maxPersistToolOutputBytes)
						if isFailed {
							parts[idx].Status = "error"
							parts[idx].Output = cappedOut
							pubSSE("session.tool.error", map[string]any{
								"sessionID":          sessionID,
								"assistantMessageID": assistantMsgID,
								"id":                 toolID,
								"input":              parts[idx].Input,
								"content":            []map[string]any{{"type": "text", "text": cappedOut}},
							})
						} else {
							parts[idx].Status = "completed"
							parts[idx].Output = cappedOut
							pubSSE("session.tool.success", map[string]any{
								"sessionID":          sessionID,
								"assistantMessageID": assistantMsgID,
								"id":                 toolID,
								"input":              parts[idx].Input,
								"content":            []map[string]any{{"type": "text", "text": cappedOut}},
							})
						}
					}
				}
				syncActive()
				publishLiveState()
			case "result":
				gotResult = true
				res, _ := ev["result"].(map[string]any)
				if res != nil {
					if cid, _ := res["conversation_id"].(string); cid != "" {
						newConvID = cid
					}
					resultStatus, _ = res["status"].(string)
					resultErr, _ = res["error"].(string)
					if respTxt, _ := res["response"].(string); respTxt != "" && !hasAnyText {
						appendText(respTxt)
					}
				}
				break readLoop
			}
		}
	}

	// 本轮结束前扫尾：绝不遗留任何停在“执行中”的步骤
	turnFailed := ctx.Err() != nil || !gotResult || (resultStatus != "" && resultStatus != "SUCCESS")
	for i := range parts {
		if parts[i].Type == "tool" && parts[i].Status == "running" {
			if turnFailed {
				parts[i].Status = "error"
				pubSSE("session.tool.error", map[string]any{
					"sessionID":          sessionID,
					"assistantMessageID": assistantMsgID,
					"id":                 parts[i].ToolID,
					"content":            []map[string]any{{"type": "text", "text": parts[i].Output}},
				})
			} else {
				parts[i].Status = "completed"
				pubSSE("session.tool.success", map[string]any{
					"sessionID":          sessionID,
					"assistantMessageID": assistantMsgID,
					"id":                 parts[i].ToolID,
					"content":            []map[string]any{{"type": "text", "text": parts[i].Output}},
				})
			}
		} else if parts[i].Type == "text" {
			parts[i].Text = strings.TrimSpace(parts[i].Text)
		}
	}

	if activeTextIdx >= 0 && activeTextIdx < len(parts) && parts[activeTextIdx].Type == "text" && parts[activeTextIdx].Text != "" {
		pubSSE("session.text.ended", map[string]any{
			"sessionID":          sessionID,
			"assistantMessageID": assistantMsgID,
			"text":               parts[activeTextIdx].Text,
		})
	}

	a.mu.Lock()
	if newConvID != "" {
		w.convID = newConvID
	} else if w.convID != "" {
		newConvID = w.convID
	}

	a.mu.Unlock()
	result := cliResult{parts: parts, threadID: newConvID}
	if ctx.Err() != nil {
		result.err = ctx.Err()
		return result
	}
	if !gotResult || (resultStatus != "" && resultStatus != "SUCCESS") {
		errMsg := strings.TrimSpace(resultErr)
		if errMsg == "" {
			errMsg = w.stderrText()
		}
		if errMsg == "" {
			if !gotResult {
				errMsg = "AGY 常驻进程意外结束，未返回结果"
			} else {
				errMsg = "AGY 执行失败 (" + resultStatus + ")"
			}
		}
		log.Printf("AGY 会话 %s 执行异常: %s", sessionID, errMsg)

		result.err = errors.New(errMsg)
		return result
	}
	turnCompletedCleanly = true
	// 对话结束后异步刷新一次额度缓存，前端可直接读到最新消耗
	go func() {
		qctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = a.GetQuota(qctx, true)
	}()

	return result
}

// runAGYCommandWithRetry 执行轻量查询命令（models / usage），遇到瞬时代理 EOF 或超时被杀时明确重试一次；仍失败则如实返回错误
func (a *agyRuntime) runAGYCommandWithRetry(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
	var lastRaw []byte
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		cctx, cancel := context.WithTimeout(ctx, timeout)
		cmd := exec.CommandContext(cctx, a.agyBin, args...)
		cmd.Dir = a.workspaceDir
		cmd.Env = a.cmdEnv()
		raw, err := cmd.CombinedOutput()
		cancel()
		if err == nil {
			return raw, nil
		}
		lastRaw, lastErr = raw, err
		msg := strings.ToLower(err.Error() + " " + string(raw))
		transient := strings.Contains(msg, "eof") ||
			strings.Contains(msg, "connection reset") ||
			strings.Contains(msg, "signal: killed") ||
			strings.Contains(msg, "deadline exceeded")
		if !transient || ctx.Err() != nil || attempt == 1 {
			break
		}
		select {
		case <-ctx.Done():
			return lastRaw, lastErr
		case <-time.After(1500 * time.Millisecond):
		}
	}
	return lastRaw, lastErr
}

func (a *agyRuntime) fetchModels(ctx context.Context) ([]HubModel, error) {
	raw, err := a.runAGYCommandWithRetry(ctx, 30*time.Second, "models")
	if err != nil {
		return nil, fmt.Errorf("读取 AGY 模型列表失败: %v (%s)", err, strings.TrimSpace(string(raw)))
	}

	out := make([]HubModel, 0, 24)
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Fetching") {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		if len(parts) != 2 {
			continue
		}
		id := strings.TrimSpace(parts[0])
		name := strings.TrimSpace(parts[1])
		if id == "" || name == "" {
			continue
		}
		out = append(out, HubModel{
			ProviderID: "agy",
			ID:         id,
			Name:       name,
			Free:       false,
		})
	}
	if len(out) == 0 {
		return nil, errors.New("AGY 未返回可用模型（请先确认已完成 Google 登录）")
	}

	a.modelsMu.Lock()
	a.cachedModels = out
	a.modelsFetched = time.Now()
	a.modelsMu.Unlock()
	return out, nil
}

func (a *agyRuntime) ListModels(ctx context.Context) ([]HubModel, error) {
	a.modelsMu.Lock()
	if len(a.cachedModels) > 0 {
		out := make([]HubModel, len(a.cachedModels))
		copy(out, a.cachedModels)
		if time.Since(a.modelsFetched) >= 5*time.Minute && !a.modelsRefreshing {
			a.modelsRefreshing = true
			go func() {
				rctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				_, _ = a.fetchModels(rctx)
				a.modelsMu.Lock()
				a.modelsRefreshing = false
				a.modelsMu.Unlock()
			}()
		}
		a.modelsMu.Unlock()
		return out, nil
	}
	a.modelsMu.Unlock()

	out, err := a.fetchModels(ctx)
	if err != nil {
		return nil, err
	}
	res := make([]HubModel, len(out))
	copy(res, out)
	return res, nil
}

func cloneQuota(q *HubQuota) *HubQuota {
	if q == nil {
		return nil
	}
	cp := *q
	cp.Groups = make([]HubQuotaGroup, len(q.Groups))
	for i, g := range q.Groups {
		cp.Groups[i] = g
		cp.Groups[i].Buckets = make([]HubQuotaBucket, len(g.Buckets))
		copy(cp.Groups[i].Buckets, g.Buckets)
	}
	return &cp
}

func (a *agyRuntime) fetchQuota(ctx context.Context) (*HubQuota, error) {
	raw, err := a.runAGYCommandWithRetry(ctx, 30*time.Second, "usage", "--json")
	if err != nil {
		return nil, fmt.Errorf("查询 AGY 额度失败: %v (%s)", err, strings.TrimSpace(string(raw)))
	}

	// agy usage --json 可能带前缀提示行，取最后一行合法 JSON
	var jsonLine string
	for _, ln := range strings.Split(string(raw), "\n") {
		ln = strings.TrimSpace(ln)
		if strings.HasPrefix(ln, "{") {
			jsonLine = ln
		}
	}
	if jsonLine == "" {
		return nil, errors.New("AGY 额度输出中未找到有效 JSON")
	}

	var parsed struct {
		Status  string `json:"status"`
		Error   string `json:"error"`
		Command struct {
			Data struct {
				Description string `json:"description"`
				Groups      []struct {
					Name        string `json:"name"`
					Description string `json:"description"`
					Buckets     []struct {
						ID                string  `json:"id"`
						Name              string  `json:"name"`
						Description       string  `json:"description"`
						Window            string  `json:"window"`
						RemainingFraction float64 `json:"remaining_fraction"`
						ResetTime         string  `json:"reset_time"`
					} `json:"buckets"`
				} `json:"groups"`
			} `json:"data"`
		} `json:"command"`
	}
	if err := json.Unmarshal([]byte(jsonLine), &parsed); err != nil {
		return nil, fmt.Errorf("解析 AGY 额度 JSON 失败: %w", err)
	}
	if parsed.Status != "" && parsed.Status != "SUCCESS" {
		return nil, fmt.Errorf("AGY 额度返回异常 (%s): %s", parsed.Status, parsed.Error)
	}

	quota := &HubQuota{
		Supported:   true,
		Description: parsed.Command.Data.Description,
		Groups:      make([]HubQuotaGroup, 0, len(parsed.Command.Data.Groups)),
		UpdatedAt:   time.Now().UnixMilli(),
	}
	for _, g := range parsed.Command.Data.Groups {
		hg := HubQuotaGroup{
			Name:        g.Name,
			Description: g.Description,
			Buckets:     make([]HubQuotaBucket, 0, len(g.Buckets)),
		}
		for _, b := range g.Buckets {
			rt := strings.TrimSpace(b.ResetTime)
			if rt == "1970-01-01T00:00:00Z" {
				rt = ""
			}
			pct := int(math.Round(b.RemainingFraction * 100))
			if pct < 0 {
				pct = 0
			} else if pct > 100 {
				pct = 100
			}
			hg.Buckets = append(hg.Buckets, HubQuotaBucket{
				ID:                b.ID,
				Name:              b.Name,
				Window:            b.Window,
				RemainingFraction: b.RemainingFraction,
				RemainingPercent:  pct,
				ResetTime:         rt,
				Description:       b.Description,
			})
		}
		quota.Groups = append(quota.Groups, hg)
	}

	a.quotaMu.Lock()
	a.cachedQuota = quota
	a.quotaFetched = time.Now()
	a.quotaMu.Unlock()
	return quota, nil
}

// GetQuota 返回当前 AGY 账户剩余额度，支持缓存加速与后台静默刷新
func (a *agyRuntime) GetQuota(ctx context.Context, forceRefresh bool) (*HubQuota, error) {
	a.quotaMu.Lock()
	if !forceRefresh && a.cachedQuota != nil {
		cp := cloneQuota(a.cachedQuota)
		if time.Since(a.quotaFetched) >= 2*time.Minute && !a.quotaRefreshing {
			a.quotaRefreshing = true
			go func() {
				rctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				_, _ = a.fetchQuota(rctx)
				a.quotaMu.Lock()
				a.quotaRefreshing = false
				a.quotaMu.Unlock()
			}()
		}
		a.quotaMu.Unlock()
		return cp, nil
	}
	a.quotaMu.Unlock()

	q, err := a.fetchQuota(ctx)
	if err != nil {
		return nil, err
	}
	return cloneQuota(q), nil
}
