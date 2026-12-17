package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultVoiceAssistantID  = "ast_chief"
	defaultVoiceSpeechRate   = 1.25
	defaultVoiceMaxAckChars  = 24
	defaultVoiceMaxDoneChars = 85
	defaultVoiceAckWaitMs    = 25000
	maxVoiceAnnouncements    = 60
	maxVoiceTasksHistory     = 40
)

// voiceTurnObserver 由 CLIHub 回调，用于实时截获满血大脑的首句口语计划与最终一句话完成回报。
type voiceTurnObserver interface {
	OnVoiceTurnProgress(sessionID, taskID, assistantMsgID string, parts []HubPart)
	OnVoiceTurnFinished(sessionID, assistantID, taskID, taskLabel, assistantMsgID, userMsgID, rawAnswer string, err error, steered bool)
}

// VoiceTriggerConfig 定义随身语音触发词表（支持在线热更新，无需改手机端配置）。
type VoiceTriggerConfig struct {
	Append   []string `json:"append"`   // 补充/顺便/对了/改一下/追加
	Dispatch []string `json:"dispatch"` // 同时/另外/再帮我/还有/新任务
	Status   []string `json:"status"`   // 进度/怎么样了/在干嘛/还有几个/干完了吗
	Todo     []string `json:"todo"`     // 记一下/记个待办/加个待办/提醒我/别忘了
	Cancel   []string `json:"cancel"`   // 取消/停掉/算了/别弄了/中止
	Replay   []string `json:"replay"`   // 重播/再说一遍/刚才说什么/刚才的结果
}

// VoiceConfig 持久化在 hub-voice.json 中的随身语音交互配置。
type VoiceConfig struct {
	AssistantID      string             `json:"assistantId"`
	SpeechRate       float64            `json:"speechRate"`
	MaxAckChars      int                `json:"maxAckChars"`
	MaxDoneChars     int                `json:"maxDoneChars"`
	AckWaitMs        int                `json:"ackWaitMs"`
	NotifyOnComplete bool               `json:"notifyOnComplete"`
	NativeAudioMode  string             `json:"nativeAudioMode"` // always（默认，原声音频交给 Google 多模态直听）| off（仅本地转文字）
	Triggers         VoiceTriggerConfig `json:"triggers"`
}

// VoiceAnnouncement 表示一条面向耳机/手机播报的一句话异步完成回报。
type VoiceAnnouncement struct {
	Seq         int64   `json:"seq"`
	ID          string  `json:"id"`
	Kind        string  `json:"kind"` // task_done | task_failed | task_canceled
	AssistantID string  `json:"assistantId"`
	SessionID   string  `json:"sessionId"`
	TaskID      string  `json:"taskId,omitempty"`
	TaskLabel   string  `json:"taskLabel,omitempty"`
	SpokenText  string  `json:"spokenText"`
	FullSummary string  `json:"fullSummary,omitempty"`
	SpeechRate  float64 `json:"speechRate"`
	CreatedAt   int64   `json:"createdAt"`
}

// VoiceTaskRecord 记录语音派发或主线运行的杂活任务元信息，供触发词补充/进度播报/取消定位使用。
type VoiceTaskRecord struct {
	TaskID         string `json:"taskId"`
	AssistantMsgID string `json:"assistantMessageId,omitempty"`
	SessionID      string `json:"sessionId"`
	AssistantID    string `json:"assistantId"`
	Label          string `json:"label"`
	Prompt         string `json:"prompt"`
	NodeID         string `json:"nodeId,omitempty"`
	Status         string `json:"status"` // running | done | failed | canceled
	Summary        string `json:"summary,omitempty"`
	SpokenAck      string `json:"spokenAck,omitempty"`
	SpokenDone     string `json:"spokenDone,omitempty"`
	CreatedAt      int64  `json:"createdAt"`
	FinishedAt     int64  `json:"finishedAt,omitempty"`
	AudioFilePath  string `json:"-"` // 临时原声 WAV，任务完成后阅后即焚删除
}

// VoiceTurnRequest 是 POST /hub/api/voice/turn 的入参。
type VoiceTurnRequest struct {
	Text          string `json:"text"`
	Trigger       string `json:"trigger,omitempty"`     // 可选显式覆盖意图: auto|append|dispatch|status|todo|cancel|replay
	AssistantID   string `json:"assistantId,omitempty"` // 可选覆盖默认终极总管
	Source        string `json:"source,omitempty"`      // tasker-bose | android | web
	AckWaitMs     int    `json:"ackWaitMs,omitempty"`   // 可选覆盖首句等待上限（毫秒）
	AudioFilePath string `json:"-"`                     // 内部传入：本次原声 WAV 临时路径（开启原声直听时使用）
}

// VoiceTurnResponse 是 POST /hub/api/voice/turn 的轻量口语回执。
type VoiceTurnResponse struct {
	OK          bool    `json:"ok"`
	Action      string  `json:"action"` // direct | async | append | status | todo | cancel | replay
	Done        bool    `json:"done"`   // true 表示已彻底答完无需二次完成播报；false 表示后台仍在执行，完成后会再推送 voice.announcement
	SpokenText  string  `json:"spokenText"`
	SpeechRate  float64 `json:"speechRate"`
	AssistantID string  `json:"assistantId"`
	SessionID   string  `json:"sessionId"`
	TaskID      string  `json:"taskId,omitempty"`
	TaskLabel   string  `json:"taskLabel,omitempty"`
	ActiveCount int     `json:"activeCount"`
	LatestSeq   int64   `json:"latestSeq"`
}

type voiceAckWaiter struct {
	sessionID      string
	taskID         string // "main" | "bg_..."
	assistantMsgID string // 为空表示捕获该 session 下即将启动的下一轮 main
	hasNativeAudio bool   // true 表示本轮启用了原声音频直听，首个 read_file 尚未到达参数时也不得误触默认提示语
	once           sync.Once
	ch             chan voiceWaitResult
}

type voiceWaitResult struct {
	spokenText string
	done       bool
	err        error
}

type voiceLogDisk struct {
	Seq           int64               `json:"seq"`
	Announcements []VoiceAnnouncement `json:"announcements"`
}

// VoiceHub 负责单一满血大脑的随身语音入口、触发词分流、首句计划截获与完成一句话播报同步。
type VoiceHub struct {
	cfgPath    string
	logPath    string
	hub        *CLIHub
	assistants *AssistantManager
	todos      *TodoManager
	nodes      *NodeManager

	mu            sync.Mutex
	cfg           VoiceConfig
	seq           int64
	announcements []VoiceAnnouncement
	tasks         []*VoiceTaskRecord
	trackedTurns  map[string]*VoiceTaskRecord // key: assistantMsgID 或 sessionID+"|"+taskID
	spokenDirect  map[string]bool             // 已在同步响应里完整播报过、无需重复推 voice.announcement 的 assistantMsgID
	waiters       []*voiceAckWaiter
	vpPath        string
	engineURL     string
	vp            VoiceprintProfile
}

