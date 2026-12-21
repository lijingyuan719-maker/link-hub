package main

import (
	"container/list"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
)

// CLIHub 统一管理对话和跨端事件；每个引擎只管理自己可恢复的线程与执行协议。
type CLIHub struct {
	primary      string
	engines      map[string]cliEngine
	workspaceDir string
	chatsDir     string
	nodes        *NodeManager
	uploads      *TempUploadStore
	assistants   *AssistantManager
	voiceObs     voiceTurnObserver

	mu               sync.Mutex
	sessions         map[string]*cliSessionRecord
	paths            map[string]string // sessionID -> .json 文件路径
	maxHotSessions   int
	msgLRU           *list.List
	msgLRUElems      map[string]*list.Element
	hiddenMaxAge     time.Duration
	hiddenMaxCount   int
	pruneProtector   func() map[string]struct{}
	archive          *ChatArchive
	cancels          map[string]context.CancelFunc
	activeTurns      map[string]*HubMessage
	mainTurnMeta     map[string]*HubActiveTask
	lastCheckpoint   map[string]time.Time
	turnDone         map[string]chan struct{}
	steering         map[string]bool
	subTurns          map[string]map[string]*activeSubTurn
	finishedSubTurns  map[string][]*finishedSubTurn // sessionID -> 近期已完成后台任务轻量元数据（按完成时间倒序，最多保留 20 条）
	queuedTurns       map[string][]*queuedPromptItem
	memAvailFn        func() (int64, bool) // 可选注入：读取系统可用内存 MiB（默认读 Linux /proc/meminfo）
	memEvictSettle    time.Duration        // 可选注入：驱逐空闲进程后等待 OS 回收页缓存的时长
	memEvictSettleSet bool
	fts               *FTSIndexer          // 可选注入：云端双 FTS5 中英文跨窗检索索引器

	sseMu   sync.Mutex
	sseSubs map[chan []byte]struct{}
}

const (
	maxFinishedSubTurnsPerSession     = 20
	maxTaskDetailToolOutputRunes      = 2000
	maxTaskDetailToolInputStringRunes = 600
	maxTaskDetailReasoningRunes       = 4000
	maxTaskDetailTextRunes            = 24000
	maxTaskDetailParts                = 80
	maxTaskDetailSteerHistory         = 20
)

type pendingSubSteer struct {
	message    string
	enqueuedAt int64
}

type activeSubTurn struct {
	meta          HubActiveTask
	msg           *HubMessage
	cancel        context.CancelFunc
	done          chan struct{}
	nodeID        string
	projectDir    string
	assistantID   string
	model         *ModelRef
	providerID    string
	threadID      string
	userText      string
	initialPrompt string                   // 当前阶段首轮指令（用于尚未进入引擎即被插话取消时的保底合并）
	displayPrompt string                   // 原始委派任务目标（供详情抽屉展示，续接时仍保留最初目标）
	steering      bool                     // 正因中途追加消息而优雅中断当前轮，准备在原上下文续跑
	pendingSteers []pendingSubSteer        // 中途追发/并发连发的补充指令队列
	steerHistory  []HubBackgroundTaskSteer // 已采纳的中途追加/续接指令历史（用于详情抽屉展示）
	priorParts    []HubPart                // 此前轮次（插话切换或续接前）的精简轨迹（仅详情展示用）
	steerCount    int                      // 累计续跑次数
}

type finishedSubTurn struct {
	TaskID        string                   `json:"taskId"`
	SessionID     string                   `json:"sessionId,omitempty"`
	AssistantID   string                   `json:"assistantId,omitempty"`
	MessageID     string                   `json:"messageId,omitempty"`
	Label         string                   `json:"label,omitempty"`
	NodeID        string                   `json:"nodeId,omitempty"`
	ProjectDir    string                   `json:"projectDir,omitempty"`
	Model         *ModelRef                `json:"model,omitempty"`
	ProviderID    string                   `json:"providerId,omitempty"`
	ThreadID      string                   `json:"threadId,omitempty"`
	Status        string                   `json:"status"` // succeeded | failed | interrupted
	StartedAt     int64                    `json:"startedAt,omitempty"`
	FinishedAt    int64                    `json:"finishedAt"`
	LastDelivery  string                   `json:"lastDelivery,omitempty"`
	InitialPrompt string                   `json:"initialPrompt,omitempty"`
	UserText      string                   `json:"userText,omitempty"`
	SteerHistory  []HubBackgroundTaskSteer `json:"steerHistory,omitempty"`
	LastParts     []HubPart                `json:"-"` // 仅内存保留，避免膨胀会话 JSON；重启后成功任务回退读取 rec.Messages
}

type queuedPromptItem struct {
	id            string
	userMessageID string
	text          string
	images        []PromptImage
	model         *ModelRef
	enqueuedAt    int64
}

type cliEngine interface {
	run(context.Context, *cliTurn) cliResult
	title(context.Context, string, *ModelRef) (string, error)
	ListModels(context.Context) ([]HubModel, error)
	warm(string, *ModelRef) bool
	discard(string)
}

type engineThread struct {
	ID      string `json:"id"`
	Through string `json:"through,omitempty"` // 该线程已接收至哪条 Link 消息
}

type cliSessionRecord struct {
	HubSession
	AGYConversationID string `json:"agyConversationId,omitempty"`

	Threads                map[string]engineThread `json:"engineThreads,omitempty"`
	LastEngine             string                  `json:"lastEngine,omitempty"`
	InjectedAgentKey       string                  `json:"injectedAgentKey,omitempty"`
	InjectedAgentTurns     int                     `json:"injectedAgentTurns,omitempty"`
	InjectedSkillsKey      string                  `json:"injectedSkillsKey,omitempty"`
	InjectedSkillsTurns    int                     `json:"injectedSkillsTurns,omitempty"`
	InjectedAssistantKey   string                  `json:"injectedAssistantKey,omitempty"`
	InjectedAssistantTurns int                     `json:"injectedAssistantTurns,omitempty"`
	PendingForkContext     string                  `json:"pendingForkContext,omitempty"`
	digestSerial           uint64                  // 仅比较同一进程内主线启动前后的交付次数，避免滚动窗口错删新结果。
	PendingParallelDigest  []string                `json:"pendingParallelDigest,omitempty"`
	RecentFinishedTasks    []finishedSubTurn       `json:"recentFinishedTasks,omitempty"`
	Messages               []HubMessage            `json:"messages"`
	messagesEvicted        bool                    `json:"-"` // 为 true 时表示 Messages 正文已释放回磁盘，仅保留轻量元数据
	metaMessageCount       int                     `json:"-"`
	metaOutcome            string                  `json:"-"`
	metaResultID           string                  `json:"-"`
	metaResultAt           int64                   `json:"-"`
	metaLastPreview        string                  `json:"-"`
}

func newCLIHub(primary string, engine cliEngine, workspaceDir, chatsDir string, nodes *NodeManager) *CLIHub {
	a := &CLIHub{
		primary: primary, engines: map[string]cliEngine{primary: engine},
		workspaceDir:     workspaceDir,
		chatsDir:         filepath.Clean(chatsDir),
		nodes:            nodes,
		sessions:         make(map[string]*cliSessionRecord),
		paths:            make(map[string]string),
		maxHotSessions:   defaultMaxHotSessions,
		msgLRU:           list.New(),
		msgLRUElems:      make(map[string]*list.Element),
		hiddenMaxAge:     defaultHiddenRetentionAge,
		hiddenMaxCount:   defaultHiddenMaxCount,
		cancels:          make(map[string]context.CancelFunc),
		activeTurns:      make(map[string]*HubMessage),
		mainTurnMeta:     make(map[string]*HubActiveTask),
		turnDone:         make(map[string]chan struct{}),
		steering:         make(map[string]bool),
		subTurns:         make(map[string]map[string]*activeSubTurn),
		finishedSubTurns: make(map[string][]*finishedSubTurn),
		queuedTurns:      make(map[string][]*queuedPromptItem),
		sseSubs:          make(map[chan []byte]struct{}),
	}
	_ = os.MkdirAll(a.chatsDir, 0700)
	a.loadFromDisk()
	return a
}

// SetUploadStore 绑定临时图片上传管理器，用于每轮结束后立即清理临时图片
func (a *CLIHub) SetUploadStore(u *TempUploadStore) {
	a.uploads = u
}

// SetAssistants 绑定专属助理管理器，用于对话首轮与续聊自动注入助理人设与长期记忆
func (a *CLIHub) SetAssistants(m *AssistantManager) {
	a.assistants = m
}

// SetFTSIndexer 绑定云端双 FTS5 中英文跨窗检索索引器
func (a *CLIHub) SetFTSIndexer(fts *FTSIndexer) {
	a.mu.Lock()
	a.fts = fts
	a.mu.Unlock()
}

// SetVoiceObserver 绑定随身语音中枢观察器，用于捕获首句口语计划与任务完成一句话回报
func (a *CLIHub) SetVoiceObserver(obs voiceTurnObserver) {
	a.mu.Lock()
	a.voiceObs = obs
	a.mu.Unlock()
}

