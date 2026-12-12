package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// AGYAdapter 将腾讯云 Antigravity CLI（agy --input-format stream-json --output-format stream-json）适配为统一云端大脑
type AGYAdapter struct {
	agyBin       string
	workspaceDir string
	proxyURL     string
	chatsDir     string
	nodes        *NodeManager
	uploads      *TempUploadStore

	mu          sync.Mutex
	sessions    map[string]*agySessionRecord
	paths       map[string]string // sessionID -> .json 文件路径
	cancels     map[string]context.CancelFunc
	activeTurns map[string]*HubMessage
	turnDone    map[string]chan struct{}
	workers     map[string]*agyWorker

	sseMu   sync.Mutex
	sseSubs map[chan []byte]struct{}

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

type agySessionRecord struct {
	HubSession
	AGYConversationID   string       `json:"agyConversationId,omitempty"`
	InjectedAgentKey    string       `json:"injectedAgentKey,omitempty"`
	InjectedAgentTurns  int          `json:"injectedAgentTurns,omitempty"`
	InjectedSkillsKey   string       `json:"injectedSkillsKey,omitempty"`
	InjectedSkillsTurns int          `json:"injectedSkillsTurns,omitempty"`
	PendingForkContext  string       `json:"pendingForkContext,omitempty"`
	Messages            []HubMessage `json:"messages"`
}

// NewAGYAdapter 初始化 AGY 适配器并从 <chatsDir>/<电脑>/<项目>/<sessionID>.json 加载纯文本会话
func NewAGYAdapter(agyBin, workspaceDir, proxyURL, chatsDir string, nodes *NodeManager) *AGYAdapter {
	a := &AGYAdapter{
		agyBin:       agyBin,
		workspaceDir: workspaceDir,
		proxyURL:     strings.TrimSpace(proxyURL),
		chatsDir:     filepath.Clean(chatsDir),
		nodes:        nodes,
		sessions:     make(map[string]*agySessionRecord),
		paths:        make(map[string]string),
		cancels:      make(map[string]context.CancelFunc),
		activeTurns:  make(map[string]*HubMessage),
		turnDone:     make(map[string]chan struct{}),
		workers:      make(map[string]*agyWorker),
		sseSubs:      make(map[chan []byte]struct{}),
	}
	_ = os.MkdirAll(a.chatsDir, 0700)
	a.loadFromDisk()
	go a.reapIdleWorkers()
	return a
}

// SetUploadStore 绑定临时图片上传管理器，用于每轮结束后立即清理临时图片
func (a *AGYAdapter) SetUploadStore(u *TempUploadStore) {
	a.uploads = u
}

func (a *AGYAdapter) reapIdleWorkers() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		cutoff := time.Now().Add(-15 * time.Minute)
		var toClose []*agyWorker
		a.mu.Lock()
		for sid, w := range a.workers {
			if !w.isAlive() || (!w.busy && w.lastUsed.Before(cutoff)) {
				toClose = append(toClose, w)
				delete(a.workers, sid)
			}
		}
		a.mu.Unlock()
		for _, w := range toClose {
			w.close()
		}
	}
}

func (a *AGYAdapter) Name() string {
	return "agy"
}

func (a *AGYAdapter) loadFromDisk() {
	_ = filepath.WalkDir(a.chatsDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return nil
		}
		var rec agySessionRecord
		if err := json.Unmarshal(raw, &rec); err != nil || rec.ID == "" {
			return nil
		}
		rec.Busy = false
		rec.BusyStartedAt = 0
		a.sessions[rec.ID] = &rec
		a.paths[rec.ID] = p
		return nil
	})
}