func defaultVoiceConfig() VoiceConfig {
	return VoiceConfig{
		AssistantID:      defaultVoiceAssistantID,
		SpeechRate:       defaultVoiceSpeechRate,
		MaxAckChars:      defaultVoiceMaxAckChars,
		MaxDoneChars:     defaultVoiceMaxDoneChars,
		AckWaitMs:        defaultVoiceAckWaitMs,
		NotifyOnComplete: true,
		NativeAudioMode:  "always",
		Triggers: VoiceTriggerConfig{
			Append:   []string{"补充一下", "补充", "顺便", "对了", "改一下", "改成", "换成", "等一下", "忘了说", "还要", "追加", "补一句", "再加个"},
			Dispatch: []string{"同时", "另外", "再帮我", "还有个事", "还有件事", "新任务"},
			Status:   []string{"进度怎么样", "什么进度", "进度", "怎么样了", "在干嘛", "还有几个", "任务状态", "干完了吗", "弄完了吗"},
			Todo:     []string{"记个待办", "加个待办", "记一下", "提醒我", "别忘了"},
			Cancel:   []string{"取消刚才", "停掉刚才", "算了别弄了", "别弄了", "取消", "停掉", "中止", "算了"},
			Replay:   []string{"再说一遍", "重播一下", "重播", "刚才说什么", "刚才的结果", "重复一遍"},
		},
	}
}

func normalizeVoiceConfig(in VoiceConfig) VoiceConfig {
	def := defaultVoiceConfig()
	if strings.TrimSpace(in.AssistantID) == "" {
		in.AssistantID = def.AssistantID
	}
	if in.SpeechRate < 0.7 || in.SpeechRate > 2.0 {
		in.SpeechRate = def.SpeechRate
	}
	if in.MaxAckChars < 15 || in.MaxAckChars > 120 {
		in.MaxAckChars = def.MaxAckChars
	}
	if in.MaxDoneChars < 20 || in.MaxDoneChars > 150 {
		in.MaxDoneChars = def.MaxDoneChars
	}
	if in.AckWaitMs < 3000 || in.AckWaitMs > 60000 {
		in.AckWaitMs = def.AckWaitMs
	}
	mode := strings.ToLower(strings.TrimSpace(in.NativeAudioMode))
	if mode != "always" && mode != "off" {
		in.NativeAudioMode = def.NativeAudioMode
	} else {
		in.NativeAudioMode = mode
	}
	if len(in.Triggers.Append) == 0 {
		in.Triggers.Append = def.Triggers.Append
	}
	if len(in.Triggers.Dispatch) == 0 {
		in.Triggers.Dispatch = def.Triggers.Dispatch
	}
	if len(in.Triggers.Status) == 0 {
		in.Triggers.Status = def.Triggers.Status
	}
	if len(in.Triggers.Todo) == 0 {
		in.Triggers.Todo = def.Triggers.Todo
	}
	if len(in.Triggers.Cancel) == 0 {
		in.Triggers.Cancel = def.Triggers.Cancel
	}
	if len(in.Triggers.Replay) == 0 {
		in.Triggers.Replay = def.Triggers.Replay
	}
	return in
}

// NewVoiceHub 初始化随身语音中枢并加载持久化配置与播报历史。
func NewVoiceHub(cfgPath, logPath string, hub *CLIHub, assistants *AssistantManager, todos *TodoManager, nodes *NodeManager) (*VoiceHub, error) {
	v := &VoiceHub{
		cfgPath:      cfgPath,
		logPath:      logPath,
		hub:          hub,
		assistants:   assistants,
		todos:        todos,
		nodes:        nodes,
		cfg:          defaultVoiceConfig(),
		trackedTurns: make(map[string]*VoiceTaskRecord),
		spokenDirect: make(map[string]bool),
	}
	if err := v.loadConfig(); err != nil {
		return nil, err
	}
	_ = v.loadLog()
	v.initVoiceprint(cfgPath)
	return v, nil
}

func (v *VoiceHub) loadConfig() error {
	raw, err := os.ReadFile(v.cfgPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return v.saveConfigLocked()
		}
		return fmt.Errorf("读取语音配置失败: %w", err)
	}
	var cfg VoiceConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return fmt.Errorf("解析语音配置失败: %w", err)
	}
	v.cfg = normalizeVoiceConfig(cfg)
	return nil
}