// RecordVoiceExchange 将语音入口产生的用户指令与即时口语回复同步写入会话消息流并实时广播，保持全端画面一致。
func (a *CLIHub) RecordVoiceExchange(sessionID, userText, assistantText, taskID, taskLabel string) (string, string, error) {
	a.mu.Lock()
	rec, ok := a.sessions[sessionID]
	if !ok {
		a.mu.Unlock()
		return "", "", fmt.Errorf("会话不存在: %s", sessionID)
	}
	if err := a.ensureMessagesLoadedLocked(rec); err != nil {
		a.mu.Unlock()
		return "", "", err
	}
	now := time.Now().UnixMilli()
	var userMsg *HubMessage
	var astMsg *HubMessage
	if strings.TrimSpace(userText) != "" {
		um := HubMessage{
			ID:        newSessionID(),
			Role:      "user",
			CreatedAt: now,
			Model:     rec.Model,
			Text:      strings.TrimSpace(userText),
		}
		rec.Messages = append(rec.Messages, um)
		userMsg = &um
	}
	if strings.TrimSpace(assistantText) != "" {
		am := HubMessage{
			ID:        newSessionID(),
			Role:      "assistant",
			CreatedAt: now + 1,
			Model:     rec.Model,
			Parts:     []HubPart{{Type: "text", Text: strings.TrimSpace(assistantText)}},
			TaskID:    taskID,
			TaskLabel: taskLabel,
		}
		if userMsg != nil {
			am.ReplyToID = userMsg.ID
			am.ReplyPreview = buildPromptPreview(userText, nil, 48)
		}
		rec.Messages = append(rec.Messages, am)
		astMsg = &am
	}
	rec.UpdatedAt = now
	if err := a.saveLocked(rec); err != nil {
		a.mu.Unlock()
		return "", "", err
	}
	msgCount := len(rec.Messages)
	activeTasks := a.activeTasksLocked(sessionID)
	queuedItems := a.queuedItemsLocked(sessionID)
	a.mu.Unlock()

	var uID, aID string
	if userMsg != nil {
		uID = userMsg.ID
		a.publishSSE("session.user.message", map[string]any{
			"sessionID":    sessionID,
			"message":      *userMsg,
			"messageCount": msgCount,
			"activeTasks":  activeTasks,
			"queuedItems":  queuedItems,
			"coalesced":    true,
		})
	}
	if astMsg != nil {
		aID = astMsg.ID
		a.publishSSE("session.task.finished", map[string]any{
			"sessionID":   sessionID,
			"taskID":      firstNonEmptyString(taskID, "voice"),
			"taskLabel":   firstNonEmptyString(taskLabel, "语音回复"),
			"status":      "succeeded",
			"message":     *astMsg,
			"activeTasks": activeTasks,
			"queuedItems": queuedItems,
		})
	}
	return uID, aID, nil
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func (a *CLIHub) Name() string { return a.primary }

func (a *CLIHub) ListModels(ctx context.Context) ([]HubModel, error) {
	models, err := a.engines[a.primary].ListModels(ctx)
	if err != nil {
		return nil, err
	}
	for name, engine := range a.engines {
		if name == a.primary {
			continue
		}
		extra, err := engine.ListModels(ctx)
		if err != nil {
			return nil, err
		}
		models = append(models, extra...)
	}
	return models, nil
}

func (a *CLIHub) GetQuota(ctx context.Context, refresh bool) (*HubQuota, error) {
	if q, ok := a.engines[a.primary].(QuotaProvider); ok {
		return q.GetQuota(ctx, refresh)
	}
	return &HubQuota{Supported: false}, nil
}
func (a *CLIHub) discard(id string) {
	for _, engine := range a.engines {
		engine.discard(id)
	}
}

func (a *CLIHub) discardWorker(workerKey string) {
	type workerDiscarder interface {
		discardWorker(string)
	}
	for _, engine := range a.engines {
		if d, ok := engine.(workerDiscarder); ok {
			d.discardWorker(workerKey)
		}
	}
}

func (a *CLIHub) loadFromDisk() {
	loadedCount := 0
	_ = filepath.WalkDir(a.chatsDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		var rec cliSessionRecord
		if err := json.Unmarshal(raw, &rec); err != nil || rec.ID == "" {
			return nil
		}
		rec.Busy = false
		rec.BusyStartedAt = 0
		rec.messagesEvicted = false
		// 旧 AGY 会话在首次切到其他引擎前已读过原有记录；切回时只补新增对话。
		if rec.AGYConversationID != "" && rec.Threads == nil {
			legacy := engineThread{ID: rec.AGYConversationID}
			if n := len(rec.Messages); n > 0 {
				legacy.Through = rec.Messages[n-1].ID
			}
			rec.Threads = map[string]engineThread{"agy": legacy}
			rec.LastEngine = "agy"
		}
		a.sessions[rec.ID] = &rec
		a.paths[rec.ID] = p
		if len(rec.RecentFinishedTasks) > 0 {
			list := make([]*finishedSubTurn, 0, len(rec.RecentFinishedTasks))
			for i := range rec.RecentFinishedTasks {
				cp := rec.RecentFinishedTasks[i]
				if cp.TaskID == "" {
					continue
				}
				if cp.Model != nil {
					mc := *cp.Model
					cp.Model = &mc
				}
				cp.SteerHistory = cloneBgSteers(cp.SteerHistory)
				cp.LastParts = nil
				list = append(list, &cp)
				if len(list) >= maxFinishedSubTurnsPerSession {
					break
				}
			}
			if len(list) > 0 {
				a.finishedSubTurns[rec.ID] = list
			}
			rec.RecentFinishedTasks = nil
		}
		a.recoverInterrupted(&rec)
		// 启动扫描仅保留轻量元数据常驻内存，完整 Messages 立即释放并按需通过 LRU 懒加载
		syncRecordMetaLocked(&rec)
		rec.Messages = nil
		rec.messagesEvicted = true
		a.removeLRULocked(rec.ID)
		loadedCount++
		return nil
	})
	// 启动批量扫描历史 JSON 后归还一次性临时解析缓冲内存给操作系统
	if loadedCount >= 16 {
		debug.FreeOSMemory()
	}
}