func newSessionID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("agy_%d_%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

func (a *AGYAdapter) jsonPath(nodeID, projectDir, sessionID string) string {
	nodeFolder := sanitizeSegment(strings.ToLower(nodeID), "mac")
	projFolder := projectFolderName(projectDir)
	fileName := sanitizeSegment(sessionID, "session") + ".json"
	return filepath.Join(a.chatsDir, nodeFolder, projFolder, fileName)
}

func (a *AGYAdapter) pruneEmptyDirs(dir string) {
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
func (a *AGYAdapter) saveLocked(rec *agySessionRecord) error {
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

func (a *AGYAdapter) cmdEnv() []string {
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

func isCriticalSSEEvent(evType string) bool {
	switch evType {
	case "session.user.message",
		"session.execution.started",
		"session.execution.succeeded",
		"session.execution.failed",
		"session.execution.interrupted",
		"session.list.changed",
		"automations.changed":
		return true
	default:
		return false
	}
}

// PublishEvent 对外暴露事件广播入口，供自动化调度器等模块实时推送状态变更
func (a *AGYAdapter) PublishEvent(evType string, data map[string]any) {
	a.publishSSE(evType, data)
}

func (a *AGYAdapter) publishSSE(evType string, data map[string]any) {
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

func (a *AGYAdapter) ListSessions(ctx context.Context) ([]HubSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]HubSession, 0, len(a.sessions))
	for _, rec := range a.sessions {
		hs := rec.HubSession
		out = append(out, hs)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out, nil
}

func (a *AGYAdapter) CreateSession(ctx context.Context, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error) {
	return a.createSessionInternal(ctx, title, nodeID, projectDir, model, false)
}

// CreateHiddenSession 创建不展示在用户左侧对话栏的后台内部会话（用于自动化巡检、子任务等）
func (a *AGYAdapter) CreateHiddenSession(ctx context.Context, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error) {
	return a.createSessionInternal(ctx, title, nodeID, projectDir, model, true)
}

func (a *AGYAdapter) createSessionInternal(ctx context.Context, title, nodeID, projectDir string, model *ModelRef, hidden bool) (*HubSession, error) {
	if nodeID == "" {
		nodeID = "mac"
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "新对话"
	}
	now := time.Now().UnixMilli()
	rec := &agySessionRecord{
		HubSession: HubSession{
			ID:             newSessionID(),
			Title:          title,
			CreatedAt:      now,
			UpdatedAt:      now,
			Hidden:         hidden,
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
func (a *AGYAdapter) SetSessionHidden(ctx context.Context, id string, hidden bool) error {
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

func (a *AGYAdapter) GetSession(ctx context.Context, id string) (*HubSession, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.sessions[id]
	if !ok {
		return nil, fmt.Errorf("会话不存在: %s", id)
	}
	hs := rec.HubSession
	return &hs, nil
}

func (a *AGYAdapter) UpdateSession(ctx context.Context, id string, title *string, nodeID, projectDir *string, model *ModelRef) error {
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
func (a *AGYAdapter) SetSessionArchived(ctx context.Context, id string, archived bool) error {
	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return fmt.Errorf("会话不存在: %s", id)
	}
	var cancelFn context.CancelFunc
	var w *agyWorker
	if archived {
		if c, ok := a.cancels[id]; ok {
			cancelFn = c
			delete(a.cancels, id)
		}
		w = a.workers[id]
		delete(a.workers, id)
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
	if w != nil {
		w.close()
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

func (a *AGYAdapter) DeleteSession(ctx context.Context, id string) error {
	a.mu.Lock()
	if cancel, ok := a.cancels[id]; ok {
		cancel()
		delete(a.cancels, id)
	}
	w := a.workers[id]
	delete(a.workers, id)
	delete(a.activeTurns, id)
	if prev, ok := a.paths[id]; ok {
		_ = os.Remove(prev)
		a.pruneEmptyDirs(filepath.Dir(prev))
		delete(a.paths, id)
	}
	delete(a.sessions, id)
	a.mu.Unlock()
	if w != nil {
		w.close()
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

func (a *AGYAdapter) GetMessages(ctx context.Context, id string) ([]HubMessage, error) {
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

// pickFastTitleModel 优先选取轻量低思考档位模型用于快速生成会话标题
func (a *AGYAdapter) pickFastTitleModel(fallback *ModelRef) string {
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
	picked = strings.Trim(picked, "\"'“”‘’《》【】「」『』`")
	picked = strings.TrimRight(picked, "。！？.!?：:；;")
	picked = strings.TrimSpace(picked)
	r := []rune(picked)
	if len(r) > 26 {
		picked = string(r[:26])
	}
	return strings.TrimSpace(picked)
}

// AutoTitleSession 基于整段对话实际讨论与完成内容，调用轻量模型生成精准中文标题
func (a *AGYAdapter) AutoTitleSession(ctx context.Context, id string) (string, error) {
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

	prompt := fmt.Sprintf(
		"请根据以下对话的真实主题与后续实际完成的任务（若后期主题发生偏移，以后期核心任务为准），生成一个精准简洁的中文标题。\n"+
			"当前旧标题：%s\n"+
			"严格要求：只输出标题本身，不要引号、不要前缀、不要解释、不要末尾标点，长度控制在 8 到 18 个汉字以内。\n\n对话摘录：\n%s",
		oldTitle, transcript.String(),
	)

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

	title := cleanGeneratedTitle(stdoutBuf.String())
	if title == "" {
		return "", errors.New("模型未返回有效标题")
	}

	if err := a.UpdateSession(ctx, id, &title, nil, nil, nil); err != nil {
		return "", err
	}
	return title, nil
}

// ForkSession 从指定历史消息楼层分叉出独立新会话：保留前置可视化消息记录，并在首轮自动注入分叉上下文供新分支无缝接续
func (a *AGYAdapter) ForkSession(ctx context.Context, srcID, upToMessageID string) (*HubSession, error) {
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
	newRec := &agySessionRecord{
		HubSession: HubSession{
			ID:             newSessionID(),
			Title:          "⑂ " + baseTitle,
			CreatedAt:      now,
			UpdatedAt:      now,
			NodeID:         src.NodeID,
			ProjectDir:     src.ProjectDir,
			HomeNodeID:     homeNode,
			HomeProjectDir: homeDir,
			Model:      modelCopy,
			ForkedFrom: src.ID,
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

type promptInjectState struct {
	agentKey    string
	agentTurns  int
	skillsKey   string
	skillsTurns int
}

// isASCIIAlphaNum 判断字节是否为 ASCII 字母或数字，用于短英文词（如 oa/uu/awp）的边界匹配，避免把 load 误匹配成 oa
func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func containsTokenWithASCIIBoundary(lowerText, token string) bool {
	if token == "" {
		return false
	}
	isASCII := true
	for i := 0; i < len(token); i++ {
		if token[i] >= 128 {
			isASCII = false
			break
		}
	}
	if !isASCII || len(token) >= 5 {
		return strings.Contains(lowerText, token)
	}
	start := 0
	for {
		idx := strings.Index(lowerText[start:], token)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(token)
		leftOK := pos == 0 || !isASCIIAlphaNum(lowerText[pos-1])
		rightOK := end == len(lowerText) || !isASCIIAlphaNum(lowerText[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

// matchSkillsForPrompt 根据本轮用户提问，精准匹配可能命中的远端 Skill（防上下文压缩后遗忘直接直推对应 SKILL.md 路径）
func matchSkillsForPrompt(skills []ProjectSkillItem, userText string) []ProjectSkillItem {
	q := strings.ToLower(strings.TrimSpace(userText))
	if q == "" || len(skills) == 0 {
		return nil
	}
	genericSkip := map[string]bool{
		"kt": true, "run": true, "mac": true, "win": true, "use": true,
		"agent": true, "local": true, "remote": true, "api": true, "cloud": true,
		"client": true, "server": true, "tool": true, "tools": true, "cli": true,
	}
	// 高频中文/业务同义触发词补充（当 Skill 描述包含该词组且用户本轮也提到时直推）
	domainHints := []string{
		"oa", "泛微", "审批", "流程", "待办", "表单", "草稿", "年假", "假期", "通讯录", "人事",
		"邮件", "outlook", "teams", "日历", "会议室", "会议",
		"awp", "堡垒机", "sftp", "devops", "流水线", "lmp", "eureka",
		"dpl", "贸易合规", "天眼查", "confluence", "wiki", "知识库", "腾讯文档",
		"云打印", "打印", "网盘", "filez", "物料", "借用", "改密码", "密码同步",
		"pxe", "ipkvm", "装机", "重装", "earth", "部署", "uu远程", "pdf", "3d打印", "cad",
	}

	type scored struct {
		sk    ProjectSkillItem
		score int
	}
	var hits []scored
	for _, sk := range skills {
		score := 0
		nameLower := strings.ToLower(strings.TrimSpace(sk.Name))
		descLower := strings.ToLower(sk.Description)
		if nameLower != "" && strings.Contains(q, nameLower) {
			score += 10
		}
		for _, tok := range strings.FieldsFunc(nameLower, func(r rune) bool {
			return r == '-' || r == '_' || r == ' '
		}) {
			if len(tok) < 2 || genericSkip[tok] {
				continue
			}
			if containsTokenWithASCIIBoundary(q, tok) {
				score += 5
			}
		}
		for _, kw := range domainHints {
			if containsTokenWithASCIIBoundary(q, kw) && containsTokenWithASCIIBoundary(descLower+" "+nameLower, kw) {
				score += 3
			}
		}
		if score > 0 {
			hits = append(hits, scored{sk: sk, score: score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		return hits[i].score > hits[j].score
	})
	if len(hits) > 6 {
		hits = hits[:6]
	}
	out := make([]ProjectSkillItem, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.sk)
	}
	return out
}

func (a *AGYAdapter) buildPromptPrefix(ctx context.Context, sessionID, nodeID, projectDir, userText string, prev promptInjectState, forceFullRefresh bool) (string, promptInjectState) {
	var nodeInfo NodeStatus
	for _, st := range a.nodes.ProbeAll(ctx) {
		if st.ID == nodeID {
			nodeInfo = st
			break
		}
	}
	nodeDesc := nodeID
	if nodeInfo.Name != "" {
		nodeDesc = fmt.Sprintf("%s (%s)", nodeInfo.Name, nodeID)
	}
	dirText := projectDir
	if strings.TrimSpace(dirText) == "" {
		dirText = "(未指定具体目录)"
	}

	var b strings.Builder
	b.WriteString("[个人助手]: 以用户的目标和明确约束为准，在已授权范围内自主选择 Skill、接口、浏览器或本机工具；简单任务直接做，复杂任务拆成可验证的步骤，根据实际结果推进。用回执或状态核验结果，不把尝试当作完成。只有缺少关键信息、需要本人验证或将超出授权范围时才请用户介入。\n")
	b.WriteString("[上下文目标电脑]: ")
	b.WriteString(nodeDesc)
	b.WriteString("\n[目标工作目录]: ")
	b.WriteString(dirText)
	if strings.TrimSpace(sessionID) != "" {
		b.WriteString("\n[当前会话 ID]: ")
		b.WriteString(strings.TrimSpace(sessionID))
	}
	b.WriteString("\n[设备状态]: ")
	if nodeInfo.HasLocalMCP && !nodeInfo.Online {
		b.WriteString("离线 (" + nodeInfo.StatusText + ")\n")
		b.WriteString("[约束]: 目标电脑当前离线，禁止伪造或降级为其它机器执行该电脑的本地操作；如任务无需本地操作可直接纯文本回答，否则明确告知用户目标设备离线。\n")
	} else if nodeInfo.HasLocalMCP {
		b.WriteString("在线 (" + nodeInfo.StatusText + ")\n")
		if nodeID == "mac" {
			b.WriteString("[约束]: 当前对话运行在腾讯云 Linux 上，但目标电脑是用户的 MacBook Air。操作 Mac 时使用目标机工具 mac_desktop、mac_peekaboo、mac_chrome 或已授权的 Link 远程桌面。已授权任务内的普通确认可在核对弹窗后直接代点并核验结果；需要本人认证或新增权限时不得视作已获同意。不要用云端本机文件或命令冒充 Mac；严禁扫描 ~/Library/CloudStorage、OneDrive 或 iCloud。\n")
		} else if nodeID == "win" {
			b.WriteString("[约束]: 当前对话运行在腾讯云 Linux 上，但目标电脑是用户的 Windows。操作 Windows 文件/PowerShell/手机 ADB/桌面 GUI/Chrome 浏览器必须通过 call_mcp_tool 调用 win_desktop（文件与 PowerShell，含手机 C:\\remote-agent-hub\\bin\\adb.cmd）、win_gui（Windows 桌面 GUI agent-desktop）、win_chrome（Windows Chrome 浏览器），严禁调用云端本机 run_command/view_file/list_dir 冒充 Windows 本机。\n")
		}
	} else {
		b.WriteString("云端服务器本机在线\n")
		b.WriteString("[约束]: 维护腾讯云 Linux 本机时工作目录请使用 /opt/remote-agent-hub/workspace（如为迁移会话，执行命令前请显式使用腾讯云真实路径或 cd /opt/remote-agent-hub/workspace）。\n")
	}

	// 并行探测目标工作目录的 AGENTS.md/Agent.md 与可用 Skill 渐进式索引
	next := prev
	sameAsHubRoot := !nodeInfo.HasLocalMCP && strings.TrimSpace(projectDir) != "" &&
		filepath.Clean(projectDir) == filepath.Clean(a.workspaceDir)
	nodeReachable := !nodeInfo.HasLocalMCP || nodeInfo.Online

	var rule ProjectAgentRule
	var skillIdx ProjectSkillIndex
	if nodeReachable {
		var wg sync.WaitGroup
		if !sameAsHubRoot && strings.TrimSpace(projectDir) != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rctx, rcancel := context.WithTimeout(ctx, 3500*time.Millisecond)
				defer rcancel()
				rule = a.nodes.ReadProjectAgentMD(rctx, nodeID, projectDir)
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sctx, scancel := context.WithTimeout(ctx, 4000*time.Millisecond)
			defer scancel()
			skillIdx = a.nodes.ReadProjectSkills(sctx, nodeID, projectDir, false)
		}()
		wg.Wait()
	}

	if !sameAsHubRoot && strings.TrimSpace(projectDir) != "" && nodeReachable {
		if rule.Found {
			curKey := fmt.Sprintf("%s|%s|%s|%s", nodeID, strings.TrimSpace(projectDir), rule.FilePath, rule.Hash)
			if forceFullRefresh || curKey != prev.agentKey || prev.agentTurns >= 8 {
				b.WriteString(fmt.Sprintf("\n[目录级 Agent 规则（已自动从目标目录 %s 映射注入，必须严格遵守）]:\n<PROJECT_AGENT_RULES path=%q>\n%s\n</PROJECT_AGENT_RULES>\n", rule.FilePath, rule.FilePath, rule.Content))
				next.agentKey = curKey
				next.agentTurns = 0
			} else {
				b.WriteString(fmt.Sprintf("[目录级 Agent 规则]: 已自动映射 %s（内容未变动，继续沿用上文已注入的项目规则）\n", rule.FilePath))
				next.agentKey = prev.agentKey
				next.agentTurns = prev.agentTurns + 1
			}
		} else {
			next.agentKey = ""
			next.agentTurns = 0
		}
	}

	if nodeReachable {
		if len(skillIdx.Skills) > 0 {
			toolHint := "本机工具"
			if nodeID == "mac" {
				toolHint = "mac_desktop"
			} else if nodeID == "win" {
				toolHint = "win_desktop"
			}
			curSkillsKey := fmt.Sprintf("%s|%s|%s", nodeID, strings.TrimSpace(projectDir), skillIdx.Hash)
			if forceFullRefresh || curSkillsKey != prev.skillsKey || prev.skillsTurns >= 6 {
				b.WriteString(fmt.Sprintf("\n[目标电脑可用 Skill 索引（选用某项 Skill 时，通过 %s 读取其 SKILL.md 并按说明执行）]:\n<REMOTE_SKILLS node=%q count=\"%d\">\n", toolHint, nodeID, len(skillIdx.Skills)))
				for _, sk := range skillIdx.Skills {
					tag := "全局"
					if sk.Scope == "project" {
						tag = "项目"
					}
					b.WriteString(fmt.Sprintf("- [%s] %s: %s (路径: %s)\n", tag, sk.Name, sk.Description, sk.SkillPath))
				}
				b.WriteString("</REMOTE_SKILLS>\n")
				next.skillsKey = curSkillsKey
				next.skillsTurns = 0
			} else {
				// 即使未触发全量重注，也每轮常驻极简全名目录（防上下文压缩丢 Skill），并对本轮命中关键词的 Skill 直推完整路径
				names := make([]string, 0, len(skillIdx.Skills))
				for _, sk := range skillIdx.Skills {
					names = append(names, sk.Name)
				}
				b.WriteString(fmt.Sprintf("[目标电脑可用 Skill 速览（共 %d 个；选用时通过 %s 读取其 SKILL.md）]: %s\n", len(skillIdx.Skills), toolHint, strings.Join(names, ", ")))
				if matched := matchSkillsForPrompt(skillIdx.Skills, userText); len(matched) > 0 {
					b.WriteString(fmt.Sprintf("<MATCHED_SKILLS node=%q hint=\"以下 Skill 与本轮提问可能相关，按需选用\">\n", nodeID))
					for _, sk := range matched {
						tag := "全局"
						if sk.Scope == "project" {
							tag = "项目"
						}
						b.WriteString(fmt.Sprintf("- [%s] %s: %s (路径: %s)\n", tag, sk.Name, sk.Description, sk.SkillPath))
					}
					b.WriteString("</MATCHED_SKILLS>\n")
				}
				next.skillsKey = prev.skillsKey
				next.skillsTurns = prev.skillsTurns + 1
			}
		} else {
			next.skillsKey = ""
			next.skillsTurns = 0
		}
	}

	b.WriteString("\n[用户请求]:\n")
	return b.String(), next
}

func (a *AGYAdapter) SendPrompt(ctx context.Context, id, text string, model *ModelRef) error {
	return a.SendPromptWithImages(ctx, id, text, nil, model)
}

// LastUserMessageID 返回当前会话最近一条用户消息的正式 ID，供前端对齐乐观消息
func (a *AGYAdapter) LastUserMessageID(id string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.sessions[id]
	if !ok {
		return ""
	}
	for i := len(rec.Messages) - 1; i >= 0; i-- {
		if rec.Messages[i].Role == "user" {
			return rec.Messages[i].ID
		}
	}
	return ""
}

// SendPromptWithImages 支持附带临时图片路径发起提问，会话持久化始终保持纯文本
func (a *AGYAdapter) SendPromptWithImages(ctx context.Context, id, text string, images []PromptImage, model *ModelRef) error {
	a.mu.Lock()
	rec, ok := a.sessions[id]
	if !ok {
		a.mu.Unlock()
		return fmt.Errorf("会话不存在: %s", id)
	}
	if rec.Busy {
		doneCh := a.turnDone[id]
		a.mu.Unlock()
		_ = a.Interrupt(ctx, id)
		if doneCh != nil {
			select {
			case <-doneCh:
			case <-time.After(5 * time.Second):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		a.mu.Lock()
		rec, ok = a.sessions[id]
		if !ok {
			a.mu.Unlock()
			return fmt.Errorf("会话不存在: %s", id)
		}
		if rec.Busy {
			a.mu.Unlock()
			return errors.New("正在中止上一轮执行，请稍后再试")
		}
	}
	if model != nil && model.ID != "" {
		rec.Model = model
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
		Model:     rec.Model,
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
	rec.Busy = true
	rec.BusyStartedAt = now
	nodeID := rec.NodeID
	projectDir := rec.ProjectDir
	useModel := rec.Model
	convID := rec.AGYConversationID
	pendingFork := strings.TrimSpace(rec.PendingForkContext)
	if pendingFork != "" {
		rec.PendingForkContext = ""
	}
	_, hasLiveWorker := a.workers[id]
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
	forceFullRefresh := !hasLiveWorker || prevHeavyTurn || pendingFork != ""
	prevInject := promptInjectState{
		agentKey:    rec.InjectedAgentKey,
		agentTurns:  rec.InjectedAgentTurns,
		skillsKey:   rec.InjectedSkillsKey,
		skillsTurns: rec.InjectedSkillsTurns,
	}
	if err := a.saveLocked(rec); err != nil {
		rec.Busy = false
		rec.BusyStartedAt = 0
		if pendingFork != "" {
			rec.PendingForkContext = pendingFork
		}
		a.mu.Unlock()
		return err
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

	// 立刻向所有已连接设备广播本条用户消息，保证跨端 0ms 同步呈现
	a.publishSSE("session.user.message", map[string]any{
		"sessionID":          id,
		"message":            userMsg,
		"assistantMessageID": assistantMsgID,
		"busyStartedAt":      now,
		"messageCount":       msgCount,
	})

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
	if len(imgItems) > 0 {
		promptBody.WriteString("[用户随本条消息附带了以下临时图片（位于腾讯云本地临时目录，请直接调用 read_file 查看其图像内容，不要尝试从 Mac/Win 节点读取此路径）]:\n")
		for _, img := range imgItems {
			promptBody.WriteString(fmt.Sprintf("- %s: %s\n", img.Name, img.Path))
		}
		promptBody.WriteString("\n")
	}
	if len(fileItems) > 0 {
		promptBody.WriteString("[用户随本条消息附带了以下临时文件（位于腾讯云本地临时目录；文本/HTML/代码/JSON/CSV 等请直接调用云端本机 read_file 读取，Excel/PDF/Word/压缩包等可用云端 python3/openpyxl/zipfile/read_file 解析，不要尝试从 Mac/Win 节点读取此路径；本轮结束后会自动清理）]:\n")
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

	prefix, nextInject := a.buildPromptPrefix(ctx, id, nodeID, projectDir, text, prevInject, forceFullRefresh)
	if nextInject != prevInject {
		a.mu.Lock()
		if cur, ok := a.sessions[id]; ok {
			cur.InjectedAgentKey = nextInject.agentKey
			cur.InjectedAgentTurns = nextInject.agentTurns
			cur.InjectedSkillsKey = nextInject.skillsKey
			cur.InjectedSkillsTurns = nextInject.skillsTurns
			_ = a.saveLocked(cur)
		}
		a.mu.Unlock()
	}
	fullPrompt := prefix + promptBody.String()
	imgPaths := make([]string, 0, len(images))
	for _, img := range images {
		if img.Path != "" {
			imgPaths = append(imgPaths, img.Path)
		}
	}
	go a.runTurn(turnCtx, id, convID, assistantMsgID, doneCh, useModel, fullPrompt, imgPaths)
	return nil
}

func (a *AGYAdapter) startWorker(convID, modelID string) (*agyWorker, error) {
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
			w.lines <- sc.Text()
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

func (a *AGYAdapter) acquireWorker(sessionID, convID, modelID string) (*agyWorker, error) {
	var stale *agyWorker
	var evictOldest *agyWorker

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
	// 常驻热进程最多保留 4 个，淘汰最久未用的空闲进程
	if len(a.workers) >= 4 {
		var oldestID string
		var oldestTime time.Time
		for sid, wk := range a.workers {
			if !wk.busy && (oldestID == "" || wk.lastUsed.Before(oldestTime)) {
				oldestID = sid
				oldestTime = wk.lastUsed
			}
		}
		if oldestID != "" {
			evictOldest = a.workers[oldestID]
			delete(a.workers, oldestID)
		}
	}
	a.mu.Unlock()

	if stale != nil {
		stale.close()
	}
	if evictOldest != nil {
		evictOldest.close()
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

func (a *AGYAdapter) setActiveTurn(sessionID string, msg *HubMessage) {
	a.mu.Lock()
	a.activeTurns[sessionID] = msg
	a.mu.Unlock()
}

func (a *AGYAdapter) runTurn(ctx context.Context, sessionID, convID, assistantMsgID string, doneCh chan struct{}, model *ModelRef, fullPrompt string, tempImagePaths []string) {
	var w *agyWorker
	var turnCompletedCleanly bool

	defer func() {
		if turnCompletedCleanly && len(tempImagePaths) > 0 {
			if a.uploads != nil {
				a.uploads.DeletePaths(tempImagePaths)
			} else {
				for _, p := range tempImagePaths {
					if strings.HasPrefix(filepath.Clean(p), "/tmp/agenthub-uploads/") {
						_ = os.Remove(p)
					}
				}
			}
		}
		a.mu.Lock()
		if cancel, ok := a.cancels[sessionID]; ok {
			cancel()
			delete(a.cancels, sessionID)
		}
		if w != nil {
			w.busy = false
			w.lastUsed = time.Now()
			if !turnCompletedCleanly || !w.isAlive() {
				if a.workers[sessionID] == w {
					delete(a.workers, sessionID)
				}
			}
		}
		delete(a.activeTurns, sessionID)
		if curDone, ok := a.turnDone[sessionID]; ok && curDone == doneCh {
			delete(a.turnDone, sessionID)
		}
		if rec, ok := a.sessions[sessionID]; ok {
			rec.Busy = false
			rec.BusyStartedAt = 0
		}
		a.mu.Unlock()
		if doneCh != nil {
			close(doneCh)
		}
		if w != nil && !turnCompletedCleanly {
			w.close()
		}
	}()

	var startedAt int64
	a.mu.Lock()
	if rec, ok := a.sessions[sessionID]; ok {
		startedAt = rec.BusyStartedAt
	}
	a.mu.Unlock()
	if startedAt == 0 {
		startedAt = time.Now().UnixMilli()
	}
	a.publishSSE("session.execution.started", map[string]any{
		"sessionID":          sessionID,
		"busyStartedAt":      startedAt,
		"assistantMessageID": assistantMsgID,
	})

	modelID := ""
	if model != nil {
		modelID = model.ID
	}

	var err error
	w, err = a.acquireWorker(sessionID, convID, modelID)
	if err != nil {
		a.finishTurnError(sessionID, "", nil, fmt.Sprintf("启动 AGY 失败: %v", err), ctx.Err() != nil)
		return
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
		if a.workers[sessionID] == w {
			delete(a.workers, sessionID)
		}
		a.mu.Unlock()
		w, err = a.acquireWorker(sessionID, convID, modelID)
		if err != nil {
			a.finishTurnError(sessionID, "", nil, fmt.Sprintf("重启 AGY 会话失败: %v", err), ctx.Err() != nil)
			return
		}
		if _, werr2 := w.stdin.Write(inLine); werr2 != nil {
			a.finishTurnError(sessionID, "", nil, fmt.Sprintf("写入 AGY 输入流失败: %v", werr2), ctx.Err() != nil)
			return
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
		a.setActiveTurn(sessionID, &HubMessage{
			ID:        assistantMsgID,
			Role:      "assistant",
			CreatedAt: time.Now().UnixMilli(),
			Model:     model,
			Parts:     cpParts,
		})
	}
	syncActive()

	appendReasoning := func(delta string) {
		if delta == "" {
			return
		}
		// 严格按真实时间线分段：若中间穿插了正文或工具调用，则新开一段 reasoning，绝不回填到旧段落
		if activeReasoningIdx < 0 || activeReasoningIdx != len(parts)-1 {
			parts = append(parts, HubPart{Type: "reasoning", Text: delta})
			activeReasoningIdx = len(parts) - 1
			activeTextIdx = -1
			a.publishSSE("session.reasoning.started", map[string]any{
				"sessionID":          sessionID,
				"assistantMessageID": assistantMsgID,
			})
		} else {
			parts[activeReasoningIdx].Text += delta
		}
		a.publishSSE("session.reasoning.delta", map[string]any{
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
			a.publishSSE("session.text.started", map[string]any{
				"sessionID":          sessionID,
				"assistantMessageID": assistantMsgID,
			})
		} else {
			parts[activeTextIdx].Text += delta
		}
		a.publishSSE("session.text.delta", map[string]any{
			"sessionID":          sessionID,
			"assistantMessageID": assistantMsgID,
			"delta":              delta,
		})
	}

readLoop:
	for {
		select {
		case <-ctx.Done():
			break readLoop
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
				case "agent_response":
					delta, _ := su["text_delta"].(string)
					appendText(delta)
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

						a.publishSSE("session.tool.called", map[string]any{
							"sessionID":          sessionID,
							"assistantMessageID": assistantMsgID,
							"id":                 toolID,
							"input":              tp.Input,
						})
						a.publishSSE("session.tool.progress", map[string]any{
							"sessionID":          sessionID,
							"assistantMessageID": assistantMsgID,
							"id":                 toolID,
							"metadata": map[string]any{
								"toolCalls": []map[string]any{{"tool": toolName}},
							},
						})
					} else if toolInfo != nil && toolInfo["parameters"] != nil {
						parts[idx].Input = toolInfo["parameters"]
					}

					isActive := upperState == "" || upperState == "ACTIVE" || upperState == "RUNNING" || upperState == "PENDING" || upperState == "IN_PROGRESS"
					if !isActive {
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
						if isFailed {
							parts[idx].Status = "error"
							parts[idx].Output = output
							a.publishSSE("session.tool.error", map[string]any{
								"sessionID":          sessionID,
								"assistantMessageID": assistantMsgID,
								"id":                 toolID,
								"content":            []map[string]any{{"type": "text", "text": output}},
							})
						} else {
							parts[idx].Status = "completed"
							parts[idx].Output = output
							a.publishSSE("session.tool.success", map[string]any{
								"sessionID":          sessionID,
								"assistantMessageID": assistantMsgID,
								"id":                 toolID,
								"content":            []map[string]any{{"type": "text", "text": output}},
							})
						}
					}
				}
				syncActive()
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
				a.publishSSE("session.tool.error", map[string]any{
					"sessionID":          sessionID,
					"assistantMessageID": assistantMsgID,
					"id":                 parts[i].ToolID,
					"content":            []map[string]any{{"type": "text", "text": parts[i].Output}},
				})
			} else {
				parts[i].Status = "completed"
				a.publishSSE("session.tool.success", map[string]any{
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
		a.publishSSE("session.text.ended", map[string]any{
			"sessionID":          sessionID,
			"assistantMessageID": assistantMsgID,
			"text":               parts[activeTextIdx].Text,
		})
	}

	if newConvID != "" {
		w.convID = newConvID
	}

	if ctx.Err() != nil {
		a.persistAssistantParts(sessionID, newConvID, assistantMsgID, parts, "已中止生成")
		a.publishSSE("session.execution.interrupted", map[string]any{"sessionID": sessionID})
		return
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
		a.finishTurnError(sessionID, newConvID, parts, errMsg, false)
		return
	}

	turnCompletedCleanly = true
	a.persistAssistantParts(sessionID, newConvID, assistantMsgID, parts, "")
	a.publishSSE("session.execution.succeeded", map[string]any{"sessionID": sessionID})
	// 对话结束后异步刷新一次额度缓存，前端可直接读到最新消耗
	go func() {
		qctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, _ = a.GetQuota(qctx, true)
	}()
}

func (a *AGYAdapter) persistAssistantParts(sessionID, newConvID, assistantMsgID string, parts []HubPart, errorNote string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	rec, ok := a.sessions[sessionID]
	if !ok {
		return
	}
	if newConvID != "" {
		rec.AGYConversationID = newConvID
	}
	now := time.Now().UnixMilli()
	if len(parts) > 0 {
		rec.Messages = append(rec.Messages, HubMessage{
			ID:        assistantMsgID,
			Role:      "assistant",
			CreatedAt: now,
			Model:     rec.Model,
			Parts:     parts,
		})
	}
	if errorNote != "" {
		rec.Messages = append(rec.Messages, HubMessage{
			ID:        newSessionID(),
			Role:      "error",
			CreatedAt: now,
			Text:      errorNote,
		})
	}
	rec.UpdatedAt = now
	rec.Busy = false
	rec.BusyStartedAt = 0
	delete(a.activeTurns, sessionID)
	_ = a.saveLocked(rec)
}

// BusySessions 返回当前所有正在执行中的活跃会话列表，供防打断安全热更新使用
func (a *AGYAdapter) BusySessions() []BusySessionInfo {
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
func (a *AGYAdapter) FlushActiveTurnsOnShutdown() {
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

func (a *AGYAdapter) finishTurnError(sessionID, newConvID string, parts []HubPart, errMsg string, interrupted bool) {
	a.persistAssistantParts(sessionID, newConvID, newSessionID(), parts, errMsg)
	if interrupted {
		a.publishSSE("session.execution.interrupted", map[string]any{"sessionID": sessionID})
	} else {
		a.publishSSE("session.execution.failed", map[string]any{"sessionID": sessionID, "error": errMsg})
	}
}

func (a *AGYAdapter) Interrupt(ctx context.Context, id string) error {
	log.Printf("收到会话中止请求: %s", id)
	a.mu.Lock()
	cancel, ok := a.cancels[id]
	w := a.workers[id]
	delete(a.workers, id)
	a.mu.Unlock()
	if ok {
		cancel()
	}
	if w != nil {
		w.close()
	}
	return nil
}

// runAGYCommandWithRetry 执行轻量查询命令（models / usage），遇到瞬时代理 EOF 或超时被杀时明确重试一次；仍失败则如实返回错误
func (a *AGYAdapter) runAGYCommandWithRetry(ctx context.Context, timeout time.Duration, args ...string) ([]byte, error) {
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

func (a *AGYAdapter) fetchModels(ctx context.Context) ([]HubModel, error) {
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

func (a *AGYAdapter) ListModels(ctx context.Context) ([]HubModel, error) {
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

func (a *AGYAdapter) fetchQuota(ctx context.Context) (*HubQuota, error) {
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
func (a *AGYAdapter) GetQuota(ctx context.Context, forceRefresh bool) (*HubQuota, error) {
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

// SubscribeEvents 订阅当前大脑适配器的实时事件流
func (a *AGYAdapter) SubscribeEvents() (<-chan []byte, func()) {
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

func (a *AGYAdapter) StreamEvents(ctx context.Context, w io.Writer, flusher func()) error {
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