func (v *VoiceHub) saveConfigLocked() error {
	raw, err := json.MarshalIndent(v.cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(v.cfgPath, raw, 0600)
}

func (v *VoiceHub) loadLog() error {
	raw, err := os.ReadFile(v.logPath)
	if err != nil {
		return nil
	}
	var disk voiceLogDisk
	if json.Unmarshal(raw, &disk) != nil {
		return nil
	}
	v.seq = disk.Seq
	v.announcements = disk.Announcements
	if len(v.announcements) > maxVoiceAnnouncements {
		v.announcements = v.announcements[len(v.announcements)-maxVoiceAnnouncements:]
	}
	return nil
}

func (v *VoiceHub) saveLogLocked() {
	raw, err := json.MarshalIndent(voiceLogDisk{
		Seq:           v.seq,
		Announcements: v.announcements,
	}, "", "  ")
	if err == nil {
		_ = writeFileAtomic(v.logPath, raw, 0600)
	}
}

func (v *VoiceHub) GetConfig() VoiceConfig {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.cfg
}

func (v *VoiceHub) UpdateConfig(next VoiceConfig) (VoiceConfig, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.cfg = normalizeVoiceConfig(next)
	if err := v.saveConfigLocked(); err != nil {
		return v.cfg, err
	}
	return v.cfg, nil
}

// resolveAssistantID 解析目标终极助理 ID，不存在时回退到默认随身总管。
func (v *VoiceHub) resolveAssistantID(override string) string {
	v.mu.Lock()
	defID := v.cfg.AssistantID
	v.mu.Unlock()
	id := strings.TrimSpace(override)
	if id == "" {
		id = defID
	}
	if id == "" {
		id = defaultVoiceAssistantID
	}
	if v.assistants != nil {
		if _, err := v.assistants.GetDetail(id); err != nil && id == defaultVoiceAssistantID {
			_, _ = v.assistants.EnsureChiefAssistant()
		}
	}
	return id
}

// classifyVoiceIntent 根据可配置触发词表识别语音指令意图并剥离触发前缀。
func classifyVoiceIntent(rawText, explicitTrigger string, triggers VoiceTriggerConfig) (intent, body string) {
	text := strings.TrimSpace(rawText)
	exp := strings.ToLower(strings.TrimSpace(explicitTrigger))
	if exp != "" && exp != "auto" {
		return exp, text
	}

	// 去掉开头常见口语语气词与标点再匹配触发词
	trimmed := strings.TrimLeft(text, " ，,。！!？?：:、;；")
	for _, filler := range []string{"喂", "那个", "哎", "嗯", "请", "麻烦"} {
		if strings.HasPrefix(trimmed, filler) {
			rest := strings.TrimLeft(strings.TrimPrefix(trimmed, filler), " ，,。！!？?：:、")
			if rest != "" {
				trimmed = rest
				break
			}
		}
	}

	matchGroup := func(words []string) (bool, string) {
		sorted := append([]string(nil), words...)
		sort.Slice(sorted, func(i, j int) bool { return len([]rune(sorted[i])) > len([]rune(sorted[j])) })
		for _, w := range sorted {
			w = strings.TrimSpace(w)
			if w == "" {
				continue
			}
			if strings.HasPrefix(trimmed, w) {
				rest := strings.TrimLeft(strings.TrimPrefix(trimmed, w), " ，,。！!？?：:、一下")
				return true, strings.TrimSpace(rest)
			}
		}
		return false, ""
	}

	if ok, rest := matchGroup(triggers.Replay); ok {
		return "replay", rest
	}
	if ok, rest := matchGroup(triggers.Cancel); ok {
		return "cancel", rest
	}
	if ok, rest := matchGroup(triggers.Todo); ok {
		return "todo", firstNonEmptyString(rest, trimmed)
	}
	if ok, rest := matchGroup(triggers.Status); ok && len([]rune(rest)) <= 12 {
		return "status", rest
	}
	if ok, rest := matchGroup(triggers.Append); ok {
		return "append", firstNonEmptyString(rest, trimmed)
	}
	if ok, rest := matchGroup(triggers.Dispatch); ok {
		return "dispatch", firstNonEmptyString(rest, trimmed)
	}
	// 短句包含状态询问词也归为 status
	if len([]rune(trimmed)) <= 14 {
		for _, w := range triggers.Status {
			if w != "" && strings.Contains(trimmed, w) {
				return "status", ""
			}
		}
	}
	return "auto", trimmed
}

func (v *VoiceHub) detectTargetNode(text string) string {
	lower := strings.ToLower(text)
	if v.nodes != nil {
		for _, n := range v.nodes.ListNodes() {
			if n.Name != "" && strings.Contains(lower, strings.ToLower(n.Name)) {
				return n.ID
			}
			for _, al := range n.Aliases {
				if al != "" && strings.Contains(lower, strings.ToLower(al)) {
					return n.ID
				}
			}
		}
	}
	switch {
	case strings.Contains(lower, "windows") || strings.Contains(lower, "win电脑") || strings.Contains(lower, "三星") || strings.Contains(lower, "安卓手机"):
		return "win"
	case strings.Contains(lower, "mac") || strings.Contains(lower, "苹果电脑") || strings.Contains(lower, "笔记本"):
		return "mac"
	case strings.Contains(lower, "腾讯云") || strings.Contains(lower, "云主机") || strings.Contains(lower, "云服务器"):
		return "cloud"
	default:
		return ""
	}
}

func buildVoiceBrainPrompt(utterance, triggerKind, audioFilePath string, maxAck, maxDone int) string {
	var b strings.Builder
	if strings.TrimSpace(audioFilePath) != "" {
		b.WriteString("[语音通道 · 原声音频直听]\n")
		b.WriteString(fmt.Sprintf("用户本轮原声 WAV 文件位于：%s\n", audioFilePath))
		b.WriteString("请**第一步先调用 read_file 原声听取该音频文件**，直接依据原声理解用户真实意图、语气与中英文专有名词（下方本地小模型粗听可能有错别字或漏词，仅供参考，切勿盲信）。\n")
		b.WriteString(fmt.Sprintf("听完原声后严格遵守：1) 若本轮需要调用其他工具、查资料或操作设备，在发起业务工具前立刻输出 <voice_ack>极短一句话（不超过%d字，直说先干什么，越快越好）</voice_ack>，紧接着正常把事办完；\n", maxAck))
		b.WriteString(fmt.Sprintf("2) 全部工具执行完毕、正文留好明细后，在最后一行附 <voice_done>两三句极简自然口语结论（不超过%d字，只报关键结果，不念路径、代码、ID或Markdown）</voice_done>；\n", maxDone))
		b.WriteString("3) 若无需调用业务工具（纯聊天或直接问答），听完原声直接用 1～2 句简洁自然口语回答，不加 <voice_ack>/<voice_done> 标签。\n")
		if triggerKind == "append" {
			b.WriteString("（用户刚刚用语音补充或修改了要求，请立刻吸收该变更调整执行方向。）\n")
		}
		if strings.TrimSpace(utterance) != "" {
			b.WriteString("\n本地小模型粗听参考（可能有误差，以原声为准）：\n")
			b.WriteString(utterance)
		}
		return b.String()
	}

	b.WriteString("[语音通道 · 耳机实时交互]\n")
	b.WriteString(fmt.Sprintf("要求：1) 若本轮需要调用任何工具、查资料或操作设备，务必在整轮输出的第一个字符就先输出 <voice_ack>极短一句话（不超过%d字，直说先干什么，越快越好）</voice_ack>，紧接着正常调工具把事办完；\n", maxAck))
	b.WriteString(fmt.Sprintf("2) 全部工具执行完毕、正文留好明细后，在最后一行附 <voice_done>两三句极简自然口语结论（不超过%d字，只报关键结果，不念路径、代码、ID或Markdown）</voice_done>；\n", maxDone))
	b.WriteString("3) 若无需调用工具（纯聊天或直接问答），不要输出 <voice_ack>/<voice_done> 标签，直接用 1～2 句简洁自然口语回答。\n")
	if triggerKind == "append" {
		b.WriteString("（用户刚刚用语音补充或修改了要求，请立刻吸收该变更调整执行方向。）\n")
	}
	b.WriteString("\n用户语音说：\n")
	b.WriteString(utterance)
	return b.String()
}

// HandleTurn 处理单次耳机语音回合：L0 控制指令秒回；其余统一交由单一满血主大脑，
// 捕获首句口语计划立刻播报，同时后台无降智跑完并在结束时自动推送一句话完成播报。
func (v *VoiceHub) HandleTurn(ctx context.Context, req VoiceTurnRequest) (VoiceTurnResponse, error) {
	rawText := strings.TrimSpace(req.Text)
	audioFile := strings.TrimSpace(req.AudioFilePath)
	if rawText == "" && audioFile == "" {
		return VoiceTurnResponse{}, errors.New("语音内容不能为空")
	}
	if v.hub == nil || v.assistants == nil {
		return VoiceTurnResponse{}, errors.New("语音中枢尚未就绪")
	}

	astID := v.resolveAssistantID(req.AssistantID)
	sess, _, err := v.assistants.OpenSession(ctx, astID)
	if err != nil {
		return VoiceTurnResponse{}, fmt.Errorf("打开终极助理会话失败: %w", err)
	}

	cfg := v.GetConfig()
	waitMs := cfg.AckWaitMs
	if req.AckWaitMs >= 2000 && req.AckWaitMs <= 60000 {
		waitMs = req.AckWaitMs
	}
	intent, body := classifyVoiceIntent(rawText, req.Trigger, cfg.Triggers)

	switch intent {
	case "replay":
		return v.handleReplay(astID, sess.ID, cfg), nil
	case "status":
		return v.handleStatus(astID, sess.ID, rawText, cfg), nil
	case "todo":
		// 开启原声直听时，仅在粗听较短明确时走毫秒记待办；否则交给原声直听防止错别字记错待办
		if audioFile == "" || len([]rune(body)) <= 24 {
			return v.handleTodo(astID, sess.ID, rawText, body, cfg)
		}
	case "cancel":
		return v.handleCancel(ctx, astID, sess.ID, rawText, body, cfg)
	}

	// 判断当前主线是否忙碌，决定走主线、插话补充还是并行后台杂活（全部使用同一个满血大脑）
	mainBusy := v.isSessionMainBusy(sess.ID)
	targetNode := v.detectTargetNode(rawText)
	displayUser := "🎙️ " + firstNonEmptyString(rawText, "[原声语音]")
	if audioFile != "" && rawText != "" {
		displayUser = "🎙️ " + rawText + "（原声直听）"
	}
	brainPrompt := buildVoiceBrainPrompt(rawText, intent, audioFile, cfg.MaxAckChars, cfg.MaxDoneChars)

	// 1. 显式「补充」触发词：优先定位匹配的运行中后台任务重派，否则对主线直接 Auto-Steer 插话
	if intent == "append" {
		if matched := v.findTaskForAppend(sess.ID, body); matched != nil && matched.TaskID != "main" {
			return v.handleAppendBackgroundTask(ctx, astID, sess.ID, matched, displayUser, rawText, body, audioFile, targetNode, cfg, waitMs)
		}
		if mainBusy {
			return v.runMainTurnAndWaitAck(ctx, astID, sess.ID, displayUser, brainPrompt, rawText, audioFile, "append", true, cfg, waitMs)
		}
		// 主线空闲且最近无特定后台任务：带着补充语境直接走主线续聊
		return v.runMainTurnAndWaitAck(ctx, astID, sess.ID, displayUser, brainPrompt, rawText, audioFile, "append", false, cfg, waitMs)
	}

	// 2. 显式「另外/同时」并行触发词，或主线正忙时来了新杂活：用同一个满血模型开独立并行后台任务，绝不打断原任务
	if intent == "dispatch" || mainBusy {
		return v.runBackgroundTurnAndWaitAck(ctx, astID, sess.ID, displayUser, brainPrompt, rawText, audioFile, targetNode, cfg, waitMs)
	}

	// 3. 主线空闲的常规语音对话/杂活：直接走主线（拥有完整连贯对话上下文与长期记忆）
	return v.runMainTurnAndWaitAck(ctx, astID, sess.ID, displayUser, brainPrompt, rawText, audioFile, "auto", false, cfg, waitMs)
}

func (v *VoiceHub) isSessionMainBusy(sessionID string) bool {
	v.hub.mu.Lock()
	defer v.hub.mu.Unlock()
	return v.hub.turnDone[sessionID] != nil
}

func (v *VoiceHub) activeTaskCount(sessionID string) int {
	v.hub.mu.Lock()
	defer v.hub.mu.Unlock()
	return len(v.hub.activeTasksLocked(sessionID))
}

func (v *VoiceHub) latestSeq() int64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.seq
}