func newSessionID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("link_%d_%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

func (a *CLIHub) jsonPath(nodeID, projectDir, sessionID string) string {
	nodeFolder := sanitizeSegment(strings.ToLower(nodeID), "mac")
	projFolder := projectFolderName(projectDir)
	fileName := sanitizeSegment(sessionID, "session") + ".json"
	return filepath.Join(a.chatsDir, nodeFolder, projFolder, fileName)
}

func (a *CLIHub) pruneEmptyDirs(dir string) {
	cur := filepath.Clean(dir)
	for cur != a.chatsDir && strings.HasPrefix(cur, a.chatsDir+string(filepath.Separator)) {
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > 0 {
			break
		}
		if err := os.Remove(cur); err != nil {
			break
		}
		cur = filepath.Dir(cur)
	}
}

// saveLocked 要求调用方已持有 a.mu，把纯文本会话记录原子写入 <chatsDir>/<电脑>/<项目>/<sessionID>.json
func (a *CLIHub) saveLocked(rec *cliSessionRecord) error {
	if err := a.ensureMessagesLoadedLocked(rec); err != nil {
		return err
	}
	capMessagesForPersist(rec.Messages)
	syncRecordMetaLocked(rec)
	target := a.jsonPath(rec.NodeID, rec.ProjectDir, rec.ID)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	snapshot := *rec
	snapshot.ActiveTasks = a.activeTasksLocked(rec.ID)
	snapshot.QueuedItems = a.queuedItemsLocked(rec.ID)
	snapshot.QueuedCount = len(snapshot.QueuedItems)
	if fins := a.finishedSubTurns[rec.ID]; len(fins) > 0 {
		snapshot.RecentFinishedTasks = make([]finishedSubTurn, 0, len(fins))
		for _, f := range fins {
			if f == nil {
				continue
			}
			cp := *f
			if f.Model != nil {
				mc := *f.Model
				cp.Model = &mc
			}
			cp.SteerHistory = cloneBgSteers(f.SteerHistory)
			cp.LastParts = nil
			snapshot.RecentFinishedTasks = append(snapshot.RecentFinishedTasks, cp)
		}
	} else {
		snapshot.RecentFinishedTasks = nil
	}
	b, err := json.MarshalIndent(&snapshot, "", "  ")
	if err != nil {
		return err
	}
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if prev, ok := a.paths[rec.ID]; ok && prev != target {
		_ = os.Remove(prev)
		a.pruneEmptyDirs(filepath.Dir(prev))
		if a.fts != nil {
			a.fts.NotifySessionSaved(prev)
		}
	}
	a.paths[rec.ID] = target
	a.touchLRULocked(rec.ID)
	a.evictColdSessionsLocked(rec.ID)
	if a.fts != nil {
		a.fts.NotifySessionSaved(target)
	}
	return nil
}

func isCriticalSSEEvent(evType string) bool {
	switch evType {
	case "session.user.message",
		"session.execution.started",
		"session.execution.succeeded",
		"session.execution.failed",
		"session.execution.interrupted",
		"session.task.started",
		"session.task.finished",
		"session.queue.changed",
		"session.list.changed",
		"continuity.changed",
		"automations.changed",
		"assistants.changed",
		"todos.changed":
		return true
	default:
		return false
	}
}

// PublishEvent 对外暴露事件广播入口，供自动化调度器等模块实时推送状态变更
func (a *CLIHub) PublishEvent(evType string, data map[string]any) {
	a.publishSSE(evType, data)
}

func (a *CLIHub) publishSSE(evType string, data map[string]any) {
	payload, err := json.Marshal(map[string]any{
		"type": evType,
		"data": data,
	})
	if err != nil {
		return
	}
	critical := isCriticalSSEEvent(evType)
	a.sseMu.Lock()
	defer a.sseMu.Unlock()
	for ch := range a.sseSubs {
		select {
		case ch <- payload:
		default:
			if critical {
				// 关键生命周期事件绝不丢弃：淘汰一条最旧缓存事件后重新入队
				select {
				case <-ch:
				default:
				}
				select {
				case ch <- payload:
				default:
				}
			}
		}
	}
}

func latestToolHintFromParts(parts []HubPart) string {
	for i := len(parts) - 1; i >= 0; i-- {
		if parts[i].Type == "tool" && parts[i].Status == "running" && parts[i].ToolName != "" {
			return parts[i].ToolName
		}
	}
	return ""
}

func (a *CLIHub) activeTasksLocked(id string) []HubActiveTask {
	out := make([]HubActiveTask, 0, 1+len(a.subTurns[id]))
	if meta := a.mainTurnMeta[id]; meta != nil {
		cp := *meta
		cp.LiveState = cloneHubLiveState(meta.LiveState)
		if live := a.activeTurns[id]; live != nil {
			cp.CurrentStep = latestToolHintFromParts(live.Parts)
		}
		out = append(out, cp)
	} else if live := a.activeTurns[id]; live != nil {
		out = append(out, HubActiveTask{
			TaskID:             "main",
			AssistantMessageID: live.ID,
			ReplyToID:          live.ReplyToID,
			Label:              live.TaskLabel,
			CurrentStep:        latestToolHintFromParts(live.Parts),
			StartedAt:          live.CreatedAt,
			Parallel:           false,
		})
	}
	for _, st := range a.subTurns[id] {
		if st != nil {
			cp := st.meta
			cp.LiveState = cloneHubLiveState(st.meta.LiveState)
			if st.msg != nil {
				cp.CurrentStep = latestToolHintFromParts(st.msg.Parts)
			}
			out = append(out, cp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt != out[j].StartedAt {
			return out[i].StartedAt < out[j].StartedAt
		}
		return out[i].TaskID < out[j].TaskID
	})
	return out
}

func (a *CLIHub) queuedItemsLocked(id string) []HubQueuedPrompt {
	q := a.queuedTurns[id]
	if len(q) == 0 {
		return nil
	}
	out := make([]HubQueuedPrompt, 0, len(q))
	for _, item := range q {
		if item == nil {
			continue
		}
		preview := strings.Join(strings.Fields(strings.TrimSpace(item.text)), " ")
		if preview == "" && len(item.images) > 0 {
			preview = fmt.Sprintf("[%d 个附件]", len(item.images))
		}
		out = append(out, HubQueuedPrompt{
			QueueID:       item.id,
			UserMessageID: item.userMessageID,
			Text:          item.text,
			Preview:       truncateRunes(preview, 44),
			EnqueuedAt:    item.enqueuedAt,
			ImageCount:    len(item.images),
		})
	}
	return out
}

func (a *CLIHub) earliestBusyStartedLocked(id string) int64 {
	var earliest int64
	for _, t := range a.activeTasksLocked(id) {
		if t.StartedAt > 0 && (earliest == 0 || t.StartedAt < earliest) {
			earliest = t.StartedAt
		}
	}
	return earliest
}

func (a *CLIHub) totalActiveParallelLocked() int {
	total := 0
	for _, m := range a.subTurns {
		total += len(m)
	}
	return total
}

// 只有真正完成的末条回复代表新结果；改名、移目录不会制造未读。
func sessionSummary(rec *cliSessionRecord) HubSession {
	hs := rec.HubSession
	if hs.Busy {
		return hs
	}
	if rec.messagesEvicted {
		if rec.metaOutcome != "" {
			hs.Outcome = rec.metaOutcome
			hs.ResultID = rec.metaResultID
			hs.ResultAt = rec.metaResultAt
		}
		return hs
	}
	if len(rec.Messages) == 0 {
		return hs
	}
	m := rec.Messages[len(rec.Messages)-1]
	switch m.Role {
	case "assistant":
		hs.Outcome = "succeeded"
	case "error":
		hs.Outcome = "failed"
		if m.Text == "已中止生成" {
			hs.Outcome = "interrupted"
		}
	default:
		return hs
	}
	hs.ResultID = m.ID
	hs.ResultAt = m.CreatedAt
	return hs
}

func (a *CLIHub) sessionSummaryLocked(rec *cliSessionRecord) HubSession {
	hs := sessionSummary(rec)
	activeTasks := a.activeTasksLocked(rec.ID)
	queued := a.queuedItemsLocked(rec.ID)
	hasMain := a.turnDone[rec.ID] != nil || a.activeTurns[rec.ID] != nil
	if len(activeTasks) > 0 {
		hs.ActiveTasks = activeTasks
	} else {
		hs.ActiveTasks = nil
	}
	if hasMain {
		hs.Busy = true
		hs.Outcome = ""
		hs.ResultID = ""
		hs.ResultAt = 0
		if meta := a.mainTurnMeta[rec.ID]; meta != nil && meta.StartedAt > 0 {
			hs.BusyStartedAt = meta.StartedAt
		}
	}
	if len(queued) > 0 {
		hs.QueuedCount = len(queued)
		hs.QueuedItems = queued
	} else {
		hs.QueuedCount = 0
		hs.QueuedItems = nil
	}
	return hs
}

func (a *CLIHub) ListSessions(ctx context.Context) ([]HubSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]HubSession, 0, len(a.sessions))
	for _, rec := range a.sessions {
		out = append(out, a.sessionSummaryLocked(rec))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out, nil
}

func (a *CLIHub) CreateSession(ctx context.Context, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error) {
	return a.createSessionInternal(ctx, title, nodeID, projectDir, model, false, "")
}

// CreateHiddenSession 创建不展示在用户左侧对话栏的后台内部会话（用于自动化巡检、子任务等）
func (a *CLIHub) CreateHiddenSession(ctx context.Context, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error) {
	return a.createSessionInternal(ctx, title, nodeID, projectDir, model, true, "")
}

// CreateAssistantSession 创建绑定到指定专属助理的常驻会话
func (a *CLIHub) CreateAssistantSession(ctx context.Context, assistantID, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error) {
	return a.createSessionInternal(ctx, title, nodeID, projectDir, model, false, strings.TrimSpace(assistantID))
}

// GetSessionInfo 返回指定会话的摘要与消息条数（用于专属助理实时状态汇总）
func (a *CLIHub) GetSessionInfo(id string) (HubSession, int, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.sessions[id]
	if !ok {
		return HubSession{}, 0, false
	}
	return a.sessionSummaryLocked(rec), a.messageCountLocked(rec), true
}

func (a *CLIHub) createSessionInternal(ctx context.Context, title, nodeID, projectDir string, model *ModelRef, hidden bool, assistantID string) (*HubSession, error) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		if a.nodes != nil {
			nodeID = a.nodes.DefaultNodeID()
		} else {
			nodeID = "mac"
		}
	} else if a.nodes != nil {
		if cfg, ok := a.nodes.ResolveNode(nodeID); ok {
			nodeID = cfg.ID
		}
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "新对话"
	}
	now := time.Now().UnixMilli()
	rec := &cliSessionRecord{
		HubSession: HubSession{
			ID:             newSessionID(),
			Title:          title,
			CreatedAt:      now,
			UpdatedAt:      now,
			Hidden:         hidden,
			AssistantID:    assistantID,
			NodeID:         nodeID,
			ProjectDir:     projectDir,
			HomeNodeID:     nodeID,
			HomeProjectDir: projectDir,
			Model:          model,
		},
		Messages: []HubMessage{},
	}

	a.mu.Lock()
	a.sessions[rec.ID] = rec
	if err := a.saveLocked(rec); err != nil {
		delete(a.sessions, rec.ID)
		a.removeLRULocked(rec.ID)
		a.mu.Unlock()
		return nil, err
	}
	hs := rec.HubSession
	a.mu.Unlock()
	if !hidden {
		a.publishSSE("session.list.changed", map[string]any{"sessionID": hs.ID, "action": "created"})
	}
	return &hs, nil
}

// SetSessionHidden 切换会话的后台隐藏状态（隐藏后不在用户左侧会话栏展示，仍可通过会话 ID 读取与溯源）
func (a *CLIHub) SetSessionHidden(ctx context.Context, id string, hidden bool) error {
	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return fmt.Errorf("会话不存在: %s", id)
	}
	rec.Hidden = hidden
	err := a.saveLocked(rec)
	a.mu.Unlock()
	if err == nil {
		act := "unhidden"
		if hidden {
			act = "hidden"
		}
		a.publishSSE("session.list.changed", map[string]any{"sessionID": id, "action": act})
	}
	return err
}

// SetSessionOrigin 将后台子会话持久化绑定到派发来源主会话 ID（避免自动化自删后无法回溯主会话）
func (a *CLIHub) SetSessionOrigin(ctx context.Context, id, originSessionID string) error {
	originSessionID = strings.TrimSpace(originSessionID)
	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return fmt.Errorf("会话不存在: %s", id)
	}
	rec.OriginSessionID = originSessionID
	err := a.saveLocked(rec)
	a.mu.Unlock()
	return err
}

func (a *CLIHub) GetSession(ctx context.Context, id string) (*HubSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.sessions[id]
	if !ok {
		return nil, fmt.Errorf("会话不存在: %s", id)
	}
	hs := a.sessionSummaryLocked(rec)
	return &hs, nil
}

