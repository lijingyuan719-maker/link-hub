package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

func cloneHubLiveState(st *HubLiveState) *HubLiveState {
	if st == nil {
		return nil
	}
	cp := *st
	return &cp
}

// hubLiveStateEqual 比较两次实时态是否发生对前端可见的变化，避免流式吐字期间高频广播无意义状态帧
func hubLiveStateEqual(a, b *HubLiveState) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if a.Kind != b.Kind ||
		a.Title != b.Title ||
		a.Detail != b.Detail ||
		a.SubagentCount != b.SubagentCount ||
		a.SubagentRole != b.SubagentRole ||
		a.SubagentSteps != b.SubagentSteps ||
		a.StepStartedAt != b.StepStartedAt {
		return false
	}
	// 子代理运行期间需要同步 transcript 的最新活跃秒数（按秒量化，避免毫秒抖动触发广播）
	if a.Kind == "subagent" && a.LastActivityAt/1000 != b.LastActivityAt/1000 {
		return false
	}
	return true
}

type trackedSubagent struct {
	ConvID         string
	Role           string
	TranscriptPath string
	StartedAt      int64
	LastActivityAt int64
	StepCount      int
	Done           bool
}

type trackedBgWait struct {
	Kind      string // schedule | workflow
	Label     string
	StartedAt int64
	StepIndex int
}

type runningToolMeta struct {
	StepIndex int
	ToolName  string
	Input     any
	StartedAt int64
}

// agyLiveTracker 跟踪单轮 AGY 执行的真实等待态势（运行中工具、后台子代理、定时等待、后台工作流）
type agyLiveTracker struct {
	turnStartedAt     int64
	lastParentEventAt int64
	runningTools      map[int]*runningToolMeta
	subagents         map[string]*trackedSubagent
	subagentOrder     []string
	scheduleWait      *trackedBgWait
	workflowWait      *trackedBgWait
	brainDir          string
}

func newAGYLiveTracker(startedAt int64) *agyLiveTracker {
	home, _ := os.UserHomeDir()
	brainDir := ""
	if home != "" {
		brainDir = filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	}
	return &agyLiveTracker{
		turnStartedAt:     startedAt,
		lastParentEventAt: startedAt,
		runningTools:      make(map[int]*runningToolMeta),
		subagents:         make(map[string]*trackedSubagent),
		brainDir:          brainDir,
	}
}

// onEvent 在收到任意父会话 step_update 时更新时间并在确认已被唤醒后清理定时/工作流等待态
func (t *agyLiveTracker) onEvent(nowMs int64, stepType string, stepIndex int) {
	if nowMs > t.lastParentEventAt {
		t.lastParentEventAt = nowMs
	}
	// schedule / run_workflow 所在步骤为 N，紧随其后的告别回复/收尾思考常位于 N+1；
	// 只有当后续步骤索引 > N+1（表明经过系统消息唤醒进入新轮推进）才清理该等待态。
	isWorkStep := stepType == "thinking" || stepType == "reasoning" || stepType == "planner_thought" || stepType == "tool"
	if t.scheduleWait != nil && stepIndex > t.scheduleWait.StepIndex+1 && isWorkStep {
		t.scheduleWait = nil
	}
	if t.workflowWait != nil && stepIndex > t.workflowWait.StepIndex+1 && isWorkStep {
		t.workflowWait = nil
	}
}

func (t *agyLiveTracker) onToolStarted(nowMs int64, stepIndex int, toolName string, input any) {
	if nowMs > t.lastParentEventAt {
		t.lastParentEventAt = nowMs
	}
	if existing, ok := t.runningTools[stepIndex]; ok {
		if toolName != "" && toolName != "工具执行" {
			existing.ToolName = toolName
		}
		if input != nil {
			existing.Input = input
		}
		return
	}
	t.runningTools[stepIndex] = &runningToolMeta{
		StepIndex: stepIndex,
		ToolName:  toolName,
		Input:     input,
		StartedAt: nowMs,
	}
	if t.scheduleWait != nil && stepIndex > t.scheduleWait.StepIndex+1 {
		t.scheduleWait = nil
	}
	if t.workflowWait != nil && stepIndex > t.workflowWait.StepIndex+1 {
		t.workflowWait = nil
	}
}