func (v *VoiceHub) handleReplay(astID, sessionID string, cfg VoiceConfig) VoiceTurnResponse {
	v.mu.Lock()
	var text string
	if len(v.announcements) > 0 {
		text = v.announcements[len(v.announcements)-1].SpokenText
	}
	seq := v.seq
	v.mu.Unlock()
	if text == "" {
		text = "最近还没有需要复述的完成回报。"
	}
	return VoiceTurnResponse{
		OK:          true,
		Action:      "replay",
		Done:        true,
		SpokenText:  text,
		SpeechRate:  cfg.SpeechRate,
		AssistantID: astID,
		SessionID:   sessionID,
		ActiveCount: v.activeTaskCount(sessionID),
		LatestSeq:   seq,
	}
}

func (v *VoiceHub) handleStatus(astID, sessionID, rawText string, cfg VoiceConfig) VoiceTurnResponse {
	v.hub.mu.Lock()
	active := v.hub.activeTasksLocked(sessionID)
	v.hub.mu.Unlock()

	v.mu.Lock()
	var recentDone []string
	cutoff := time.Now().Add(-30 * time.Minute).UnixMilli()
	for i := len(v.announcements) - 1; i >= 0 && len(recentDone) < 2; i-- {
		a := v.announcements[i]
		if a.SessionID == sessionID && a.CreatedAt >= cutoff {
			recentDone = append(recentDone, firstNonEmptyString(a.TaskLabel, a.SpokenText))
		}
	}
	seq := v.seq
	v.mu.Unlock()

	var spoken string
	if len(active) == 0 {
		if len(recentDone) > 0 {
			spoken = fmt.Sprintf("现在没有在跑的任务，刚才刚做完：%s。", strings.Join(recentDone, "、"))
		} else {
			spoken = "现在全部都空闲，没有在跑的后台任务，有事直接说就行。"
		}
	} else {
		labels := make([]string, 0, len(active))
		for _, t := range active {
			lbl := strings.TrimSpace(strings.TrimPrefix(t.Label, "🎙️ "))
			if lbl == "" {
				lbl = "主线任务"
			}
			labels = append(labels, truncateRunes(lbl, 14))
		}
		spoken = fmt.Sprintf("现在有%d件事正在跑：%s。", len(active), strings.Join(labels, "、"))
		if len(recentDone) > 0 {
			spoken += fmt.Sprintf("另外刚完成：%s。", strings.Join(recentDone, "、"))
		}
	}
	_, _, _ = v.hub.RecordVoiceExchange(sessionID, "🎙️ "+rawText, spoken, "voice-status", "进度播报")
	return VoiceTurnResponse{
		OK:          true,
		Action:      "status",
		Done:        true,
		SpokenText:  spoken,
		SpeechRate:  cfg.SpeechRate,
		AssistantID: astID,
		SessionID:   sessionID,
		ActiveCount: len(active),
		LatestSeq:   seq,
	}
}

func (v *VoiceHub) handleTodo(astID, sessionID, rawText, body string, cfg VoiceConfig) (VoiceTurnResponse, error) {
	if v.todos == nil {
		return VoiceTurnResponse{}, errors.New("待办模块未启用")
	}
	title := strings.TrimSpace(body)
	if title == "" {
		title = strings.TrimSpace(rawText)
	}
	kind := "todo"
	prio := "normal"
	src := "随身语音总管"
	item, _, err := v.todos.Create(TodoInput{
		Kind:      &kind,
		Title:     &title,
		Priority:  &prio,
		Source:    &src,
		SessionID: &sessionID,
	})
	if err != nil {
		return VoiceTurnResponse{}, err
	}
	spoken := fmt.Sprintf("好，已经记进待办了：%s。", truncateRunes(item.Title, 26))
	_, _, _ = v.hub.RecordVoiceExchange(sessionID, "🎙️ "+rawText, spoken, "voice-todo", "快速记待办")
	return VoiceTurnResponse{
		OK:          true,
		Action:      "todo",
		Done:        true,
		SpokenText:  spoken,
		SpeechRate:  cfg.SpeechRate,
		AssistantID: astID,
		SessionID:   sessionID,
		ActiveCount: v.activeTaskCount(sessionID),
		LatestSeq:   v.latestSeq(),
	}, nil
}

func (v *VoiceHub) handleCancel(ctx context.Context, astID, sessionID, rawText, body string, cfg VoiceConfig) (VoiceTurnResponse, error) {
	v.hub.mu.Lock()
	active := v.hub.activeTasksLocked(sessionID)
	v.hub.mu.Unlock()

	if len(active) == 0 {
		spoken := "现在没有正在运行的任务需要取消。"
		return VoiceTurnResponse{
			OK:          true,
			Action:      "cancel",
			Done:        true,
			SpokenText:  spoken,
			SpeechRate:  cfg.SpeechRate,
			AssistantID: astID,
			SessionID:   sessionID,
			ActiveCount: 0,
			LatestSeq:   v.latestSeq(),
		}, nil
	}

	target := pickBestMatchingActiveTask(active, body)
	if err := v.hub.CancelTask(ctx, sessionID, target.TaskID); err != nil {
		return VoiceTurnResponse{}, err
	}
	lbl := strings.TrimSpace(strings.TrimPrefix(target.Label, "🎙️ "))
	if lbl == "" {
		lbl = "刚才的任务"
	}
	spoken := fmt.Sprintf("好，已经把「%s」停掉了。", truncateRunes(lbl, 16))
	_, _, _ = v.hub.RecordVoiceExchange(sessionID, "🎙️ "+rawText, spoken, "voice-cancel", "中止任务")
	return VoiceTurnResponse{
		OK:          true,
		Action:      "cancel",
		Done:        true,
		SpokenText:  spoken,
		SpeechRate:  cfg.SpeechRate,
		AssistantID: astID,
		SessionID:   sessionID,
		TaskID:      target.TaskID,
		TaskLabel:   lbl,
		ActiveCount: maxInt(0, len(active)-1),
		LatestSeq:   v.latestSeq(),
	}, nil
}