func (a *CLIHub) UpdateSession(ctx context.Context, id string, title *string, nodeID, projectDir *string, model *ModelRef) error {
	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return fmt.Errorf("会话不存在: %s", id)
	}
	if title != nil && strings.TrimSpace(*title) != "" {
		rec.Title = strings.TrimSpace(*title)
	}
	// 切换运行机器或工作目录前，若历史会话尚未记录左侧固定归属，则先冻结原归属位置，避免对话在左侧目录树跳槽
	if (nodeID != nil && *nodeID != "") || projectDir != nil {
		if rec.HomeNodeID == "" {
			rec.HomeNodeID = rec.NodeID
			if rec.HomeNodeID == "" {
				rec.HomeNodeID = "mac"
			}
			rec.HomeProjectDir = rec.ProjectDir
		}
	}
	if nodeID != nil && *nodeID != "" {
		rec.NodeID = *nodeID
	}
	if projectDir != nil {
		rec.ProjectDir = *projectDir
	}
	if model != nil && model.ID != "" {
		rec.Model = model
	}
	rec.UpdatedAt = time.Now().UnixMilli()
	err := a.saveLocked(rec)
	a.mu.Unlock()
	if err == nil {
		a.publishSSE("session.list.changed", map[string]any{"sessionID": id, "action": "updated"})
	}
	return err
}

// SetSessionArchived 将会话归档或从归档恢复（保留全部历史记录与磁盘文件，不删除数据）
func (a *CLIHub) SetSessionArchived(ctx context.Context, id string, archived bool) error {
	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return fmt.Errorf("会话不存在: %s", id)
	}
	var cancelFns []context.CancelFunc
	if archived {
		if fn := a.cancels[id]; fn != nil {
			cancelFns = append(cancelFns, fn)
		}
		for _, st := range a.subTurns[id] {
			if st != nil {
				st.steering = false
				st.pendingSteers = nil
				if st.cancel != nil {
					cancelFns = append(cancelFns, st.cancel)
				}
			}
		}
		delete(a.finishedSubTurns, id)
		delete(a.queuedTurns, id)
		rec.Busy = false
		rec.BusyStartedAt = 0
		rec.Archived = true
		rec.ArchivedAt = time.Now().UnixMilli()
	} else {
		rec.Archived = false
		rec.ArchivedAt = 0
	}
	err := a.saveLocked(rec)
	a.mu.Unlock()
	for _, fn := range cancelFns {
		fn()
	}
	if archived {
		a.discard(id)
	}
	if err == nil {
		act := "unarchived"
		if archived {
			act = "archived"
		}
		a.publishSSE("session.list.changed", map[string]any{"sessionID": id, "action": act})
	}
	return err
}

func (a *CLIHub) DeleteSession(ctx context.Context, id string) error {
	a.mu.Lock()
	var cancelFns []context.CancelFunc
	if cancel, ok := a.cancels[id]; ok {
		cancelFns = append(cancelFns, cancel)
		delete(a.cancels, id)
	}
	for _, st := range a.subTurns[id] {
		if st != nil && st.cancel != nil {
			cancelFns = append(cancelFns, st.cancel)
		}
	}
	delete(a.subTurns, id)
	delete(a.finishedSubTurns, id)
	delete(a.queuedTurns, id)
	delete(a.activeTurns, id)
	delete(a.mainTurnMeta, id)
	a.removeLRULocked(id)
	var deletedPath string
	if prev, ok := a.paths[id]; ok {
		deletedPath = prev
		_ = os.Remove(prev)
		a.pruneEmptyDirs(filepath.Dir(prev))
		delete(a.paths, id)
	}
	fts := a.fts
	_ = os.Remove(a.checkpointPath(id))
	delete(a.sessions, id)
	a.mu.Unlock()
	for _, fn := range cancelFns {
		fn()
	}
	a.discard(id)
	if fts != nil && deletedPath != "" {
		fts.NotifySessionSaved(deletedPath)
	}
	a.publishSSE("session.list.changed", map[string]any{"sessionID": id, "action": "deleted"})
	return nil
}

func cloneHubMessage(m *HubMessage) HubMessage {
	cp := *m
	if len(m.Parts) > 0 {
		cp.Parts = make([]HubPart, len(m.Parts))
		for i, p := range m.Parts {
			cp.Parts[i] = p
			if len(p.SubTools) > 0 {
				cp.Parts[i].SubTools = append([]string(nil), p.SubTools...)
			}
		}
	}
	return cp
}

// insertBeforeQueuedIdxLocked 返回第一条处于忙时待合批队列中的用户消息在 rec.Messages 里的下标；
// 若当前没有排队消息则返回 len(rec.Messages)，确保正在执行或刚完成的上一轮回复始终位于后续排队消息之前，不被顶乱时间线。
func (a *CLIHub) insertBeforeQueuedIdxLocked(rec *cliSessionRecord, id string) int {
	if rec == nil {
		return 0
	}
	q := a.queuedTurns[id]
	if len(q) == 0 {
		return len(rec.Messages)
	}
	queuedIDs := make(map[string]struct{}, len(q))
	for _, it := range q {
		if it != nil && it.userMessageID != "" {
			queuedIDs[it.userMessageID] = struct{}{}
		}
	}
	if len(queuedIDs) == 0 {
		return len(rec.Messages)
	}
	for i, m := range rec.Messages {
		if _, ok := queuedIDs[m.ID]; ok {
			return i
		}
	}
	return len(rec.Messages)
}

func (a *CLIHub) GetMessages(ctx context.Context, id string) ([]HubMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.sessions[id]
	if !ok {
		return nil, fmt.Errorf("会话不存在: %s", id)
	}
	if err := a.ensureMessagesLoadedLocked(rec); err != nil {
		return nil, err
	}
	// 仅在前台聊天流中呈现主线正在生成的回复；若用户忙时连发了新消息排队，
	// 正在生成的上一轮回复必须插在排队新消息之前，避免新消息被顶到旧回复上方。
	live := a.activeTurns[id]
	if live == nil {
		out := make([]HubMessage, len(rec.Messages))
		copy(out, rec.Messages)
		return out, nil
	}
	ins := a.insertBeforeQueuedIdxLocked(rec, id)
	out := make([]HubMessage, 0, len(rec.Messages)+1)
	out = append(out, rec.Messages[:ins]...)
	out = append(out, cloneHubMessage(live))
	out = append(out, rec.Messages[ins:]...)
	return out, nil
}

// recordFinishedSubTurnLocked 将已完成/取消/失败的后台任务轻量元数据写入近期完成缓存（最新在前，上限 20 条，不持有任何进程）。
func (a *CLIHub) recordFinishedSubTurnLocked(sessionID string, item *finishedSubTurn) {
	if sessionID == "" || item == nil || strings.TrimSpace(item.TaskID) == "" {
		return
	}
	cp := *item
	if item.Model != nil {
		mc := *item.Model
		cp.Model = &mc
	}
	cp.SteerHistory = cloneBgSteers(item.SteerHistory)
	if len(item.LastParts) > 0 {
		cp.LastParts = sanitizePartsForTaskDetail(item.LastParts)
	}
	existing := a.finishedSubTurns[sessionID]
	next := make([]*finishedSubTurn, 0, len(existing)+1)
	next = append(next, &cp)
	for _, prev := range existing {
		if prev == nil || prev.TaskID == cp.TaskID {
			continue
		}
		next = append(next, prev)
		if len(next) >= maxFinishedSubTurnsPerSession {
			break
		}
	}
	a.finishedSubTurns[sessionID] = next
}

// RecentFinishedBackgroundTasks 返回指定会话近期已完成的后台任务摘要列表（按完成时间倒序）。
func (a *CLIHub) RecentFinishedBackgroundTasks(sessionID string) []HubFinishedTask {
	a.mu.Lock()
	fins := a.finishedSubTurns[sessionID]
	if len(fins) == 0 {
		a.mu.Unlock()
		return []HubFinishedTask{}
	}
	out := make([]HubFinishedTask, 0, len(fins))
	for _, f := range fins {
		if f == nil {
			continue
		}
		out = append(out, HubFinishedTask{
			TaskID:     f.TaskID,
			Label:      f.Label,
			Status:     f.Status,
			StartedAt:  f.StartedAt,
			FinishedAt: f.FinishedAt,
			NodeID:     f.NodeID,
			ProjectDir: f.ProjectDir,
			Summary:    truncateRunes(strings.Join(strings.Fields(strings.TrimSpace(f.LastDelivery)), " "), 120),
			HasThread:  strings.TrimSpace(f.ThreadID) != "",
		})
	}
	a.mu.Unlock()
	return out
}