func (t *agyLiveTracker) onToolFinished(nowMs int64, stepIndex int, toolName string, input any, output string, failed bool) {
	if nowMs > t.lastParentEventAt {
		t.lastParentEventAt = nowMs
	}
	if existing, ok := t.runningTools[stepIndex]; ok {
		if toolName == "" || toolName == "工具执行" {
			toolName = existing.ToolName
		}
		if input == nil {
			input = existing.Input
		}
		delete(t.runningTools, stepIndex)
	}
	if failed {
		return
	}

	inpMap, _ := input.(map[string]any)
	switch toolName {
	case "invoke_subagent":
		convID, logPath := parseInvokeSubagentOutput(output)
		if convID == "" {
			return
		}
		if logPath == "" && t.brainDir != "" {
			logPath = filepath.Join(t.brainDir, convID, ".system_generated", "logs", "transcript.jsonl")
		}
		role := extractSubagentRole(inpMap)
		if sub, exists := t.subagents[convID]; exists {
			sub.Done = false
			sub.LastActivityAt = nowMs
			if role != "" {
				sub.Role = role
			}
			if logPath != "" {
				sub.TranscriptPath = logPath
			}
		} else {
			t.subagents[convID] = &trackedSubagent{
				ConvID:         convID,
				Role:           role,
				TranscriptPath: logPath,
				StartedAt:      nowMs,
				LastActivityAt: nowMs,
			}
			t.subagentOrder = append(t.subagentOrder, convID)
		}

	case "send_message":
		if inpMap != nil {
			if recipient, _ := inpMap["Recipient"].(string); recipient != "" {
				if sub, ok := t.subagents[strings.TrimSpace(recipient)]; ok {
					sub.Done = false
					sub.LastActivityAt = nowMs
				}
			}
		}

	case "manage_subagents":
		if inpMap != nil {
			action, _ := inpMap["Action"].(string)
			switch strings.ToLower(strings.TrimSpace(action)) {
			case "kill_all":
				for _, sub := range t.subagents {
					sub.Done = true
				}
			case "kill":
				if ids, ok := inpMap["ConversationIds"].([]any); ok {
					for _, raw := range ids {
						if cid, _ := raw.(string); cid != "" {
							if sub, exists := t.subagents[strings.TrimSpace(cid)]; exists {
								sub.Done = true
							}
						}
					}
				}
			}
		}

	case "schedule":
		t.scheduleWait = &trackedBgWait{
			Kind:      "schedule",
			Label:     formatScheduleDetail(inpMap),
			StartedAt: nowMs,
			StepIndex: stepIndex,
		}

	case "run_workflow":
		low := strings.ToLower(output)
		if strings.Contains(low, "background") || strings.Contains(low, "task id:") {
			t.workflowWait = &trackedBgWait{
				Kind:      "workflow",
				Label:     formatWorkflowDetail(inpMap),
				StartedAt: nowMs,
				StepIndex: stepIndex,
			}
		}

	case "manage_task":
		if inpMap != nil {
			action, _ := inpMap["Action"].(string)
			if strings.EqualFold(strings.TrimSpace(action), "kill") {
				t.scheduleWait = nil
				t.workflowWait = nil
			}
		}
	}
}

func (t *agyLiveTracker) hasActiveSubagents() bool {
	for _, sub := range t.subagents {
		if sub != nil && !sub.Done {
			return true
		}
	}
	return false
}

// probeSubagents 对仍在运行的子代理逐一执行纯本地 stat + 尾块只读探测（<0.5ms、零 token）
func (t *agyLiveTracker) probeSubagents() {
	for _, cid := range t.subagentOrder {
		sub := t.subagents[cid]
		if sub == nil || sub.Done || sub.TranscriptPath == "" {
			continue
		}
		res := probeSubagentTranscript(sub.TranscriptPath)
		if !res.Exists {
			continue
		}
		if res.StepCount > sub.StepCount {
			sub.StepCount = res.StepCount
		}
		if res.LastActivityAt > sub.LastActivityAt {
			sub.LastActivityAt = res.LastActivityAt
		}
		if res.Done {
			sub.Done = true
		}
	}
}