func (v *VoiceHub) handleAppendBackgroundTask(
	ctx context.Context,
	astID, sessionID string,
	prev *VoiceTaskRecord,
	displayUser, rawText, supplement, audioFile, targetNode string,
	cfg VoiceConfig,
	waitMs int,
) (VoiceTurnResponse, error) {
	if prev.Status == "running" {
		_ = v.hub.CancelTask(ctx, sessionID, prev.TaskID)
	}
	combinedPrompt := fmt.Sprintf(
		"[语音补充原任务「%s」]\n原任务要求：%s\n用户最新语音补充：%s\n\n%s",
		prev.Label,
		prev.Prompt,
		supplement,
		buildVoiceBrainPrompt(rawText, "append", audioFile, cfg.MaxAckChars, cfg.MaxDoneChars),
	)
	node := firstNonEmptyString(targetNode, prev.NodeID)
	return v.runBackgroundTurnAndWaitAck(ctx, astID, sessionID, displayUser, combinedPrompt, prev.Label+"·补充", audioFile, node, cfg, waitMs)
}

func (v *VoiceHub) runMainTurnAndWaitAck(
	ctx context.Context,
	astID, sessionID, displayUser, brainPrompt, rawText, audioFile, actionHint string,
	isSteer bool,
	cfg VoiceConfig,
	waitMs int,
) (VoiceTurnResponse, error) {
	waiter := &voiceAckWaiter{
		sessionID:      sessionID,
		taskID:         "main",
		hasNativeAudio: audioFile != "",
		ch:             make(chan voiceWaitResult, 1),
	}
	// 先注册 waiter 再启动 turn，彻底避免极快 mock/模型在注册前就完成导致的竞态
	v.addWaiter(waiter)
	defer v.removeWaiter(waiter)

	receipt, err := v.hub.startTurn(ctx, sessionID, turnRequest{
		text:         brainPrompt,
		displayText:  displayUser,
		dispatchMode: "auto",
	})
	if err != nil {
		return VoiceTurnResponse{}, err
	}

	taskLabel := buildPromptPreview(firstNonEmptyString(rawText, "原声语音指令"), nil, 18)
	v.mu.Lock()
	if !isSteer && receipt.assistantMessageID != "" {
		waiter.assistantMsgID = receipt.assistantMessageID
	}
	rec := &VoiceTaskRecord{
		TaskID:         "main",
		AssistantMsgID: receipt.assistantMessageID,
		SessionID:      sessionID,
		AssistantID:    astID,
		Label:          taskLabel,
		Prompt:         rawText,
		AudioFilePath:  audioFile,
		Status:         "running",
		CreatedAt:      time.Now().UnixMilli(),
	}
	v.registerTaskLocked(rec)
	v.mu.Unlock()

	res, timedOut := v.awaitAckOrDone(ctx, waiter, time.Duration(waitMs)*time.Millisecond)
	if res.err != nil {
		return VoiceTurnResponse{}, res.err
	}

	action := "async"
	if res.done {
		action = "direct"
		if receipt.assistantMessageID != "" {
			v.markSpokenDirect(receipt.assistantMessageID)
		}
	} else if actionHint == "append" {
		action = "append"
	}
	spoken := strings.TrimSpace(res.spokenText)
	if spoken == "" {
		if timedOut {
			spoken = fmt.Sprintf("收到，我正在处理「%s」，办完马上告诉你。", truncateRunes(taskLabel, 16))
		} else {
			spoken = "收到，我这就去办，弄完告诉你。"
		}
	}
	v.mu.Lock()
	rec.SpokenAck = spoken
	v.mu.Unlock()

	return VoiceTurnResponse{
		OK:          true,
		Action:      action,
		Done:        res.done,
		SpokenText:  spoken,
		SpeechRate:  cfg.SpeechRate,
		AssistantID: astID,
		SessionID:   sessionID,
		TaskID:      "main",
		TaskLabel:   taskLabel,
		ActiveCount: v.activeTaskCount(sessionID),
		LatestSeq:   v.latestSeq(),
	}, nil
}

func (v *VoiceHub) runBackgroundTurnAndWaitAck(
	ctx context.Context,
	astID, sessionID, displayUser, brainPrompt, rawText, audioFile, targetNode string,
	cfg VoiceConfig,
	waitMs int,
) (VoiceTurnResponse, error) {
	taskLabel := buildPromptPreview(firstNonEmptyString(rawText, "原声语音指令"), nil, 18)
	// 先把用户说的语音指令实时同步到主对话气泡（与主线并行互不打断）
	_, _, _ = v.hub.RecordVoiceExchange(sessionID, displayUser, "", "", "")

	waiter := &voiceAckWaiter{
		sessionID:      sessionID,
		hasNativeAudio: audioFile != "",
		ch:             make(chan voiceWaitResult, 1),
	}
	v.addWaiter(waiter)
	defer v.removeWaiter(waiter)

	meta, _, err := v.hub.DispatchBackgroundTask(ctx, sessionID, taskLabel, brainPrompt, targetNode, "", nil)
	if err != nil {
		return VoiceTurnResponse{}, err
	}

	v.mu.Lock()
	waiter.taskID = meta.TaskID
	waiter.assistantMsgID = meta.AssistantMessageID
	rec := &VoiceTaskRecord{
		TaskID:         meta.TaskID,
		AssistantMsgID: meta.AssistantMessageID,
		SessionID:      sessionID,
		AssistantID:    astID,
		Label:          meta.Label,
		Prompt:         rawText,
		AudioFilePath:  audioFile,
		NodeID:         targetNode,
		Status:         "running",
		CreatedAt:      time.Now().UnixMilli(),
	}
	v.registerTaskLocked(rec)
	v.mu.Unlock()

	// 若在锁外期间已有进度/完成事件提前到达，立刻检查一次避免漏收
	v.tryFlushActiveSnapshot(sessionID, meta.TaskID, meta.AssistantMessageID)

	res, timedOut := v.awaitAckOrDone(ctx, waiter, time.Duration(waitMs)*time.Millisecond)
	if res.err != nil {
		return VoiceTurnResponse{}, res.err
	}

	action := "async"
	if res.done {
		action = "direct"
		v.markSpokenDirect(meta.AssistantMessageID)
	}
	spoken := strings.TrimSpace(res.spokenText)
	if spoken == "" {
		if timedOut {
			spoken = fmt.Sprintf("好，后台已经开始处理「%s」，弄完立刻告诉你。", truncateRunes(meta.Label, 16))
		} else {
			spoken = fmt.Sprintf("收到，我去后台处理「%s」，完事叫你。", truncateRunes(meta.Label, 16))
		}
	}
	v.mu.Lock()
	rec.SpokenAck = spoken
	v.mu.Unlock()

	return VoiceTurnResponse{
		OK:          true,
		Action:      action,
		Done:        res.done,
		SpokenText:  spoken,
		SpeechRate:  cfg.SpeechRate,
		AssistantID: astID,
		SessionID:   sessionID,
		TaskID:      meta.TaskID,
		TaskLabel:   meta.Label,
		ActiveCount: v.activeTaskCount(sessionID),
		LatestSeq:   v.latestSeq(),
	}, nil
}