// ActiveBackgroundWorkersPrompt 返回当前会话正在后台静默执行的派发子任务及近期已完成可续接任务列表，供主助理实时感知与调度。
func (a *CLIHub) ActiveBackgroundWorkersPrompt(sessionID string) string {
	a.mu.Lock()
	subs := a.subTurns[sessionID]
	fins := a.finishedSubTurns[sessionID]
	var boundAstID string
	if rec := a.sessions[sessionID]; rec != nil {
		boundAstID = rec.AssistantID
	}
	if len(subs) == 0 && len(fins) == 0 {
		a.mu.Unlock()
		return ""
	}
	tasks := make([]HubActiveTask, 0, len(subs))
	for _, st := range subs {
		if st == nil {
			continue
		}
		cp := st.meta
		cp.LiveState = cloneHubLiveState(st.meta.LiveState)
		if st.msg != nil {
			cp.CurrentStep = latestToolHintFromParts(st.msg.Parts)
		}
		tasks = append(tasks, cp)
	}
	recent := make([]finishedSubTurn, 0, 5)
	for _, f := range fins {
		if f == nil {
			continue
		}
		recent = append(recent, *f)
		if len(recent) >= 5 {
			break
		}
	}
	astMgr := a.assistants
	a.mu.Unlock()

	slug := "<slug>"
	if boundAstID != "" && astMgr != nil {
		if s := astMgr.SlugByID(boundAstID); s != "" {
			slug = s
		}
	}

	var b strings.Builder
	if len(tasks) > 0 {
		sort.Slice(tasks, func(i, j int) bool { return tasks[i].StartedAt < tasks[j].StartedAt })
		b.WriteString(fmt.Sprintf("\n<ACTIVE_BACKGROUND_WORKERS note=\"以下由你派发的后台子任务正在并行运行；用户若追问进度可直接汇报，若对某任务提出补充、修改或加做请优先执行 `link-assistant send %s <taskId> \\\"<补充说明>\\\"` 在原上下文中传话（切勿动不动 cancel 重派），仅明确要彻底放弃时才执行 `link-assistant cancel %s <taskId>`\">\n", slug, slug))
		now := time.Now().UnixMilli()
		for _, t := range tasks {
			sec := (now - t.StartedAt) / 1000
			if sec < 0 {
				sec = 0
			}
			step := ""
			if t.LiveState != nil && strings.TrimSpace(t.LiveState.Detail) != "" && t.LiveState.Kind != "thinking" {
				step = "，当前状态: " + t.LiveState.Detail
				if t.LiveState.Kind == "subagent" && t.LiveState.SubagentSteps > 0 {
					step += fmt.Sprintf("（第 %d 步）", t.LiveState.SubagentSteps)
				}
			} else if t.CurrentStep != "" {
				step = "，当前步骤: " + t.CurrentStep
			}
			b.WriteString(fmt.Sprintf("- taskId=%s | 标题=%s | 已运行 %ds%s\n", t.TaskID, t.Label, sec, step))
		}
		b.WriteString("</ACTIVE_BACKGROUND_WORKERS>\n")
	}
	if len(recent) > 0 {
		b.WriteString(fmt.Sprintf("\n<RECENT_FINISHED_BACKGROUND_WORKERS note=\"以下为近期已完成的后台任务，若用户紧接着对其中某项提出追问、补充或顺便再改一下，请优先执行 `link-assistant send %s <taskId> \\\"<追问或补充>\\\"` 按原脉络续接（无需重新 dispatch）\">\n", slug))
		for _, f := range recent {
			stLabel := "已完成"
			switch f.Status {
			case "failed":
				stLabel = "失败"
			case "interrupted":
				stLabel = "已取消"
			}
			finTime := time.UnixMilli(f.FinishedAt).Format("15:04")
			b.WriteString(fmt.Sprintf("- taskId=%s | 标题=%s | 状态=%s | 完成于 %s\n", f.TaskID, f.Label, stLabel, finTime))
		}
		b.WriteString("</RECENT_FINISHED_BACKGROUND_WORKERS>\n")
	}
	return b.String()
}

// GetActiveTaskSnapshot 返回指定后台子任务的实时进度消息快照（供用户点击后台状态条查看进展）。
func (a *CLIHub) GetActiveTaskSnapshot(sessionID, taskID string) (*HubActiveTask, *HubMessage, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if subs := a.subTurns[sessionID]; subs != nil {
		if st := subs[taskID]; st != nil {
			meta := st.meta
			meta.LiveState = cloneHubLiveState(st.meta.LiveState)
			if st.msg != nil {
				meta.CurrentStep = latestToolHintFromParts(st.msg.Parts)
				cp := cloneHubMessage(st.msg)
				return &meta, &cp, true
			}
			return &meta, nil, true
		}
	}
	return nil, nil, false
}

func cloneBgSteers(src []HubBackgroundTaskSteer) []HubBackgroundTaskSteer {
	if len(src) == 0 {
		return []HubBackgroundTaskSteer{}
	}
	start := 0
	if len(src) > maxTaskDetailSteerHistory {
		start = len(src) - maxTaskDetailSteerHistory
	}
	out := make([]HubBackgroundTaskSteer, 0, len(src)-start)
	for _, it := range src[start:] {
		out = append(out, HubBackgroundTaskSteer{
			Message:    truncateRunes(strings.TrimSpace(it.Message), 400),
			EnqueuedAt: it.EnqueuedAt,
			Applied:    it.Applied,
		})
	}
	return out
}

func truncateDetailString(s string, maxRunes int, suffix string) string {
	if maxRunes <= 0 || s == "" {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + suffix
}

func sanitizeToolInputForDetail(raw any, depth int) any {
	if raw == nil {
		return nil
	}
	if depth > 4 {
		return "…"
	}
	switch v := raw.(type) {
	case string:
		return truncateDetailString(v, maxTaskDetailToolInputStringRunes, "…")
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			if k == "plan" {
				if ps, ok := val.(string); ok {
					out[k] = truncateDetailString(ps, 4000, "\n…（方案已截断）")
					continue
				}
			}
			out[k] = sanitizeToolInputForDetail(val, depth+1)
		}
		return out
	case []any:
		limit := len(v)
		if limit > 30 {
			limit = 30
		}
		out := make([]any, 0, limit)
		for i := 0; i < limit; i++ {
			out = append(out, sanitizeToolInputForDetail(v[i], depth+1))
		}
		return out
	case []map[string]any:
		limit := len(v)
		if limit > 30 {
			limit = 30
		}
		out := make([]map[string]any, 0, limit)
		for i := 0; i < limit; i++ {
			if m, ok := sanitizeToolInputForDetail(v[i], depth+1).(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case []string:
		limit := len(v)
		if limit > 30 {
			limit = 30
		}
		out := make([]string, 0, limit)
		for i := 0; i < limit; i++ {
			out = append(out, truncateDetailString(v[i], 300, "…"))
		}
		return out
	default:
		return v
	}
}

// sanitizePartsForTaskDetail 深拷贝并安全截断后台任务详情中的 Parts，防止超长工具输出撑大轮询响应并消除并发读写竞态。
func sanitizePartsForTaskDetail(parts []HubPart) []HubPart {
	if len(parts) == 0 {
		return []HubPart{}
	}
	start := 0
	if len(parts) > maxTaskDetailParts {
		start = len(parts) - maxTaskDetailParts
	}
	out := make([]HubPart, 0, len(parts)-start)
	for _, p := range parts[start:] {
		cp := HubPart{
			Type:     p.Type,
			ToolID:   p.ToolID,
			ToolName: p.ToolName,
			Status:   p.Status,
		}
		if len(p.SubTools) > 0 {
			cp.SubTools = append([]string(nil), p.SubTools...)
		}
		switch p.Type {
		case "tool":
			cp.Input = sanitizeToolInputForDetail(p.Input, 0)
			cp.Output = truncateDetailString(p.Output, maxTaskDetailToolOutputRunes, "\n…（输出已截断）")
			cp.DetailOmitted = false
		case "reasoning":
			cp.Text = truncateDetailString(p.Text, maxTaskDetailReasoningRunes, "\n…（思考已截断）")
		case "text":
			txt := p.Text
			if strings.Contains(txt, "<voice_") {
				cleaned := cleanVoiceTagsForDisplay([]HubPart{{Type: "text", Text: txt}})
				if len(cleaned) > 0 {
					txt = cleaned[0].Text
				}
			}
			cp.Text = truncateDetailString(txt, maxTaskDetailTextRunes, "\n…（正文已截断）")
		default:
			cp.Text = truncateDetailString(p.Text, maxTaskDetailTextRunes, "…")
		}
		out = append(out, cp)
	}
	return out
}

// finalizeToolPartStatuses 将历史/已结束轮次中仍处于 running 状态的工具收敛为终态，避免前端抽屉长期显示旋转图标。
func finalizeToolPartStatuses(parts []HubPart, terminalToolStatus string) []HubPart {
	if len(parts) == 0 {
		return nil
	}
	out := make([]HubPart, len(parts))
	for i, p := range parts {
		out[i] = p
		if len(p.SubTools) > 0 {
			out[i].SubTools = append([]string(nil), p.SubTools...)
		}
		if out[i].Type == "tool" && out[i].Status == "running" {
			out[i].Status = terminalToolStatus
		}
	}
	return out
}

func normalizeBgDetailStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "running":
		return "running"
	case "succeeded", "completed":
		return "completed"
	case "interrupted", "canceled", "cancelled":
		return "canceled"
	case "failed", "error":
		return "failed"
	default:
		return "completed"
	}
}

func terminalLiveStateForDetail(status, errNote string, finishedAt int64) *HubLiveState {
	switch status {
	case "canceled":
		return &HubLiveState{
			Kind:           "canceled",
			Title:          "已取消",
			Detail:         "该后台任务已取消",
			LastActivityAt: finishedAt,
		}
	case "failed":
		detail := strings.TrimSpace(errNote)
		if detail == "" {
			detail = "后台任务执行失败"
		}
		return &HubLiveState{
			Kind:           "failed",
			Title:          "执行失败",
			Detail:         truncateRunes(detail, 120),
			LastActivityAt: finishedAt,
		}
	default:
		return &HubLiveState{
			Kind:           "completed",
			Title:          "已完成",
			Detail:         "后台任务已完成并交付结果",
			LastActivityAt: finishedAt,
		}
	}
}

