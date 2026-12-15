package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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

	mu          sync.Mutex
	sessions    map[string]*cliSessionRecord
	paths       map[string]string // sessionID -> .json 文件路径
	cancels     map[string]context.CancelFunc
	activeTurns map[string]*HubMessage
	turnDone    map[string]chan struct{}

	sseMu   sync.Mutex
	sseSubs map[chan []byte]struct{}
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

	Threads             map[string]engineThread `json:"engineThreads,omitempty"`
	LastEngine          string                  `json:"lastEngine,omitempty"`
	InjectedAgentKey       string                  `json:"injectedAgentKey,omitempty"`
	InjectedAgentTurns     int                     `json:"injectedAgentTurns,omitempty"`
	InjectedSkillsKey      string                  `json:"injectedSkillsKey,omitempty"`
	InjectedSkillsTurns    int                     `json:"injectedSkillsTurns,omitempty"`
	InjectedAssistantKey   string                  `json:"injectedAssistantKey,omitempty"`
	InjectedAssistantTurns int                     `json:"injectedAssistantTurns,omitempty"`
	PendingForkContext     string                  `json:"pendingForkContext,omitempty"`
	Messages            []HubMessage            `json:"messages"`
}

func newCLIHub(primary string, engine cliEngine, workspaceDir, chatsDir string, nodes *NodeManager) *CLIHub {
	a := &CLIHub{
		primary: primary, engines: map[string]cliEngine{primary: engine},
		workspaceDir: workspaceDir,
		chatsDir:     filepath.Clean(chatsDir),
		nodes:        nodes,
		sessions:     make(map[string]*cliSessionRecord),
		paths:        make(map[string]string),
		cancels:      make(map[string]context.CancelFunc),
		activeTurns:  make(map[string]*HubMessage),
		turnDone:     make(map[string]chan struct{}),
		sseSubs:      make(map[chan []byte]struct{}),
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

func (a *CLIHub) loadFromDisk() {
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
		return nil
	})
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
	target := a.jsonPath(rec.NodeID, rec.ProjectDir, rec.ID)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(rec, "", "  ")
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
	}
	a.paths[rec.ID] = target
	return nil
}

func isCriticalSSEEvent(evType string) bool {
	switch evType {
	case "session.user.message",
		"session.execution.started",
		"session.execution.succeeded",
		"session.execution.failed",
		"session.execution.interrupted",
		"session.list.changed",
		"continuity.changed",
		"automations.changed",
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

// 只有真正完成的末条回复代表新结果；改名、移目录不会制造未读。
func sessionSummary(rec *cliSessionRecord) HubSession {
	hs := rec.HubSession
	if hs.Busy || len(rec.Messages) == 0 {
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

func (a *CLIHub) ListSessions(ctx context.Context) ([]HubSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]HubSession, 0, len(a.sessions))
	for _, rec := range a.sessions {
		out = append(out, sessionSummary(rec))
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
	return sessionSummary(rec), len(rec.Messages), true
}

func (a *CLIHub) createSessionInternal(ctx context.Context, title, nodeID, projectDir string, model *ModelRef, hidden bool, assistantID string) (*HubSession, error) {
	if nodeID == "" {
		nodeID = "mac"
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
	hs := sessionSummary(rec)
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
	var cancelFn context.CancelFunc
	if archived {
		cancelFn = a.cancels[id]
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
	if cancelFn != nil {
		cancelFn()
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
	if cancel, ok := a.cancels[id]; ok {
		cancel()
		delete(a.cancels, id)
	}
	delete(a.activeTurns, id)
	if prev, ok := a.paths[id]; ok {
		_ = os.Remove(prev)
		a.pruneEmptyDirs(filepath.Dir(prev))
		delete(a.paths, id)
	}
	delete(a.sessions, id)
	a.mu.Unlock()
	a.discard(id)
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

func (a *CLIHub) GetMessages(ctx context.Context, id string) ([]HubMessage, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.sessions[id]
	if !ok {
		return nil, fmt.Errorf("会话不存在: %s", id)
	}
	out := make([]HubMessage, len(rec.Messages), len(rec.Messages)+1)
	copy(out, rec.Messages)
	if live, ok := a.activeTurns[id]; ok && live != nil {
		out = append(out, cloneHubMessage(live))
	}
	return out, nil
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
	if err := a.saveLocked(newRec); err != nil {
		a.mu.Unlock()
		return nil, err
	}
	a.sessions[newRec.ID] = newRec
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
		if rec.Busy || hasActive || hasCancel {
			seen[id] = struct{}{}
			out = append(out, BusySessionInfo{
				ID:            rec.ID,
				Title:         rec.Title,
				NodeID:        rec.NodeID,
				BusyStartedAt: rec.BusyStartedAt,
			})
		}
	}
	for id := range a.activeTurns {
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
	for sid, live := range a.activeTurns {
		rec, ok := a.sessions[sid]
		if !ok {
			delete(a.activeTurns, sid)
			continue
		}
		if live != nil && len(live.Parts) > 0 {
			cp := cloneHubMessage(live)
			for i := range cp.Parts {
				if cp.Parts[i].Type == "tool" && cp.Parts[i].Status == "running" {
					cp.Parts[i].Status = "error"
				}
			}
			exists := false
			for _, existing := range rec.Messages {
				if existing.ID == cp.ID {
					exists = true
					break
				}
			}
			if !exists {
				rec.Messages = append(rec.Messages, cp)
			}
		}
		rec.Messages = append(rec.Messages, HubMessage{
			ID:        newSessionID(),
			Role:      "error",
			CreatedAt: now,
			Text:      "服务已热更新重启，本轮执行已中断（已自动保留中断前进度，可继续追问）",
		})
		rec.UpdatedAt = now
		rec.Busy = false
		rec.BusyStartedAt = 0
		delete(a.activeTurns, sid)
		_ = a.saveLocked(rec)
	}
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