func (t *agyLiveTracker) snapshot() *HubLiveState {
	// 优先级 1：当前父会话有正在阻塞执行的工具调用（按最早启动的阻塞工具计耗时）
	if len(t.runningTools) > 0 {
		var oldest *runningToolMeta
		for _, rt := range t.runningTools {
			if rt == nil {
				continue
			}
			if oldest == nil || rt.StartedAt < oldest.StartedAt || (rt.StartedAt == oldest.StartedAt && rt.StepIndex < oldest.StepIndex) {
				oldest = rt
			}
		}
		if oldest != nil {
			inpMap, _ := oldest.Input.(map[string]any)
			switch oldest.ToolName {
			case "run_workflow":
				return &HubLiveState{
					Kind:           "workflow",
					Title:          "后台工作流",
					Detail:         formatWorkflowDetail(inpMap),
					StepStartedAt:  oldest.StartedAt,
					LastActivityAt: t.lastParentEventAt,
				}
			case "schedule":
				return &HubLiveState{
					Kind:           "schedule",
					Title:          "定时等待",
					Detail:         formatScheduleDetail(inpMap),
					StepStartedAt:  oldest.StartedAt,
					LastActivityAt: t.lastParentEventAt,
				}
			default:
				return &HubLiveState{
					Kind:           "tool",
					Title:          "Working",
					Detail:         formatRunningToolDetail(oldest.ToolName, oldest.Input),
					StepStartedAt:  oldest.StartedAt,
					LastActivityAt: t.lastParentEventAt,
				}
			}
		}
	}

	// 优先级 2：后台运行中的子代理（invoke_subagent）
	var activeSubs []*trackedSubagent
	for _, cid := range t.subagentOrder {
		if sub := t.subagents[cid]; sub != nil && !sub.Done {
			activeSubs = append(activeSubs, sub)
		}
	}
	if len(activeSubs) == 1 {
		sub := activeSubs[0]
		role := sub.Role
		if role == "" {
			role = "子代理"
		}
		return &HubLiveState{
			Kind:           "subagent",
			Title:          "后台任务",
			Detail:         fmt.Sprintf("后台任务 · %s 运行中", role),
			SubagentCount:  1,
			SubagentRole:   role,
			SubagentSteps:  sub.StepCount,
			StepStartedAt:  sub.StartedAt,
			LastActivityAt: sub.LastActivityAt,
		}
	}
	if len(activeSubs) > 1 {
		var earliestStart, latestAct int64
		for _, sub := range activeSubs {
			if earliestStart == 0 || (sub.StartedAt > 0 && sub.StartedAt < earliestStart) {
				earliestStart = sub.StartedAt
			}
			if sub.LastActivityAt > latestAct {
				latestAct = sub.LastActivityAt
			}
		}
		return &HubLiveState{
			Kind:           "subagent",
			Title:          "后台任务",
			Detail:         fmt.Sprintf("后台任务 · %d 个子代理运行中", len(activeSubs)),
			SubagentCount:  len(activeSubs),
			StepStartedAt:  earliestStart,
			LastActivityAt: latestAct,
		}
	}

	// 优先级 3：后台异步运行中的 workflow
	if t.workflowWait != nil {
		return &HubLiveState{
			Kind:           "workflow",
			Title:          "后台工作流",
			Detail:         t.workflowWait.Label,
			StepStartedAt:  t.workflowWait.StartedAt,
			LastActivityAt: t.lastParentEventAt,
		}
	}

	// 优先级 4：定时等待（schedule）
	if t.scheduleWait != nil {
		return &HubLiveState{
			Kind:           "schedule",
			Title:          "定时等待",
			Detail:         t.scheduleWait.Label,
			StepStartedAt:  t.scheduleWait.StartedAt,
			LastActivityAt: t.lastParentEventAt,
		}
	}

	// 优先级 5：默认思考/生成态
	return &HubLiveState{
		Kind:           "thinking",
		Title:          "Thinking",
		Detail:         "正在继续思考与执行…",
		StepStartedAt:  t.turnStartedAt,
		LastActivityAt: t.lastParentEventAt,
	}
}

var (
	reSubagentConvID = regexp.MustCompile(`"conversationId"\s*:\s*"([^"]+)"`)
	reSubagentLogURI = regexp.MustCompile(`"logAbsoluteUri"\s*:\s*"([^"]+)"`)
)