func findTaskMessagesLocked(rec *cliSessionRecord, taskID, preferredMsgID string) (*HubMessage, *HubMessage) {
	if rec == nil || len(rec.Messages) == 0 {
		return nil, nil
	}
	var astMsg *HubMessage
	var errMsg *HubMessage
	if preferredMsgID != "" {
		for i := len(rec.Messages) - 1; i >= 0; i-- {
			m := &rec.Messages[i]
			if m.ID == preferredMsgID {
				if m.Role == "error" {
					errMsg = m
				} else {
					astMsg = m
				}
				break
			}
		}
	}
	for i := len(rec.Messages) - 1; i >= 0; i-- {
		m := &rec.Messages[i]
		if m.TaskID != taskID {
			continue
		}
		if m.Role == "assistant" && astMsg == nil {
			astMsg = m
		} else if m.Role == "error" && errMsg == nil {
			errMsg = m
		}
		if astMsg != nil && errMsg != nil {
			break
		}
	}
	return astMsg, errMsg
}

// GetBackgroundTaskDetail 返回指定会话中后台任务的实时或已完成详情快照（深拷贝、线程安全）。
// 依次查找运行中 activeSubTurn、近期完成缓存 finishedSubTurns 及会话已落盘历史消息；均未命中时返回 ErrBackgroundTaskNotFound。
func (a *CLIHub) GetBackgroundTaskDetail(sessionID, taskID string) (*HubBackgroundTaskDetail, error) {
	taskID = strings.TrimSpace(taskID)
	if taskID == "" {
		return nil, fmt.Errorf("%w: 缺少 taskId", ErrBackgroundTaskNotFound)
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	rec, ok := a.sessions[sessionID]
	if !ok {
		return nil, fmt.Errorf("会话不存在: %s", sessionID)
	}
	now := time.Now().UnixMilli()

	// 1. 正在运行的后台子任务
	if subs := a.subTurns[sessionID]; subs != nil {
		if st := subs[taskID]; st != nil {
			elapsed := now - st.meta.StartedAt
			if elapsed < 0 {
				elapsed = 0
			}
			var combined []HubPart
			if len(st.priorParts) > 0 {
				combined = append(combined, st.priorParts...)
			}
			var curStep string
			if st.msg != nil {
				curStep = latestToolHintFromParts(st.msg.Parts)
				if len(st.msg.Parts) > 0 {
					combined = append(combined, st.msg.Parts...)
				}
			}
			steers := cloneBgSteers(st.steerHistory)
			for _, ps := range st.pendingSteers {
				steers = append(steers, HubBackgroundTaskSteer{
					Message:    truncateRunes(strings.TrimSpace(ps.message), 400),
					EnqueuedAt: ps.enqueuedAt,
					Applied:    false,
				})
			}
			prompt := truncateRunes(strings.TrimSpace(firstNonEmptyString(st.displayPrompt, st.initialPrompt, st.userText)), 1200)
			return &HubBackgroundTaskDetail{
				SessionID:          sessionID,
				TaskID:             taskID,
				AssistantMessageID: st.meta.AssistantMessageID,
				Label:              st.meta.Label,
				Status:             "running",
				StartedAt:          st.meta.StartedAt,
				ElapsedMs:          elapsed,
				NodeID:             st.nodeID,
				ProjectDir:         st.projectDir,
				CurrentStep:        curStep,
				LiveState:          cloneHubLiveState(st.meta.LiveState),
				Prompt:             prompt,
				Steers:             steers,
				Parts:              sanitizePartsForTaskDetail(combined),
				CanFollowUp:        !rec.Archived,
				CanCancel:          true,
				UpdatedAt:          now,
			}, nil
		}
	}

	// 2. 近期已完成缓存（支持查看刚跑完/失败/取消的任务轨迹并直接续接追问）
	for _, fin := range a.finishedSubTurns[sessionID] {
		if fin == nil || fin.TaskID != taskID {
			continue
		}
		status := normalizeBgDetailStatus(fin.Status)
		if len(fin.LastParts) == 0 || fin.MessageID == "" || strings.TrimSpace(fin.LastDelivery) == "" || status != "completed" {
			if err := a.ensureMessagesLoadedLocked(rec); err != nil {
				return nil, err
			}
		}
		astMsg, errMsg := findTaskMessagesLocked(rec, taskID, fin.MessageID)

		var rawParts []HubPart
		if len(fin.LastParts) > 0 {
			rawParts = fin.LastParts
		} else if astMsg != nil && len(astMsg.Parts) > 0 {
			rawParts = astMsg.Parts
		} else if errMsg != nil && strings.TrimSpace(errMsg.Text) != "" {
			rawParts = []HubPart{{Type: "text", Text: errMsg.Text}}
		} else if strings.TrimSpace(fin.LastDelivery) != "" {
			rawParts = []HubPart{{Type: "text", Text: fin.LastDelivery}}
		}

		var errNote string
		if status != "completed" {
			if errMsg != nil && strings.TrimSpace(errMsg.Text) != "" {
				errNote = strings.TrimSpace(errMsg.Text)
			} else if strings.TrimSpace(fin.LastDelivery) != "" {
				errNote = strings.TrimSpace(fin.LastDelivery)
			}
		}

		elapsed := int64(0)
		if fin.StartedAt > 0 && fin.FinishedAt >= fin.StartedAt {
			elapsed = fin.FinishedAt - fin.StartedAt
		}
		msgID := fin.MessageID
		if msgID == "" && astMsg != nil {
			msgID = astMsg.ID
		} else if msgID == "" && errMsg != nil {
			msgID = errMsg.ID
		}
		summary := strings.TrimSpace(fin.LastDelivery)
		if summary == "" && astMsg != nil {
			summary = extractMessagePlainText(*astMsg)
		}
		return &HubBackgroundTaskDetail{
			SessionID:          sessionID,
			TaskID:             taskID,
			AssistantMessageID: msgID,
			Label:              fin.Label,
			Status:             status,
			StartedAt:          fin.StartedAt,
			FinishedAt:         fin.FinishedAt,
			ElapsedMs:          elapsed,
			NodeID:             fin.NodeID,
			ProjectDir:         fin.ProjectDir,
			LiveState:          terminalLiveStateForDetail(status, errNote, fin.FinishedAt),
			Prompt:             truncateRunes(strings.TrimSpace(firstNonEmptyString(fin.InitialPrompt, fin.UserText)), 1200),
			Steers:             cloneBgSteers(fin.SteerHistory),
			Parts:              sanitizePartsForTaskDetail(rawParts),
			Summary:            truncateRunes(summary, 600),
			Error:              truncateRunes(errNote, 400),
			CanFollowUp:        !rec.Archived,
			CanCancel:          false,
			UpdatedAt:          now,
		}, nil
	}

	// 3. 回退检索会话历史已落盘消息（兼容超过近期 20 条上限或重启后遗留历史任务）
	if err := a.ensureMessagesLoadedLocked(rec); err != nil {
		return nil, err
	}
	astMsg, errMsg := findTaskMessagesLocked(rec, taskID, "")
	if astMsg != nil || errMsg != nil {
		status := "completed"
		var finishedAt int64
		var label, msgID, summary, errNote string
		var rawParts []HubPart
		if astMsg != nil {
			finishedAt = astMsg.CreatedAt
			label = astMsg.TaskLabel
			msgID = astMsg.ID
			rawParts = astMsg.Parts
			summary = extractMessagePlainText(*astMsg)
		}
		if errMsg != nil && (astMsg == nil || errMsg.CreatedAt >= astMsg.CreatedAt) {
			finishedAt = errMsg.CreatedAt
			if label == "" {
				label = errMsg.TaskLabel
			}
			if msgID == "" {
				msgID = errMsg.ID
			}
			errNote = strings.TrimSpace(errMsg.Text)
			if strings.Contains(errNote, "已取消") {
				status = "canceled"
			} else {
				status = "failed"
			}
			if len(rawParts) == 0 && errNote != "" {
				rawParts = []HubPart{{Type: "text", Text: errNote}}
			}
		}
		return &HubBackgroundTaskDetail{
			SessionID:          sessionID,
			TaskID:             taskID,
			AssistantMessageID: msgID,
			Label:              label,
			Status:             status,
			FinishedAt:         finishedAt,
			ElapsedMs:          0,
			NodeID:             rec.NodeID,
			ProjectDir:         rec.ProjectDir,
			LiveState:          terminalLiveStateForDetail(status, errNote, finishedAt),
			Steers:             []HubBackgroundTaskSteer{},
			Parts:              sanitizePartsForTaskDetail(rawParts),
			Summary:            truncateRunes(summary, 600),
			Error:              truncateRunes(errNote, 400),
			CanFollowUp:        !rec.Archived,
			CanCancel:          false,
			UpdatedAt:          now,
		}, nil
	}

	return nil, fmt.Errorf("%w: %s", ErrBackgroundTaskNotFound, taskID)
}

func extractMessagePlainText(m HubMessage) string {
	if m.Role == "user" {
		return strings.TrimSpace(m.Text)
	}
	var parts []string
	for _, p := range m.Parts {
		if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
			parts = append(parts, strings.TrimSpace(p.Text))
		}
	}
	if len(parts) == 0 && strings.TrimSpace(m.Text) != "" {
		return strings.TrimSpace(m.Text)
	}
	return strings.Join(parts, "\n")
}