func (v *VoiceHub) tryFlushActiveSnapshot(sessionID, taskID, assistantMsgID string) {
	v.hub.mu.Lock()
	var parts []HubPart
	if st := v.hub.subTurns[sessionID][taskID]; st != nil && st.msg != nil && st.msg.ID == assistantMsgID {
		parts = append([]HubPart(nil), st.msg.Parts...)
	}
	v.hub.mu.Unlock()
	if len(parts) > 0 {
		v.OnVoiceTurnProgress(sessionID, taskID, assistantMsgID, parts)
	}
}

func (v *VoiceHub) awaitAckOrDone(ctx context.Context, w *voiceAckWaiter, timeout time.Duration) (voiceWaitResult, bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-w.ch:
		return res, false
	case <-timer.C:
		return voiceWaitResult{}, true
	case <-ctx.Done():
		return voiceWaitResult{err: ctx.Err()}, false
	}
}

func (v *VoiceHub) addWaiter(w *voiceAckWaiter) {
	v.mu.Lock()
	v.waiters = append(v.waiters, w)
	v.mu.Unlock()
}

func (v *VoiceHub) removeWaiter(w *voiceAckWaiter) {
	v.mu.Lock()
	out := v.waiters[:0]
	for _, item := range v.waiters {
		if item != w {
			out = append(out, item)
		}
	}
	v.waiters = out
	v.mu.Unlock()
}

func (v *VoiceHub) markSpokenDirect(assistantMsgID string) {
	if assistantMsgID == "" {
		return
	}
	v.mu.Lock()
	v.spokenDirect[assistantMsgID] = true
	if len(v.spokenDirect) > 200 {
		v.spokenDirect = map[string]bool{assistantMsgID: true}
	}
	v.mu.Unlock()
}

func (v *VoiceHub) registerTaskLocked(rec *VoiceTaskRecord) {
	v.tasks = append(v.tasks, rec)
	if len(v.tasks) > maxVoiceTasksHistory {
		v.tasks = v.tasks[len(v.tasks)-maxVoiceTasksHistory:]
	}
	if rec.AssistantMsgID != "" {
		v.trackedTurns[rec.AssistantMsgID] = rec
	}
	v.trackedTurns[rec.SessionID+"|"+rec.TaskID] = rec
}

func (v *VoiceHub) findTaskForAppend(sessionID, query string) *VoiceTaskRecord {
	v.mu.Lock()
	defer v.mu.Unlock()
	cutoff := time.Now().Add(-10 * time.Minute).UnixMilli()
	var best *VoiceTaskRecord
	bestScore := -1
	q := strings.ToLower(strings.TrimSpace(query))
	for i := len(v.tasks) - 1; i >= 0; i-- {
		t := v.tasks[i]
		if t.SessionID != sessionID {
			continue
		}
		if t.Status != "running" && t.FinishedAt < cutoff {
			continue
		}
		score := 0
		if t.Status == "running" {
			score += 5
		}
		if q != "" {
			score += runeOverlapScore(q, strings.ToLower(t.Label+" "+t.Prompt))
		}
		if best == nil || score > bestScore {
			best = t
			bestScore = score
		}
	}
	return best
}

func pickBestMatchingActiveTask(active []HubActiveTask, query string) HubActiveTask {
	q := strings.ToLower(strings.TrimSpace(query))
	best := active[len(active)-1]
	if q == "" {
		return best
	}
	bestScore := -1
	for _, t := range active {
		s := runeOverlapScore(q, strings.ToLower(t.Label))
		if s > bestScore {
			bestScore = s
			best = t
		}
	}
	return best
}

func runeOverlapScore(a, b string) int {
	if a == "" || b == "" {
		return 0
	}
	seen := make(map[rune]bool)
	score := 0
	for _, r := range a {
		if r <= 0x20 || strings.ContainsRune("，。！？、：；,.!?:;的了在是把给我再还就都也", r) || seen[r] {
			continue
		}
		seen[r] = true
		if strings.ContainsRune(b, r) {
			score++
		}
	}
	return score
}

// OnVoiceTurnProgress 在满血大脑流式吐字或开始调用首个工具时触发，第一时间把首句计划送回语音接口。
func (v *VoiceHub) OnVoiceTurnProgress(sessionID, taskID, assistantMsgID string, parts []HubPart) {
	v.mu.Lock()
	maxAckChars := v.cfg.MaxAckChars
	var matched []*voiceAckWaiter
	for _, w := range v.waiters {
		if w.sessionID != sessionID {
			continue
		}
		if w.assistantMsgID != "" {
			if w.assistantMsgID != assistantMsgID {
				continue
			}
		} else if w.taskID != "" && w.taskID != taskID {
			continue
		}
		matched = append(matched, w)
	}
	v.mu.Unlock()
	if len(matched) == 0 {
		return
	}

	for _, w := range matched {
		ackText, ok := extractStreamingVoiceAck(parts, maxAckChars, w.hasNativeAudio)
		if !ok {
			continue
		}
		w.once.Do(func() {
			w.ch <- voiceWaitResult{spokenText: ackText, done: false}
		})
	}
}