func parseInvokeSubagentOutput(output string) (convID string, transcriptPath string) {
	if strings.TrimSpace(output) == "" {
		return "", ""
	}
	var logURI string
	if start := strings.IndexByte(output, '{'); start >= 0 {
		if end := strings.LastIndexByte(output, '}'); end > start {
			var parsed struct {
				ConversationID string `json:"conversationId"`
				LogAbsoluteURI string `json:"logAbsoluteUri"`
			}
			if json.Unmarshal([]byte(output[start:end+1]), &parsed) == nil {
				convID = strings.TrimSpace(parsed.ConversationID)
				logURI = strings.TrimSpace(parsed.LogAbsoluteURI)
			}
		}
	}
	if convID == "" {
		if m := reSubagentConvID.FindStringSubmatch(output); len(m) == 2 {
			convID = strings.TrimSpace(m[1])
		}
	}
	if logURI == "" {
		if m := reSubagentLogURI.FindStringSubmatch(output); len(m) == 2 {
			logURI = strings.TrimSpace(m[1])
		}
	}
	if strings.HasPrefix(logURI, "file://") {
		p := strings.TrimPrefix(logURI, "file://")
		if unesc, err := url.PathUnescape(p); err == nil && unesc != "" {
			p = unesc
		}
		transcriptPath = p
	}
	return convID, transcriptPath
}

func extractSubagentRole(inp map[string]any) string {
	if inp == nil {
		return "子代理"
	}
	for _, k := range []string{"Role", "role", "TypeName", "typeName"} {
		if v, _ := inp[k].(string); strings.TrimSpace(v) != "" {
			return truncateRunes(strings.Join(strings.Fields(strings.TrimSpace(v)), " "), 24)
		}
	}
	return "子代理"
}