func cleanGeneratedTitle(raw string) string {
	s := strings.TrimSpace(raw)
	// 取最后一行非空有效文本，兼容 CLI 可能附带的日志前缀
	lines := strings.Split(s, "\n")
	picked := ""
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" || strings.HasPrefix(strings.ToLower(l), "fetching") {
			continue
		}
		picked = l
		break
	}
	picked = strings.TrimLeft(picked, "#*-•0123456789.、) ")
	for _, prefix := range []string{"建议标题：", "建议标题:", "标题：", "标题:", "Title:", "title:"} {
		if strings.HasPrefix(picked, prefix) {
			picked = strings.TrimSpace(strings.TrimPrefix(picked, prefix))
			break
		}
	}
	picked = strings.Trim(picked, "\"'“”‘’《》【】「」『』`")
	picked = strings.TrimRight(picked, "。！？.!?：:；;")
	picked = strings.Join(strings.Fields(picked), " ")
	r := []rune(picked)
	if len(r) > 26 {
		picked = string(r[:26])
	}
	return strings.TrimSpace(picked)
}

// buildAutoTitlePrompt 构造面向左侧会话列表快速检索的高密度名词短语命名提示词
func buildAutoTitlePrompt(oldTitle, transcript string) string {
	refLine := ""
	if ot := strings.TrimSpace(oldTitle); ot != "" && ot != "新对话" {
		refLine = fmt.Sprintf("参考旧标题（若含口水词或已偏题请直接舍弃）：%s\n", ot)
	}
	return fmt.Sprintf(
		"请根据以下对话的真实核心对象与主题（若后期主题发生偏移，以后期核心事项为准），生成一个便于在侧边栏一眼定位的中文标题。\n"+
			"命名规则（务必严格遵守）：\n"+
			"1. 名词优先：以 2～4 个高信息密度的核心名词/专有名词组合命名（如系统、项目、设备、模型、模块、文件或业务实体名，英文专有名词保留原样）。\n"+
			"2. 大幅降低非名词含量：尽量少用或不用动词、虚词、介词、修饰语和口语填充词（禁止出现“关于/如何/怎么/帮我/一下/问题/讨论/记录/进行”等废词）；仅在确需区分用途时可在末尾保留极短的 2 字名词化尾词（如 压测/迁移/账单/审批/卡片）。\n"+
			"3. 简短清晰：名词词组间用单个空格或“·”分隔，或紧凑直连；总长度控制在 6～18 个字符左右。\n"+
			"4. 风格示例（好）：AICP7 GLM-5.3-Flash 压测 | TokenHub 渠道单价与成本覆盖 | Link 执行节点卡片 | OA 物料归还与 Teams 提醒\n"+
			"5. 风格示例（避免）：帮我查看一下 AICP7 模型下载进度并讨论部署方案 | 关于优化前端界面展示效果的探讨\n"+
			"%s"+
			"输出格式：只输出最终标题本身，不要引号、不要前缀、不要序号、不要解释、不要末尾标点。\n\n对话摘录：\n%s",
		refLine, transcript,
	)
}

// AutoTitleSession 基于整段对话实际讨论与完成内容，调用轻量模型生成高密度名词定位标题
func (a *CLIHub) AutoTitleSession(ctx context.Context, id string) (string, error) {
	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return "", fmt.Errorf("会话不存在: %s", id)
	}
	if err := a.ensureMessagesLoadedLocked(rec); err != nil {
		a.mu.Unlock()
		return "", err
	}
	msgs := make([]HubMessage, len(rec.Messages))
	copy(msgs, rec.Messages)
	fallbackModel := rec.Model
	oldTitle := rec.Title
	a.mu.Unlock()

	if len(msgs) == 0 {
		return "", errors.New("该对话暂无内容，无法自动命名")
	}

	// 优先覆盖开头意图与最近 8 条实际进展，避免被首句跑偏误导
	var selected []HubMessage
	if len(msgs) <= 10 {
		selected = msgs
	} else {
		selected = append(selected, msgs[:2]...)
		selected = append(selected, msgs[len(msgs)-8:]...)
	}

	var transcript strings.Builder
	for _, m := range selected {
		body := extractMessagePlainText(m)
		if body == "" {
			continue
		}
		roleLabel := "用户"
		if m.Role == "assistant" {
			roleLabel = "助手"
		}
		transcript.WriteString(roleLabel)
		transcript.WriteString("：")
		transcript.WriteString(truncateRunes(body, 280))
		transcript.WriteString("\n")
	}
	if strings.TrimSpace(transcript.String()) == "" {
		return "", errors.New("该对话缺少可摘要文本内容")
	}

	prompt := buildAutoTitlePrompt(oldTitle, transcript.String())

	model, engine, err := a.resolveModel(fallbackModel)
	if err != nil {
		return "", err
	}
	raw, err := engine.title(ctx, prompt, model)
	if err != nil {
		return "", err
	}
	title := cleanGeneratedTitle(raw)
	if title == "" {
		return "", errors.New("模型未返回有效标题")
	}

	if err := a.UpdateSession(ctx, id, &title, nil, nil, nil); err != nil {
		return "", err
	}
	return title, nil
}

// ForkSession 从指定历史消息楼层分叉出独立新会话：保留前置可视化消息记录，并在首轮自动注入分叉上下文供新分支无缝接续
func (a *CLIHub) ForkSession(ctx context.Context, srcID, upToMessageID string) (*HubSession, error) {
	a.mu.Lock()
	src, ok := a.sessions[srcID]
	if !ok {
		a.mu.Unlock()
		return nil, fmt.Errorf("源会话不存在: %s", srcID)
	}
	if err := a.ensureMessagesLoadedLocked(src); err != nil {
		a.mu.Unlock()
		return nil, err
	}

	cutIdx := len(src.Messages) - 1
	if strings.TrimSpace(upToMessageID) != "" {
		found := -1
		for i, m := range src.Messages {
			if m.ID == upToMessageID {
				found = i
				break
			}
		}
		if found < 0 {
			a.mu.Unlock()
			return nil, fmt.Errorf("未找到指定的分叉消息: %s", upToMessageID)
		}
		cutIdx = found
	}

	copied := make([]HubMessage, 0, cutIdx+1)
	for i := 0; i <= cutIdx && i < len(src.Messages); i++ {
		cm := cloneHubMessage(&src.Messages[i])
		cm.ID = newSessionID()
		copied = append(copied, cm)
	}

	// 构造分叉上下文（优先保留靠近分叉点的近期对话，总长控制在 10000 字符内）
	var lines []string
	totalChars := 0
	const maxCtxChars = 10000
	for i := len(copied) - 1; i >= 0; i-- {
		txt := extractMessagePlainText(copied[i])
		if txt == "" {
			continue
		}
		role := "用户"
		if copied[i].Role == "assistant" {
			role = "助手"
		}
		entry := fmt.Sprintf("[%s]: %s", role, truncateRunes(txt, 1200))
		entryLen := len([]rune(entry))
		if totalChars+entryLen > maxCtxChars && len(lines) > 0 {
			break
		}
		lines = append(lines, entry)
		totalChars += entryLen
	}
	for l, r := 0, len(lines)-1; l < r; l, r = l+1, r-1 {
		lines[l], lines[r] = lines[r], lines[l]
	}

	var forkCtx strings.Builder
	if len(lines) > 0 {
		forkCtx.WriteString(fmt.Sprintf("[对话分叉上下文：本对话从历史会话「%s」的第 %d/%d 条消息处分叉而来。以下是分叉点前的历史对话摘录，请直接在此语境下继续响应用户的新请求]:\n",
			src.Title, len(copied), len(src.Messages)))
		forkCtx.WriteString(strings.Join(lines, "\n\n"))
	}

	var modelCopy *ModelRef
	if src.Model != nil {
		mc := *src.Model
		modelCopy = &mc
	}
	baseTitle := strings.TrimSpace(strings.TrimPrefix(src.Title, "⑂ "))
	if baseTitle == "" {
		baseTitle = "分叉对话"
	}
	now := time.Now().UnixMilli()
	homeNode := src.HomeNodeID
	homeDir := src.HomeProjectDir
	if homeNode == "" {
		homeNode = src.NodeID
		homeDir = src.ProjectDir
	}
	newRec := &cliSessionRecord{
		HubSession: HubSession{
			ID:             newSessionID(),
			Title:          "⑂ " + baseTitle,
			CreatedAt:      now,
			UpdatedAt:      now,
			NodeID:         src.NodeID,
			ProjectDir:     src.ProjectDir,
			HomeNodeID:     homeNode,
			HomeProjectDir: homeDir,
			Model:          modelCopy,
			ForkedFrom:     src.ID,
		},
		PendingForkContext: forkCtx.String(),
		Messages:           copied,
	}
	a.sessions[newRec.ID] = newRec
	if err := a.saveLocked(newRec); err != nil {
		delete(a.sessions, newRec.ID)
		a.removeLRULocked(newRec.ID)
		a.mu.Unlock()
		return nil, err
	}
	cp := newRec.HubSession
	a.mu.Unlock()

	a.publishSSE("session.list.changed", map[string]any{"sessionID": cp.ID, "action": "forked"})
	return &cp, nil
}