// OnVoiceTurnFinished 在满血大脑整轮（主线或后台并发杂活）彻底执行完毕时触发：
// 1. 若有等待中的同步语音请求（纯聊天直接答完），直接返回口语答案，避免重复二次播报；
// 2. 否则生成一句自然口语完成回报，写入持久化播报队列并广播 voice.announcement SSE。
func (v *VoiceHub) OnVoiceTurnFinished(sessionID, assistantID, taskID, taskLabel, assistantMsgID, userMsgID, rawAnswer string, err error, steered bool) {
	cfg := v.GetConfig()

	// 先检查是否有正在同步等待本轮的语音请求
	v.mu.Lock()
	var matchedWaiters []*voiceAckWaiter
	for _, w := range v.waiters {
		if w.sessionID != sessionID {
			continue
		}
		if w.assistantMsgID != "" {
			if w.assistantMsgID != assistantMsgID {
				continue
			}
		} else if w.taskID != "" && w.taskID != taskID {
			continue
		}
		matchedWaiters = append(matchedWaiters, w)
	}
	tracked := v.trackedTurns[assistantMsgID]
	if tracked == nil {
		tracked = v.trackedTurns[sessionID+"|"+taskID]
	}
	isVoiceAssistant := assistantID != "" && strings.EqualFold(assistantID, cfg.AssistantID)
	v.mu.Unlock()

	// 若是因为插话被主动优雅切换的旧轮次，不发错误也不误唤醒新轮次 waiter
	if steered && errors.Is(err, context.Canceled) {
		return
	}

	// 若语音请求仍在同步等待本轮，且本轮直接答完（无异步 ack），立刻把口语答复返给同步请求并跳过二次广播
	deliveredSync := false
	if len(matchedWaiters) > 0 {
		var spoken string
		if err != nil {
			if errors.Is(err, context.Canceled) {
				spoken = "好的，已经停掉了。"
			} else {
				spoken = sanitizeSpokenText("刚才出了点问题："+err.Error(), cfg.MaxDoneChars+20)
			}
		} else {
			spoken = buildSpokenFinalReply(rawAnswer, cfg.MaxDoneChars+65)
		}
		for _, w := range matchedWaiters {
			w.once.Do(func() {
				deliveredSync = true
				w.ch <- voiceWaitResult{spokenText: spoken, done: true}
			})
		}
		if deliveredSync {
			v.markSpokenDirect(assistantMsgID)
			v.updateTaskFinalState(tracked, err, rawAnswer, spoken)
			return
		}
	}

	// 异步完成路径：仅对语音总管或语音派发的任务推送完成播报
	if tracked == nil && !isVoiceAssistant {
		return
	}
	v.mu.Lock()
	alreadySpoken := v.spokenDirect[assistantMsgID]
	notify := cfg.NotifyOnComplete
	v.mu.Unlock()
	if alreadySpoken || !notify {
		v.updateTaskFinalState(tracked, err, rawAnswer, "")
		return
	}
	if errors.Is(err, context.Canceled) {
		v.updateTaskFinalState(tracked, err, rawAnswer, "")
		return
	}

	lbl := strings.TrimSpace(strings.TrimPrefix(taskLabel, "🎙️ "))
	if tracked != nil && strings.TrimSpace(tracked.Label) != "" {
		lbl = tracked.Label
	}
	kind := "task_done"
	var spokenDone string
	if err != nil {
		kind = "task_failed"
		if lbl != "" {
			spokenDone = sanitizeSpokenText(fmt.Sprintf("%s没跑通，%s", truncateRunes(lbl, 14), err.Error()), cfg.MaxDoneChars)
		} else {
			spokenDone = sanitizeSpokenText("刚才那件事没跑通，"+err.Error(), cfg.MaxDoneChars)
		}
	} else {
		spokenDone = buildOneSentenceCompletion(lbl, rawAnswer, cfg.MaxDoneChars)
	}
	if spokenDone == "" {
		v.updateTaskFinalState(tracked, err, rawAnswer, "")
		return
	}

	v.updateTaskFinalState(tracked, err, rawAnswer, spokenDone)

	now := time.Now().UnixMilli()
	v.mu.Lock()
	v.seq++
	ann := VoiceAnnouncement{
		Seq:         v.seq,
		ID:          newShortTaskID("va"),
		Kind:        kind,
		AssistantID: firstNonEmptyString(assistantID, cfg.AssistantID),
		SessionID:   sessionID,
		TaskID:      taskID,
		TaskLabel:   lbl,
		SpokenText:  spokenDone,
		FullSummary: truncateRunes(sanitizeSpokenText(rawAnswer, 180), 180),
		SpeechRate:  cfg.SpeechRate,
		CreatedAt:   now,
	}
	v.announcements = append(v.announcements, ann)
	if len(v.announcements) > maxVoiceAnnouncements {
		v.announcements = v.announcements[len(v.announcements)-maxVoiceAnnouncements:]
	}
	v.saveLogLocked()
	v.mu.Unlock()

	if v.hub != nil {
		v.hub.publishSSE("voice.announcement", map[string]any{
			"announcement": ann,
		})
	}
}

func (v *VoiceHub) updateTaskFinalState(rec *VoiceTaskRecord, err error, rawAnswer, spokenDone string) {
	if rec == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	rec.FinishedAt = time.Now().UnixMilli()
	if err != nil {
		if errors.Is(err, context.Canceled) {
			rec.Status = "canceled"
		} else {
			rec.Status = "failed"
			rec.Summary = err.Error()
		}
	} else {
		rec.Status = "done"
		rec.Summary = truncateRunes(sanitizeSpokenText(rawAnswer, 160), 160)
	}
	if spokenDone != "" {
		rec.SpokenDone = spokenDone
	}
}

var (
	voiceAckTagRe  = regexp.MustCompile(`(?s)<voice_ack>(.*?)</voice_ack>`)
	voiceDoneTagRe = regexp.MustCompile(`(?s)<voice_done>(.*?)</voice_done>`)
	mdFencedRe     = regexp.MustCompile("(?s)```.*?```")
	mdLinkRe       = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	urlInlineRe    = regexp.MustCompile(`https?://\S+|file://\S+`)
	unixPathRe     = regexp.MustCompile(`(?:/[A-Za-z0-9._-]+){2,}`)
	winPathRe      = regexp.MustCompile(`[A-Za-z]:\\[^\s，。！？]+`)
	internalIDRe   = regexp.MustCompile(`\b(?:link|agy|td|nt|bg|ast|med|auto)_[A-Za-z0-9_]{8,}\b`)
	mdDecorRe      = regexp.MustCompile(`[#*_~` + "`" + `>|]+`)
)