func formatShortDurationSec(sec int) string {
	if sec <= 0 {
		return ""
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	m := sec / 60
	rem := sec % 60
	if rem == 0 {
		return fmt.Sprintf("%dm", m)
	}
	return fmt.Sprintf("%dm%02ds", m, rem)
}

func formatScheduleDetail(inp map[string]any) string {
	if inp == nil {
		return "定时等待中"
	}
	if v, ok := inp["DurationSeconds"]; ok {
		var sec int
		switch n := v.(type) {
		case float64:
			sec = int(n)
		case int:
			sec = n
		case int64:
			sec = int(n)
		}
		if sec > 0 {
			return fmt.Sprintf("定时等待中（%s）", formatShortDurationSec(sec))
		}
	}
	if cron, _ := inp["CronExpression"].(string); strings.TrimSpace(cron) != "" {
		return "定时任务等待中"
	}
	return "定时等待中"
}

func formatWorkflowDetail(inp map[string]any) string {
	if inp != nil {
		if desc, _ := inp["Description"].(string); strings.TrimSpace(desc) != "" {
			clean := truncateRunes(strings.Join(strings.Fields(strings.TrimSpace(desc)), " "), 24)
			return fmt.Sprintf("后台工作流 · %s", clean)
		}
	}
	return "后台工作流运行中"
}

func formatRunningToolDetail(toolName string, input any) string {
	inpMap, _ := input.(map[string]any)
	switch toolName {
	case "run_command":
		return "执行命令中"
	case "call_mcp_tool":
		srv, _ := inpMap["ServerName"].(string)
		mcpTool, _ := inpMap["ToolName"].(string)
		nodeTag := ""
		lowSrv := strings.ToLower(strings.TrimSpace(srv))
		switch {
		case strings.HasPrefix(lowSrv, "mac_"):
			nodeTag = "Mac "
		case strings.HasPrefix(lowSrv, "win_"):
			nodeTag = "Windows "
		}
		switch {
		case mcpTool == "start_process" || mcpTool == "read_process_output" || mcpTool == "interact_with_process":
			if nodeTag != "" {
				return fmt.Sprintf("执行 %s命令中", nodeTag)
			}
			return "执行远程命令中"
		case strings.HasSuffix(lowSrv, "_chrome"):
			return fmt.Sprintf("操作 %s浏览器中", nodeTag)
		case strings.HasSuffix(lowSrv, "_peekaboo") || strings.HasSuffix(lowSrv, "_gui"):
			return fmt.Sprintf("操作 %s桌面中", nodeTag)
		case mcpTool == "read_file" || mcpTool == "read_multiple_files" || mcpTool == "list_directory" || mcpTool == "start_search" || mcpTool == "get_file_info":
			return fmt.Sprintf("读取 %s文件中", nodeTag)
		case mcpTool == "write_file" || mcpTool == "edit_block" || mcpTool == "create_directory" || mcpTool == "move_file":
			return fmt.Sprintf("编辑 %s文件中", nodeTag)
		case mcpTool != "":
			return fmt.Sprintf("调用 %s 中", mcpTool)
		default:
			return "调用远程工具中"
		}
	case "read_file", "view_file":
		return "读取文件中"
	case "write_file", "edit_file", "write_to_file", "replace_file_content", "multi_replace_file_content":
		return "编辑文件中"
	case "search_web":
		return "检索网页中"
	case "invoke_subagent":
		return "启动子代理中"
	case "send_message":
		return "协同子代理中"
	case "manage_subagents":
		return "检查子代理状态中"
	case "manage_task":
		return "检查后台任务中"
	case "list_dir", "find_by_name", "grep_search":
		return "检索代码中"
	case "", "工具执行":
		return "执行工具中"
	default:
		return fmt.Sprintf("执行 %s 中", toolName)
	}
}

type subagentProbeResult struct {
	Exists         bool
	StepCount      int
	LastActivityAt int64
	Done           bool
}

type agyTranscriptTailEntry struct {
	StepIndex int               `json:"step_index"`
	Type      string            `json:"type"`
	Status    string            `json:"status"`
	Content   string            `json:"content"`
	ToolCalls []json.RawMessage `json:"tool_calls"`
}

// probeSubagentTranscript 仅通过一次 os.Stat + 读取末尾若干 KB 解析子代理步数、最新活跃时间与是否已结束
func probeSubagentTranscript(path string) subagentProbeResult {
	fi, err := os.Stat(path)
	if err != nil || fi.IsDir() {
		return subagentProbeResult{}
	}
	res := subagentProbeResult{
		Exists:         true,
		LastActivityAt: fi.ModTime().UnixMilli(),
	}
	if fi.Size() == 0 {
		return res
	}

	// 先读末尾 16KB；若末行超大导致单行未完整落入窗口，再退化放大一次至 64KB
	entries := readTranscriptTailEntries(path, fi.Size(), 16*1024)
	if len(entries) == 0 && fi.Size() > 16*1024 {
		entries = readTranscriptTailEntries(path, fi.Size(), 64*1024)
	}
	if len(entries) == 0 {
		return res
	}

	last := entries[len(entries)-1]
	if last.StepIndex >= 0 {
		res.StepCount = last.StepIndex + 1
	} else {
		res.StepCount = len(entries)
	}

	// 仅当末条为无 tool_calls 的 PLANNER_RESPONSE 终态，且此前不存在未唤醒的后台等待/嵌套子代理时，判定子代理已结束
	upperStatus := strings.ToUpper(strings.TrimSpace(last.Status))
	if last.Type == "PLANNER_RESPONSE" && len(last.ToolCalls) == 0 &&
		(upperStatus == "DONE" || upperStatus == "CANCELLED" || upperStatus == "CANCELED") {
		hasPendingBg := false
		for i := len(entries) - 2; i >= 0; i-- {
			e := entries[i]
			if e.Type == "SYSTEM_MESSAGE" || e.Type == "USER_INPUT" {
				break
			}
			st := strings.ToUpper(strings.TrimSpace(e.Status))
			if st == "RUNNING" ||
				strings.Contains(e.Content, "Tool is running as a background task") ||
				strings.Contains(e.Content, "Created the following subagent:") {
				hasPendingBg = true
				break
			}
		}
		if !hasPendingBg {
			res.Done = true
		}
	}
	return res
}

func readTranscriptTailEntries(path string, fileSize, maxBytes int64) []agyTranscriptTailEntry {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	skipFirst := false
	offset := int64(0)
	if fileSize > maxBytes {
		offset = fileSize - maxBytes
		skipFirst = true
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil
		}
	}
	buf, err := io.ReadAll(io.LimitReader(f, maxBytes+1024))
	if err != nil || len(buf) == 0 {
		return nil
	}

	rawLines := bytes.Split(buf, []byte{'\n'})
	if skipFirst && len(rawLines) > 0 {
		rawLines = rawLines[1:]
	}
	var out []agyTranscriptTailEntry
	for _, raw := range rawLines {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 || raw[0] != '{' {
			continue
		}
		var entry agyTranscriptTailEntry
		entry.StepIndex = -1
		if json.Unmarshal(raw, &entry) == nil {
			out = append(out, entry)
		}
	}
	if len(out) > 8 {
		out = out[len(out)-8:]
	}
	return out
}