// BusySessions 返回当前所有正在执行中的活跃会话列表，供防打断安全热更新使用
func (a *CLIHub) BusySessions() []BusySessionInfo {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen := make(map[string]struct{})
	out := make([]BusySessionInfo, 0)
	for id, rec := range a.sessions {
		if rec == nil {
			continue
		}
		_, hasActive := a.activeTurns[id]
		_, hasCancel := a.cancels[id]
		hasSubs := len(a.subTurns[id]) > 0
		hasQueue := len(a.queuedTurns[id]) > 0
		if rec.Busy || hasActive || hasCancel || hasSubs || hasQueue {
			seen[id] = struct{}{}
			startedAt := rec.BusyStartedAt
			if earliest := a.earliestBusyStartedLocked(id); earliest > 0 && (startedAt == 0 || earliest < startedAt) {
				startedAt = earliest
			}
			out = append(out, BusySessionInfo{
				ID:            rec.ID,
				Title:         rec.Title,
				NodeID:        rec.NodeID,
				BusyStartedAt: startedAt,
			})
		}
	}
	for id := range a.activeTurns {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, BusySessionInfo{ID: id})
	}
	for id, subs := range a.subTurns {
		if len(subs) == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		out = append(out, BusySessionInfo{ID: id})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BusyStartedAt != out[j].BusyStartedAt {
			return out[i].BusyStartedAt < out[j].BusyStartedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// FlushActiveTurnsOnShutdown 在服务收到退出信号热重启前，将内存中的进行中回复刷盘保存，避免前端刷新后整轮消失
func (a *CLIHub) FlushActiveTurnsOnShutdown() {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now().UnixMilli()
	affected := make(map[string]struct{})
	for sid := range a.activeTurns {
		affected[sid] = struct{}{}
	}
	for sid, subs := range a.subTurns {
		if len(subs) > 0 {
			affected[sid] = struct{}{}
		}
	}
	for sid := range affected {
		rec, ok := a.sessions[sid]
		if !ok {
			delete(a.activeTurns, sid)
			delete(a.mainTurnMeta, sid)
			delete(a.subTurns, sid)
			continue
		}
		if err := a.ensureMessagesLoadedLocked(rec); err != nil {
			continue
		}
		flushMsg := func(live *HubMessage) {
			if live == nil || len(live.Parts) == 0 {
				return
			}
			cp := cloneHubMessage(live)
			cp.Parts = capPartsForPersist(cp.Parts)
			for i := range cp.Parts {
				if cp.Parts[i].Type == "tool" && cp.Parts[i].Status == "running" {
					cp.Parts[i].Status = "error"
				}
			}
			for _, existing := range rec.Messages {
				if existing.ID == cp.ID {
					return
				}
			}
			rec.Messages = append(rec.Messages, cp)
		}
		if live := a.activeTurns[sid]; live != nil {
			flushMsg(live)
		}
		for _, st := range a.subTurns[sid] {
			if st != nil {
				flushMsg(st.msg)
			}
		}
		snapshot := *rec
		snapshot.ActiveTasks = a.activeTasksLocked(sid)
		snapshot.QueuedItems = a.queuedItemsLocked(sid)
		rec.Messages = append(rec.Messages, HubMessage{
			ID:        newSessionID(),
			Role:      "error",
			CreatedAt: now,
			Text:      a.interruptionNote(&snapshot),
		})
		rec.UpdatedAt = now
		rec.Busy = false
		rec.BusyStartedAt = 0
		delete(a.activeTurns, sid)
		delete(a.mainTurnMeta, sid)
		delete(a.subTurns, sid)
		delete(a.queuedTurns, sid)
		_ = a.saveLocked(rec)
	}
}

// SearchAssistantMessages 在指定助理的所有主/历史会话消息中按关键词检索命中片段，供前端检索与 AI 自查使用。
// 优先通过云端双 FTS5（unicode61 + trigram）索引毫秒级命中；若索引不可用或查询异常，明确记录日志并平滑回退原生扫描。
func (a *CLIHub) SearchAssistantMessages(assistantID string, extraSessionIDs []string, query string, limit int) []AssistantSearchHit {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}

	a.mu.Lock()
	fts := a.fts
	a.mu.Unlock()
	if fts != nil && fts.Available() {
		ctx, cancel := context.WithTimeout(context.Background(), defaultFTSSearchTimout)
		hits, err := fts.Search(ctx, assistantID, extraSessionIDs, q, "session", limit)
		cancel()
		if err == nil {
			return hits
		}
		if !errors.Is(err, ErrFTSUnavailable) {
			log.Printf("[fts] link-fts 跨窗检索失败，已回退原生扫描 (assistant=%s, query=%q): %v", assistantID, q, err)
		}
	}

	terms := strings.Fields(strings.ToLower(q))
	if len(terms) == 0 {
		return nil
	}
	idSet := make(map[string]struct{}, len(extraSessionIDs))
	for _, sid := range extraSessionIDs {
		sid = strings.TrimSpace(sid)
		if sid != "" {
			idSet[sid] = struct{}{}
		}
	}

	type searchTarget struct {
		id       string
		title    string
		archived bool
		loaded   bool
		messages []HubMessage
		diskPath string
	}

	a.mu.Lock()
	var targets []searchTarget
	for _, rec := range a.sessions {
		if rec == nil {
			continue
		}
		matched := (assistantID != "" && rec.AssistantID == assistantID)
		if !matched {
			_, matched = idSet[rec.ID]
		}
		if !matched {
			continue
		}
		t := searchTarget{
			id:       rec.ID,
			title:    rec.Title,
			archived: rec.Archived,
			loaded:   !rec.messagesEvicted,
			diskPath: a.paths[rec.ID],
		}
		if !rec.messagesEvicted && len(rec.Messages) > 0 {
			t.messages = make([]HubMessage, len(rec.Messages))
			copy(t.messages, rec.Messages)
		}
		targets = append(targets, t)
	}
	a.mu.Unlock()

	var hits []AssistantSearchHit
	for _, t := range targets {
		msgs := t.messages
		if !t.loaded && t.diskPath != "" {
			// 冷会话检索在无锁状态下临时读盘并即刻释放，既不阻塞主锁也不污染热会话 LRU 缓存
			raw, err := os.ReadFile(t.diskPath)
			if err != nil {
				continue
			}
			var disk struct {
				Messages []HubMessage `json:"messages"`
			}
			if json.Unmarshal(raw, &disk) != nil {
				continue
			}
			msgs = disk.Messages
		}
		for _, m := range msgs {
			if m.Role != "user" && m.Role != "assistant" {
				continue
			}
			body := extractMessagePlainText(m)
			if body == "" {
				continue
			}
			lower := strings.ToLower(body)
			score := 0
			matchedAll := true
			firstPos := -1
			for _, term := range terms {
				idx := strings.Index(lower, term)
				if idx < 0 {
					matchedAll = false
					break
				}
				if firstPos < 0 || idx < firstPos {
					firstPos = idx
				}
				score += 10
				if strings.Count(lower, term) > 1 {
					score += 3
				}
			}
			if !matchedAll {
				continue
			}
			snippet := buildSearchSnippet(body, terms[0], 180)
			hits = append(hits, AssistantSearchHit{
				Source:       "session",
				SessionID:    t.id,
				SessionTitle: t.title,
				Archived:     t.archived,
				MessageID:    m.ID,
				Role:         m.Role,
				Snippet:      snippet,
				Timestamp:    m.CreatedAt,
				Score:        score,
			})
		}
	}

	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Timestamp != hits[j].Timestamp {
			return hits[i].Timestamp > hits[j].Timestamp
		}
		return hits[i].Score > hits[j].Score
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

func buildSearchSnippet(text, firstTerm string, maxRunes int) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	runes := []rune(clean)
	if len(runes) <= maxRunes {
		return clean
	}
	lowerClean := strings.ToLower(clean)
	byteIdx := strings.Index(lowerClean, strings.ToLower(firstTerm))
	if byteIdx < 0 {
		return string(runes[:maxRunes]) + "…"
	}
	runePos := len([]rune(clean[:byteIdx]))
	start := runePos - maxRunes/3
	if start < 0 {
		start = 0
	}
	end := start + maxRunes
	if end > len(runes) {
		end = len(runes)
		start = end - maxRunes
		if start < 0 {
			start = 0
		}
	}
	prefix := ""
	suffix := ""
	if start > 0 {
		prefix = "…"
	}
	if end < len(runes) {
		suffix = "…"
	}
	return prefix + string(runes[start:end]) + suffix
}

// SubscribeEvents 订阅当前大脑适配器的实时事件流
func (a *CLIHub) SubscribeEvents() (<-chan []byte, func()) {
	ch := make(chan []byte, 512)
	a.sseMu.Lock()
	a.sseSubs[ch] = struct{}{}
	a.sseMu.Unlock()

	unsub := func() {
		a.sseMu.Lock()
		delete(a.sseSubs, ch)
		a.sseMu.Unlock()
	}
	return ch, unsub
}

func (a *CLIHub) StreamEvents(ctx context.Context, w io.Writer, flusher func()) error {
	ch, unsub := a.SubscribeEvents()
	defer unsub()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return err
			}
			flusher()
		case msg := <-ch:
			if _, err := fmt.Fprintf(w, "data: %s\n\n", msg); err != nil {
				return err
			}
			flusher()
		}
	}
}