// extractPartsPlainText 提取所有文本段落原文（供语音解析使用）。
func extractPartsPlainText(parts []HubPart) string {
	var b strings.Builder
	for _, p := range parts {
		if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// cleanVoiceTagsForDisplay 在落盘到聊天界面前剥离内部语音控制标签，保留自然中文正文。
func cleanVoiceTagsForDisplay(parts []HubPart) []HubPart {
	out := make([]HubPart, len(parts))
	for i, p := range parts {
		out[i] = p
		if p.Type == "text" && p.Text != "" {
			t := voiceAckTagRe.ReplaceAllString(p.Text, "$1")
			t = voiceDoneTagRe.ReplaceAllString(t, "")
			t = strings.ReplaceAll(t, "<voice_ack>", "")
			t = strings.ReplaceAll(t, "</voice_ack>", "")
			t = strings.ReplaceAll(t, "<voice_done>", "")
			t = strings.ReplaceAll(t, "</voice_done>", "")
			out[i].Text = strings.TrimSpace(t)
		}
	}
	return out
}

func isEmptyToolInput(in any) bool {
	if in == nil {
		return true
	}
	if m, ok := in.(map[string]any); ok {
		return len(m) == 0
	}
	return false
}

// isVoiceAudioReadTool 判断该工具调用是否是原声直听阶段用于读取临时录音文件的 read_file。
// 注意：agy 的首条 step_update 可能早于 tool_info.parameters 到达，因此开启原声直听时，
// 第 0 个尚未带参数的 read_file / 占位工具名也视作正在听取原声，防止提前触发默认 ack。
func isVoiceAudioReadTool(p HubPart, hasNativeAudio bool, toolIdx int) bool {
	if p.Type != "tool" {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(p.ToolName))
	isReadLike := name == "read_file" || name == "view_file" || strings.HasSuffix(name, "_read_file")
	if !isEmptyToolInput(p.Input) {
		raw, _ := json.Marshal(p.Input)
		s := strings.ToLower(string(raw))
		if strings.Contains(s, voiceTempAudioDir) {
			return true
		}
		return isReadLike && strings.Contains(s, ".wav")
	}
	if hasNativeAudio && toolIdx == 0 {
		return isReadLike || name == "" || name == "工具执行"
	}
	return false
}

// extractStreamingVoiceAck 从流式输出中尽早捕获满血大脑说出的首句计划：
// 1) 任意文本段中一旦出现闭合的 <voice_ack>...</voice_ack> 立即返回；
// 2) 若模型未带标签但已开始调用业务工具（跳过第一步原声直听的 read_file 音频读取），则取其前面的开场句。
func extractStreamingVoiceAck(parts []HubPart, maxChars int, hasNativeAudio bool) (string, bool) {
	var allText strings.Builder
	var beforeBizToolText strings.Builder
	sawBizTool := false
	toolIdx := 0
	for _, p := range parts {
		if p.Type == "tool" {
			if isVoiceAudioReadTool(p, hasNativeAudio, toolIdx) {
				// 大脑正在原声听取临时 WAV，不算进入业务执行，继续等它听完开口！
				toolIdx++
				continue
			}
			sawBizTool = true
			break
		}
		if p.Type == "text" && p.Text != "" {
			allText.WriteString(p.Text)
			beforeBizToolText.WriteString(p.Text)
		}
	}
	if m := voiceAckTagRe.FindStringSubmatch(allText.String()); len(m) == 2 {
		clean := sanitizeSpokenText(m[1], maxChars)
		if clean != "" {
			return clean, true
		}
	}
	if sawBizTool {
		clean := sanitizeSpokenText(beforeBizToolText.String(), maxChars)
		if clean != "" {
			return clean, true
		}
		return "好的，我这就开始处理，弄完告诉你。", true
	}
	return "", false
}

func buildSpokenFinalReply(rawAnswer string, maxChars int) string {
	if m := voiceDoneTagRe.FindStringSubmatch(rawAnswer); len(m) == 2 {
		if clean := sanitizeSpokenText(m[1], maxChars); clean != "" {
			return clean
		}
	}
	cleaned := voiceAckTagRe.ReplaceAllString(rawAnswer, "$1")
	return sanitizeSpokenText(cleaned, maxChars)
}

func buildOneSentenceCompletion(taskLabel, rawAnswer string, maxChars int) string {
	if m := voiceDoneTagRe.FindStringSubmatch(rawAnswer); len(m) == 2 {
		if clean := sanitizeSpokenText(m[1], maxChars); clean != "" {
			return clean
		}
	}
	// 剥离首段 <voice_ack> 计划文本，只压缩真正的执行结论
	body := voiceAckTagRe.ReplaceAllString(rawAnswer, "")
	summary := sanitizeSpokenText(body, maxChars)
	if summary == "" {
		if taskLabel != "" {
			return fmt.Sprintf("「%s」已经处理完了，详情放在对话里了。", truncateRunes(taskLabel, 14))
		}
		return "刚才那件事已经处理完了。"
	}
	// 若总结本身尚未带任务主题且留有字数空间，轻前缀一下让用户在多杂活并行时一眼分辨是哪件干完了
	if taskLabel != "" {
		shortLbl := truncateRunes(strings.TrimSpace(taskLabel), 10)
		if shortLbl != "" && !strings.Contains(summary, shortLbl) && len([]rune(shortLbl))+len([]rune(summary))+4 <= maxChars+8 {
			return shortLbl + "弄好了，" + summary
		}
	}
	return summary
}

// sanitizeSpokenText 把 Markdown/路径/代码/JSON 压缩为适合耳机朗读的自然口语短句。
func sanitizeSpokenText(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = defaultVoiceMaxDoneChars
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = mdFencedRe.ReplaceAllString(s, " ")
	s = voiceAckTagRe.ReplaceAllString(s, "$1")
	s = voiceDoneTagRe.ReplaceAllString(s, "$1")
	s = mdLinkRe.ReplaceAllString(s, "$1")
	s = urlInlineRe.ReplaceAllString(s, "")
	s = unixPathRe.ReplaceAllString(s, "")
	s = winPathRe.ReplaceAllString(s, "")
	s = internalIDRe.ReplaceAllString(s, "")
	s = mdDecorRe.ReplaceAllString(s, " ")

	lines := strings.Split(s, "\n")
	picked := make([]string, 0, len(lines))
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		ln = strings.TrimLeft(ln, "-•*0123456789.)） ")
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "{") || strings.HasPrefix(ln, "[") || strings.HasPrefix(ln, "---") {
			continue
		}
		picked = append(picked, ln)
		if len([]rune(strings.Join(picked, "，"))) >= maxRunes+20 {
			break
		}
	}
	joined := strings.Join(strings.Fields(strings.Join(picked, "，")), " ")
	joined = strings.ReplaceAll(joined, "，，", "，")
	joined = strings.ReplaceAll(joined, "。，", "。")
	joined = strings.Trim(joined, "，,：: ")

	runes := []rune(joined)
	if len(runes) <= maxRunes {
		return joined
	}
	// 优先在自然句号/感叹号/问号/逗号处截断，避免半句话生硬掐断
	cut := maxRunes
	for i := maxRunes; i >= maxRunes/2; i-- {
		r := runes[i-1]
		if r == '。' || r == '！' || r == '？' || r == '；' {
			return string(runes[:i])
		}
		if r == '，' && cut == maxRunes {
			cut = i - 1
		}
	}
	return strings.TrimRight(string(runes[:cut]), "，,、 ") + "。"
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// RegisterRoutes 注册带鉴权的随身语音中枢 HTTP 接口。
func (v *VoiceHub) RegisterRoutes(mux *http.ServeMux, auth *AuthManager) {
	mux.HandleFunc("POST /hub/api/voice/turn", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req VoiceTurnRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "语音请求 JSON 格式错误"})
			return
		}
		resp, err := v.HandleTurn(r.Context(), req)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("GET /hub/api/voice/status", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		cfg := v.GetConfig()
		astID := v.resolveAssistantID(r.URL.Query().Get("assistantId"))
		sess, _, err := v.assistants.OpenSession(r.Context(), astID)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		v.hub.mu.Lock()
		active := v.hub.activeTasksLocked(sess.ID)
		v.hub.mu.Unlock()

		v.mu.Lock()
		recentTasks := make([]VoiceTaskRecord, 0, len(v.tasks))
		for i := len(v.tasks) - 1; i >= 0 && len(recentTasks) < 10; i-- {
			recentTasks = append(recentTasks, *v.tasks[i])
		}
		seq := v.seq
		v.mu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":          true,
			"assistantId": astID,
			"sessionId":   sess.ID,
			"speechRate":  cfg.SpeechRate,
			"activeTasks": active,
			"recentTasks": recentTasks,
			"latestSeq":   seq,
		})
	}))

	mux.HandleFunc("GET /hub/api/voice/announcements", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("after")), 10, 64)
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		if limit <= 0 || limit > maxVoiceAnnouncements {
			limit = 20
		}
		v.mu.Lock()
		items := make([]VoiceAnnouncement, 0, limit)
		for _, a := range v.announcements {
			if a.Seq > after {
				items = append(items, a)
			}
		}
		if len(items) > limit {
			items = items[len(items)-limit:]
		}
		seq := v.seq
		v.mu.Unlock()

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"latestSeq":     seq,
			"announcements": items,
		})
	}))

	mux.HandleFunc("GET /hub/api/voice/config", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"config": v.GetConfig(),
		})
	}))

	mux.HandleFunc("PUT /hub/api/voice/config", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var in VoiceConfig
		if err := json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "语音配置 JSON 格式错误"})
			return
		}
		updated, err := v.UpdateConfig(in)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"config": updated,
		})
	}))

	v.registerBiometricRoutes(mux, auth)
}
