package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	maxAssistantFileBytes   = 24 * 1024 // 单份 persona.md / memory.md 注入上限（防止误塞大文件撑爆上下文）
	maxAssistantHistorySize = 30
)

// Assistant 表示一个绑定独立人设、长期记忆文件与常驻主对话窗口的专属业务 AI 助理。
type Assistant struct {
	ID         string    `json:"id"`
	Slug       string    `json:"slug"`
	Name       string    `json:"name"`
	Avatar     string    `json:"avatar"`
	Color      string    `json:"color"`
	Role       string    `json:"role"`
	NodeID     string    `json:"nodeId"`
	ProjectDir string    `json:"projectDir"`
	Model      *ModelRef `json:"model,omitempty"`
	SessionID  string    `json:"sessionId,omitempty"`
	HistoryIDs []string  `json:"historyIds,omitempty"`
	SortOrder  int       `json:"sortOrder"`
	CreatedAt  int64     `json:"createdAt"`
	UpdatedAt  int64     `json:"updatedAt"`
}

// AssistantView 用于列表返回，实时融合主对话窗口状态与记忆文件元信息。
type AssistantView struct {
	Assistant
	Busy            bool   `json:"busy"`
	BusyStartedAt   int64  `json:"busyStartedAt,omitempty"`
	LastActiveAt    int64  `json:"lastActiveAt,omitempty"`
	MessageCount    int    `json:"messageCount"`
	SessionExists   bool   `json:"sessionExists"`
	PersonaPath     string `json:"personaPath"`
	MemoryPath      string `json:"memoryPath"`
	MemoryUpdatedAt int64  `json:"memoryUpdatedAt,omitempty"`
	MemorySize      int    `json:"memorySize"`
}

// AssistantHistoryItem 表示该助理历次「换新窗口」沉淀下来的历史对话窗口。
type AssistantHistoryItem struct {
	SessionID    string `json:"sessionId"`
	Title        string `json:"title"`
	MessageCount int    `json:"messageCount"`
	UpdatedAt    int64  `json:"updatedAt"`
	Archived     bool   `json:"archived"`
	Busy         bool   `json:"busy"`
	Exists       bool   `json:"exists"`
}

// AssistantDetail 用于「记忆与设定」弹窗，包含完整人设、记忆正文与历史窗口列表。
type AssistantDetail struct {
	AssistantView
	Persona string                 `json:"persona"`
	Memory  string                 `json:"memory"`
	History []AssistantHistoryItem `json:"history"`
}

// AssistantInput 用于创建或局部更新专属助理配置与人设/记忆文件。
type AssistantInput struct {
	Name       *string   `json:"name,omitempty"`
	Slug       *string   `json:"slug,omitempty"`
	Avatar     *string   `json:"avatar,omitempty"`
	Color      *string   `json:"color,omitempty"`
	Role       *string   `json:"role,omitempty"`
	NodeID     *string   `json:"nodeId,omitempty"`
	ProjectDir *string   `json:"projectDir,omitempty"`
	Model      *ModelRef `json:"model,omitempty"`
	ClearModel bool      `json:"clearModel,omitempty"`
	SortOrder  *int      `json:"sortOrder,omitempty"`
	Persona    *string   `json:"persona,omitempty"`
	Memory     *string   `json:"memory,omitempty"`
}

// AssistantPromptContext 供 CLIHub.buildPromptPrefix 按内容哈希自动注入。
type AssistantPromptContext struct {
	ID            string
	Name          string
	Hash          string
	FullBlock     string
	BriefReminder string
}

type assistantDiskPayload struct {
	Version int          `json:"version"`
	Items   []*Assistant `json:"items"`
}

// assistantSessionHost 是 AssistantManager 与 CLIHub 之间的最小会话接口，方便单测替换。
type assistantSessionHost interface {
	CreateAssistantSession(ctx context.Context, assistantID, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error)
	GetSessionInfo(id string) (HubSession, int, bool)
}

// AssistantManager 负责专属 AI 助理的持久化注册表、Markdown 人设/记忆文件以及主会话生命周期管理。
type AssistantManager struct {
	storePath     string
	assistantsDir string
	brain         AgentAdapter
	host          assistantSessionHost
	pub           EventPublisher

	mu    sync.RWMutex
	items map[string]*Assistant
}

var assistantSlugUnsafeRe = regexp.MustCompile(`[^a-z0-9_-]+`)

// NewAssistantManager 创建并加载专属助理管理器；首次启动且注册表不存在时预置 4 位常用业务助理。
func NewAssistantManager(storePath, assistantsDir string, brain AgentAdapter) (*AssistantManager, error) {
	if strings.TrimSpace(storePath) == "" {
		return nil, errors.New("助理注册表路径不能为空")
	}
	if strings.TrimSpace(assistantsDir) == "" {
		return nil, errors.New("助理工作区目录不能为空")
	}
	if err := os.MkdirAll(filepath.Dir(storePath), 0700); err != nil {
		return nil, fmt.Errorf("创建助理数据目录失败: %w", err)
	}
	if err := os.MkdirAll(assistantsDir, 0700); err != nil {
		return nil, fmt.Errorf("创建助理工作区目录失败: %w", err)
	}
	var host assistantSessionHost
	if h, ok := brain.(assistantSessionHost); ok {
		host = h
	}
	var pub EventPublisher
	if p, ok := brain.(EventPublisher); ok {
		pub = p
	}
	m := &AssistantManager{
		storePath:     filepath.Clean(storePath),
		assistantsDir: filepath.Clean(assistantsDir),
		brain:         brain,
		host:          host,
		pub:           pub,
		items:         make(map[string]*Assistant),
	}
	if err := m.loadOrSeed(); err != nil {
		return nil, err
	}
	return m, nil
}

func newAssistantID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("ast_%d_%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

func normalizeAssistantNode(nodeID string) string {
	switch strings.ToLower(strings.TrimSpace(nodeID)) {
	case "mac", "win", "cloud":
		return strings.ToLower(strings.TrimSpace(nodeID))
	default:
		return "mac"
	}
}

func normalizeAssistantColor(color string) string {
	c := strings.TrimSpace(color)
	if len(c) == 7 && c[0] == '#' {
		valid := true
		for i := 1; i < 7; i++ {
			ch := c[i]
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
				valid = false
				break
			}
		}
		if valid {
			return strings.ToLower(c)
		}
	}
	return "#3b82f6"
}

func sanitizeAssistantSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "-")
	s = assistantSlugUnsafeRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-_")
	}
	return s
}

func (m *AssistantManager) uniqueSlugLocked(preferred string, excludeID string) string {
	base := sanitizeAssistantSlug(preferred)
	if base == "" {
		var b [4]byte
		_, _ = rand.Read(b[:])
		base = "ast-" + hex.EncodeToString(b[:])
	}
	used := make(map[string]struct{}, len(m.items))
	for id, item := range m.items {
		if id == excludeID {
			continue
		}
		used[item.Slug] = struct{}{}
	}
	if _, exists := used[base]; !exists {
		return base
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, exists := used[cand]; !exists {
			return cand
		}
	}
	var b [4]byte
	_, _ = rand.Read(b[:])
	return base + "-" + hex.EncodeToString(b[:])
}

func (m *AssistantManager) personaPath(slug string) string {
	return filepath.Join(m.assistantsDir, slug, "persona.md")
}

func (m *AssistantManager) memoryPath(slug string) string {
	return filepath.Join(m.assistantsDir, slug, "memory.md")
}

func (m *AssistantManager) loadOrSeed() error {
	data, err := os.ReadFile(m.storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m.seedDefaults()
		}
		return fmt.Errorf("读取助理注册表失败: %w", err)
	}
	var payload assistantDiskPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		return fmt.Errorf("解析助理注册表 JSON 失败: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, item := range payload.Items {
		if item == nil || strings.TrimSpace(item.ID) == "" {
			continue
		}
		if strings.TrimSpace(item.Slug) == "" {
			item.Slug = m.uniqueSlugLocked(item.Name, item.ID)
		}
		item.NodeID = normalizeAssistantNode(item.NodeID)
		item.Color = normalizeAssistantColor(item.Color)
		if strings.TrimSpace(item.Avatar) == "" {
			item.Avatar = "🤖"
		}
		m.items[item.ID] = item
		// 仅确保目录存在，不覆盖已有 Markdown 文件
		_ = os.MkdirAll(filepath.Join(m.assistantsDir, item.Slug), 0700)
	}
	return nil
}

type starterAssistantSpec struct {
	ID         string
	Slug       string
	Name       string
	Avatar     string
	Color      string
	Role       string
	NodeID     string
	ProjectDir string
	Persona    string
	Memory     string
}

func starterAssistants() []starterAssistantSpec {
	return []starterAssistantSpec{
		{
			ID:         "ast_tokenhub",
			Slug:       "tokenhub",
			Name:       "TokenHub 运维助理",
			Avatar:     "⚡",
			Color:      "#3b82f6",
			Role:       "网关发布、定价分析、渠道审批与运营排查",
			NodeID:     "mac",
			ProjectDir: "/Users/lijingyuan/project/tokenhub/kt-token-hub",
			Persona: `# TokenHub 运维助理 · 人设与工作规范

## 职责范围
- 负责 KT Token HUB 平台的日常运维、代码改造、前后端蓝绿发布、账单与定价核算、渠道模型配置、审批跟进与异常滥用排查。
- 优先围绕 ` + "`kt-token-hub`" + ` 仓库、生产主机 ` + "`prd5`" + `、TiDB 计费日志及控制台页面开展工作。

## 工作风格
- 先给结论与关键数字，再展开拆解；严禁伪装成功或静默吞掉报错。
- 生产发布严格走蓝绿切换与健康核验流程，改完前端/后端必须实测线上接口与页面生效。
- 定价、渠道停启用、用户额度调整等关键变更完成后，主动把新基线沉淀到长期记忆中。
`,
			Memory: `# TokenHub 长期记忆

## 当前基线
- 仓库路径（Mac）：` + "`/Users/lijingyuan/project/tokenhub/kt-token-hub`" + `
- 定价原则：TokenHub 对内标价默认按刊例价 5 折核算。
- 近期已上线改造：
  - 登录态 30 天滑动自动续期（每 12h 续期一次）与 401 循环跳转防护。
  - 工作台概览「热门模型 · 近 7 天」已改为去除映射后的实际 ` + "`upstream_models`" + ` 汇总。
  - 控制台已隐藏禁用渠道及已废弃的「分组管理」入口（统一默认 ` + "`default`" + `）。

## 待跟进事项
- （后续排查或发版产生的新结论可点击顶部「沉淀记忆」或对话中直接更新此处）
`,
		},
		{
			ID:         "ast_compute",
			Slug:       "compute",
			Name:       "算力与模型助理",
			Avatar:     "🖥️",
			Color:      "#8b5cf6",
			Role:       "海光/GPU 部署、vLLM/SGLang 调优与全量压测",
			NodeID:     "cloud",
			ProjectDir: "/opt/remote-agent-hub/workspace",
			Persona: `# 算力与模型助理 · 人设与工作规范

## 职责范围
- 负责内部算力节点（如海光 DCU / GPU 服务器）的模型下载、Docker 镜像部署、vLLM/SGLang 并行与显存参数调优、性能基准对比和长时压测巡检。

## 工作风格
- 参数调优以实测数据为准（单流延迟、并发吞吐、TTFT、KV Cache 池容量、长上下文稳定性），横向对比给出明确推荐方案。
- 超过 5 分钟的模型拉取、启动预热或全量压测，一律通过 ` + "`link-auto`" + ` 建立持久化后台巡检并汇报，禁止长时间阻塞对话。
`,
			Memory: `# 算力与模型长期记忆

## 常用节点与基线
- AICP7 海光节点：` + "`10.101.80.103`" + `（通常经由 Mac SSH 访问）。
- 近期重点关注模型：GLM-5.3-Flash（重点验证 DP8+EP8 1M 长上下文方案）、MiniMax-M3.1-Flash、Qwen4-35B-A3B、DeepSeek v4.1。

## 调优与压测备忘
- 压测前先做小样本可用性与显存/并发参数摸底，确认最优配置再跑全量压测脚本。
- （后续新服务器地址、最优启动参数与压测结论随时更新至此处）
`,
		},
		{
			ID:         "ast_office",
			Slug:       "office",
			Name:       "日常办公助理",
			Avatar:     "📨",
			Color:      "#10b981",
			Role:       "Teams/Outlook 沟通、飞书管理、审批与待办",
			NodeID:     "mac",
			ProjectDir: "/Users/lijingyuan/project",
			Persona: `# 日常办公助理 · 人设与工作规范

## 职责范围
- 负责 Teams 消息与 Outlook 邮件（` + "`kt-m366`" + `）、飞书企业后台管理、内部审批流程跟进、会议纪要整理及个人待办（` + "`link-todo`" + `）提醒。

## 工作风格
- 信息汇总突出「谁找你、核心诉求、截止时间、建议动作」，避免流水账。
- 涉及对外发消息、发邮件、增减企业席位或正式审批前，如无明确授权先给出草稿或核对席位后再执行。
`,
			Memory: `# 日常办公长期记忆

## 常用组织与工具
- 飞书企业后台：联想开天科技有限公司（` + "`ycn67lekpedc.feishu.cn/admin`" + `）。
- M365 邮件/Teams：通过 Mac 端 ` + "`kt-m366`" + ` 工具只读巡检与查询。
- 待办/通知管理：通过云端 ` + "`link-todo`" + ` 同步至桌面端与手机端。

## 待跟进事项
- 飞书增补包（10 席）当前尚余 4 席（6/10）；徐江平尚未在飞书成员中，待用户确认后可协助邀请分配。
`,
		},
		{
			ID:         "ast_link_dev",
			Slug:       "link-dev",
			Name:       "Link 开发助理",
			Avatar:     "🛠️",
			Color:      "#f59e0b",
			Role:       "Link 远控中枢改造、前后端优化与安全热更新",
			NodeID:     "mac",
			ProjectDir: "/Users/lijingyuan/project/misc/meshpilot",
			Persona: `# Link 开发助理 · 人设与工作规范

## 职责范围
- 负责 Link（` + "`meshpilot`" + `）Go 服务端、Web 桌面/移动端界面、远控通道、自动化与待办/助理系统的迭代研发与发布。

## 硬性约束
- Git 提交信息与代码注释一律使用中文；绝不触碰未提交的本地文件（如 ` + "`macos/MeshPilot.swift`" + `）。
- 服务端更新严格遵守防打断安全热更新流程：交叉编译发布至 ` + "`/opt/remote-agent-hub/bin/agenthub-server.new`" + ` 并核对 SHA-256，由 ` + "`link-safe-reload`" + ` 在空闲时原子替换，严禁直接 ` + "`systemctl restart`" + `。
`,
			Memory: `# Link 开发长期记忆

## 项目结构与部署
- 源码路径（Mac）：` + "`/Users/lijingyuan/project/misc/meshpilot`" + `
- 云端运行位置：` + "`/opt/remote-agent-hub/bin/agenthub-server`" + `（前端静态资源通过 ` + "`embed.FS`" + ` 内嵌）。
- 数据文件：` + "`/opt/remote-agent-hub/hub-{favorites,automations,todos,assistants,continuity}.json`" + `，对话归档 ` + "`/opt/remote-agent-hub/chats/`" + `，助理记忆 ` + "`/opt/remote-agent-hub/workspace/assistants/<slug>/`" + `。

## 近期迭代记录
- 已引入原生「我的助理」模块，支持侧边栏常驻入口、独立 ` + "`persona.md`" + `/` + "`memory.md`" + ` 自动按哈希注入、一键沉淀记忆与换新窗口。
`,
		},
	}
}

func (m *AssistantManager) seedDefaults() error {
	now := time.Now().UnixMilli()
	specs := starterAssistants()
	m.mu.Lock()
	defer m.mu.Unlock()
	for idx, sp := range specs {
		item := &Assistant{
			ID:         sp.ID,
			Slug:       sp.Slug,
			Name:       sp.Name,
			Avatar:     sp.Avatar,
			Color:      normalizeAssistantColor(sp.Color),
			Role:       sp.Role,
			NodeID:     normalizeAssistantNode(sp.NodeID),
			ProjectDir: sp.ProjectDir,
			SortOrder:  idx + 1,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		m.items[item.ID] = item
		if err := ensureFileIfMissing(m.personaPath(item.Slug), sp.Persona); err != nil {
			log.Printf("[assistants] 初始化预置人设文件失败 (%s): %v", item.Slug, err)
		}
		if err := ensureFileIfMissing(m.memoryPath(item.Slug), sp.Memory); err != nil {
			log.Printf("[assistants] 初始化预置记忆文件失败 (%s): %v", item.Slug, err)
		}
	}
	return m.saveLocked()
}

func ensureFileIfMissing(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return writeFileAtomic(path, []byte(content), 0600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (m *AssistantManager) saveLocked() error {
	list := make([]*Assistant, 0, len(m.items))
	for _, item := range m.items {
		cp := cloneAssistant(item)
		list = append(list, cp)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].SortOrder != list[j].SortOrder {
			return list[i].SortOrder < list[j].SortOrder
		}
		return list[i].CreatedAt < list[j].CreatedAt
	})
	raw, err := json.MarshalIndent(assistantDiskPayload{Version: 1, Items: list}, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(m.storePath, raw, 0600)
}

func cloneAssistant(src *Assistant) *Assistant {
	if src == nil {
		return nil
	}
	cp := *src
	if src.Model != nil {
		m := *src.Model
		cp.Model = &m
	}
	if len(src.HistoryIDs) > 0 {
		cp.HistoryIDs = append([]string(nil), src.HistoryIDs...)
	}
	return &cp
}

func (m *AssistantManager) publishChanged(action, id string) {
	if m.pub == nil {
		return
	}
	m.pub.PublishEvent("assistants.changed", map[string]any{
		"action":      action,
		"assistantId": id,
		"ts":          time.Now().UnixMilli(),
	})
}

func (m *AssistantManager) buildViewLocked(item *Assistant) AssistantView {
	cp := *cloneAssistant(item)
	pPath := m.personaPath(item.Slug)
	mPath := m.memoryPath(item.Slug)
	view := AssistantView{
		Assistant:   cp,
		PersonaPath: pPath,
		MemoryPath:  mPath,
	}
	if st, err := os.Stat(mPath); err == nil {
		view.MemoryUpdatedAt = st.ModTime().UnixMilli()
		view.MemorySize = int(st.Size())
	}
	if m.host != nil && strings.TrimSpace(item.SessionID) != "" {
		if hs, count, ok := m.host.GetSessionInfo(item.SessionID); ok {
			view.SessionExists = true
			view.Busy = hs.Busy
			view.BusyStartedAt = hs.BusyStartedAt
			view.LastActiveAt = hs.UpdatedAt
			view.MessageCount = count
		}
	}
	return view
}

// List 返回所有专属助理的排序视图列表。
func (m *AssistantManager) List() []AssistantView {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]AssistantView, 0, len(m.items))
	for _, item := range m.items {
		out = append(out, m.buildViewLocked(item))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SortOrder != out[j].SortOrder {
			return out[i].SortOrder < out[j].SortOrder
		}
		return out[i].CreatedAt < out[j].CreatedAt
	})
	return out
}

// GetDetail 返回单个助理的完整配置、人设、长期记忆正文以及历史窗口列表。
func (m *AssistantManager) GetDetail(id string) (*AssistantDetail, error) {
	m.mu.RLock()
	item, ok := m.items[strings.TrimSpace(id)]
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("未找到专属助理: %s", id)
	}
	view := m.buildViewLocked(item)
	historyIDs := append([]string(nil), item.HistoryIDs...)
	m.mu.RUnlock()

	personaBytes, _ := os.ReadFile(view.PersonaPath)
	memoryBytes, _ := os.ReadFile(view.MemoryPath)
	history := make([]AssistantHistoryItem, 0, len(historyIDs))
	for _, sid := range historyIDs {
		sid = strings.TrimSpace(sid)
		if sid == "" {
			continue
		}
		entry := AssistantHistoryItem{SessionID: sid}
		if m.host != nil {
			if hs, count, exists := m.host.GetSessionInfo(sid); exists {
				entry.Exists = true
				entry.Title = hs.Title
				entry.MessageCount = count
				entry.UpdatedAt = hs.UpdatedAt
				entry.Archived = hs.Archived
				entry.Busy = hs.Busy
			}
		}
		history = append(history, entry)
	}
	return &AssistantDetail{
		AssistantView: view,
		Persona:       string(personaBytes),
		Memory:        string(memoryBytes),
		History:       history,
	}, nil
}

// Create 创建一个新的专属助理并初始化其 persona.md 与 memory.md。
func (m *AssistantManager) Create(in AssistantInput) (*AssistantDetail, error) {
	name := ""
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
	}
	if name == "" {
		return nil, errors.New("助理名称不能为空")
	}
	avatar := "🤖"
	if in.Avatar != nil && strings.TrimSpace(*in.Avatar) != "" {
		avatar = strings.TrimSpace(*in.Avatar)
	}
	color := "#3b82f6"
	if in.Color != nil {
		color = normalizeAssistantColor(*in.Color)
	}
	role := ""
	if in.Role != nil {
		role = strings.TrimSpace(*in.Role)
	}
	nodeID := "mac"
	if in.NodeID != nil {
		nodeID = normalizeAssistantNode(*in.NodeID)
	}
	projectDir := ""
	if in.ProjectDir != nil {
		projectDir = strings.TrimSpace(*in.ProjectDir)
	}
	preferredSlug := name
	if in.Slug != nil && strings.TrimSpace(*in.Slug) != "" {
		preferredSlug = *in.Slug
	}

	now := time.Now().UnixMilli()
	m.mu.Lock()
	maxOrder := 0
	for _, existing := range m.items {
		if existing.SortOrder > maxOrder {
			maxOrder = existing.SortOrder
		}
	}
	sortOrder := maxOrder + 1
	if in.SortOrder != nil {
		sortOrder = *in.SortOrder
	}
	id := newAssistantID()
	slug := m.uniqueSlugLocked(preferredSlug, "")
	item := &Assistant{
		ID:         id,
		Slug:       slug,
		Name:       name,
		Avatar:     avatar,
		Color:      color,
		Role:       role,
		NodeID:     nodeID,
		ProjectDir: projectDir,
		SortOrder:  sortOrder,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if in.Model != nil && strings.TrimSpace(in.Model.ID) != "" {
		cp := *in.Model
		item.Model = &cp
	}

	personaText := fmt.Sprintf("# %s · 人设与工作规范\n\n## 职责范围\n- %s\n\n## 工作风格\n- 先给结论与关键依据，操作后用真实状态核验结果。\n", name, fallbackText(role, "作为专属业务助理，长期跟进该领域事项。"))
	if in.Persona != nil {
		personaText = *in.Persona
	}
	memoryText := fmt.Sprintf("# %s · 长期记忆\n\n## 关键背景与约定\n- （在此记录本业务线的长期配置、决策结论与待跟进事项）\n", name)
	if in.Memory != nil {
		memoryText = *in.Memory
	}

	if err := writeFileAtomic(m.personaPath(slug), []byte(personaText), 0600); err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("写入助理人设文件失败: %w", err)
	}
	if err := writeFileAtomic(m.memoryPath(slug), []byte(memoryText), 0600); err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("写入助理记忆文件失败: %w", err)
	}
	m.items[id] = item
	if err := m.saveLocked(); err != nil {
		delete(m.items, id)
		m.mu.Unlock()
		return nil, fmt.Errorf("保存助理注册表失败: %w", err)
	}
	m.mu.Unlock()

	m.publishChanged("created", id)
	return m.GetDetail(id)
}

// Update 修改专属助理的元信息、默认电脑/目录以及 persona.md / memory.md 内容。
func (m *AssistantManager) Update(ctx context.Context, id string, in AssistantInput) (*AssistantDetail, error) {
	id = strings.TrimSpace(id)
	m.mu.Lock()
	item, ok := m.items[id]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("未找到专属助理: %s", id)
	}
	oldName := item.Name
	oldNode := item.NodeID
	oldDir := item.ProjectDir
	boundSessionID := item.SessionID

	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" {
			m.mu.Unlock()
			return nil, errors.New("助理名称不能为空")
		}
		item.Name = n
	}
	if in.Avatar != nil && strings.TrimSpace(*in.Avatar) != "" {
		item.Avatar = strings.TrimSpace(*in.Avatar)
	}
	if in.Color != nil {
		item.Color = normalizeAssistantColor(*in.Color)
	}
	if in.Role != nil {
		item.Role = strings.TrimSpace(*in.Role)
	}
	if in.NodeID != nil {
		item.NodeID = normalizeAssistantNode(*in.NodeID)
	}
	if in.ProjectDir != nil {
		item.ProjectDir = strings.TrimSpace(*in.ProjectDir)
	}
	if in.ClearModel {
		item.Model = nil
	} else if in.Model != nil {
		if strings.TrimSpace(in.Model.ID) == "" {
			item.Model = nil
		} else {
			cp := *in.Model
			item.Model = &cp
		}
	}
	if in.SortOrder != nil {
		item.SortOrder = *in.SortOrder
	}
	if in.Persona != nil {
		if err := writeFileAtomic(m.personaPath(item.Slug), []byte(*in.Persona), 0600); err != nil {
			m.mu.Unlock()
			return nil, fmt.Errorf("保存助理人设文件失败: %w", err)
		}
	}
	if in.Memory != nil {
		if err := writeFileAtomic(m.memoryPath(item.Slug), []byte(*in.Memory), 0600); err != nil {
			m.mu.Unlock()
			return nil, fmt.Errorf("保存助理记忆文件失败: %w", err)
		}
	}
	item.UpdatedAt = time.Now().UnixMilli()
	newName := item.Name
	newNode := item.NodeID
	newDir := item.ProjectDir
	if err := m.saveLocked(); err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("保存助理注册表失败: %w", err)
	}
	m.mu.Unlock()

	// 若主对话存在，且修改了名称或默认电脑/工作目录，则同步更新主会话属性以便立即生效
	if boundSessionID != "" && m.brain != nil && m.host != nil {
		if hs, _, exists := m.host.GetSessionInfo(boundSessionID); exists {
			var titlePtr, nodePtr, dirPtr *string
			if newName != oldName && hs.Title == oldName {
				titlePtr = &newName
			}
			if newNode != oldNode {
				nodePtr = &newNode
			}
			if newDir != oldDir {
				dirPtr = &newDir
			}
			if titlePtr != nil || nodePtr != nil || dirPtr != nil {
				_ = m.brain.UpdateSession(ctx, boundSessionID, titlePtr, nodePtr, dirPtr, nil)
			}
		}
	}

	m.publishChanged("updated", id)
	return m.GetDetail(id)
}

// Delete 删除助理配置（保留其历史对话记录与磁盘 Markdown 备份，避免误删珍贵记忆）。
func (m *AssistantManager) Delete(id string) error {
	id = strings.TrimSpace(id)
	m.mu.Lock()
	if _, ok := m.items[id]; !ok {
		m.mu.Unlock()
		return fmt.Errorf("未找到专属助理: %s", id)
	}
	delete(m.items, id)
	if err := m.saveLocked(); err != nil {
		m.mu.Unlock()
		return fmt.Errorf("保存助理注册表失败: %w", err)
	}
	m.mu.Unlock()
	m.publishChanged("deleted", id)
	return nil
}

// OpenSession 获取或自动创建该助理绑定的常驻主对话窗口。
func (m *AssistantManager) OpenSession(ctx context.Context, id string) (*HubSession, *AssistantView, error) {
	id = strings.TrimSpace(id)
	m.mu.Lock()
	item, ok := m.items[id]
	if !ok {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("未找到专属助理: %s", id)
	}
	existingSID := strings.TrimSpace(item.SessionID)
	name := item.Name
	nodeID := item.NodeID
	projectDir := item.ProjectDir
	var modelCopy *ModelRef
	if item.Model != nil {
		cp := *item.Model
		modelCopy = &cp
	}
	m.mu.Unlock()

	if existingSID != "" && m.host != nil {
		if hs, _, exists := m.host.GetSessionInfo(existingSID); exists {
			if hs.Archived && m.brain != nil {
				_ = m.brain.SetSessionArchived(ctx, existingSID, false)
				hs.Archived = false
			}
			m.mu.RLock()
			view := m.buildViewLocked(m.items[id])
			m.mu.RUnlock()
			return &hs, &view, nil
		}
	}

	var created *HubSession
	var err error
	if m.host != nil {
		created, err = m.host.CreateAssistantSession(ctx, id, name, nodeID, projectDir, modelCopy)
	} else if m.brain != nil {
		created, err = m.brain.CreateSession(ctx, name, nodeID, projectDir, modelCopy)
	} else {
		return nil, nil, errors.New("当前服务端未挂载会话引擎")
	}
	if err != nil {
		return nil, nil, fmt.Errorf("创建助理主对话失败: %w", err)
	}

	m.mu.Lock()
	item, ok = m.items[id]
	if !ok {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("助理已不存在: %s", id)
	}
	item.SessionID = created.ID
	item.UpdatedAt = time.Now().UnixMilli()
	if err := m.saveLocked(); err != nil {
		m.mu.Unlock()
		return nil, nil, fmt.Errorf("保存助理会话绑定失败: %w", err)
	}
	view := m.buildViewLocked(item)
	m.mu.Unlock()

	m.publishChanged("session-opened", id)
	return created, &view, nil
}

// NewWindow 为该助理开启一个干净的新上下文窗口，并将旧窗口归档记录到历史窗口列表中。
func (m *AssistantManager) NewWindow(ctx context.Context, id string, archiveOld bool) (*HubSession, *AssistantView, bool, error) {
	id = strings.TrimSpace(id)
	m.mu.Lock()
	item, ok := m.items[id]
	if !ok {
		m.mu.Unlock()
		return nil, nil, false, fmt.Errorf("未找到专属助理: %s", id)
	}
	oldSID := strings.TrimSpace(item.SessionID)
	name := item.Name
	nodeID := item.NodeID
	projectDir := item.ProjectDir
	var modelCopy *ModelRef
	if item.Model != nil {
		cp := *item.Model
		modelCopy = &cp
	}
	m.mu.Unlock()

	if oldSID != "" && m.host != nil {
		if hs, msgCount, exists := m.host.GetSessionInfo(oldSID); exists {
			if hs.Busy {
				return nil, nil, false, errors.New("当前助理正在执行任务，请等待本轮结束或中止后再换新窗口")
			}
			// 若当前窗口尚无任何消息，直接复用以避免产生多余空白历史窗口
			if msgCount == 0 {
				m.mu.RLock()
				view := m.buildViewLocked(m.items[id])
				m.mu.RUnlock()
				return &hs, &view, true, nil
			}
			// 为即将退居历史的旧窗口打上时间戳标题并按需归档
			if m.brain != nil {
				stamp := time.Now().Format("01-02 15:04")
				if hs.Title == name || strings.TrimSpace(hs.Title) == "" {
					archivedTitle := fmt.Sprintf("%s · %s", name, stamp)
					_ = m.brain.UpdateSession(ctx, oldSID, &archivedTitle, nil, nil, nil)
				}
				if archiveOld && !hs.Archived {
					_ = m.brain.SetSessionArchived(ctx, oldSID, true)
				}
			}
		}
	}

	var created *HubSession
	var err error
	if m.host != nil {
		created, err = m.host.CreateAssistantSession(ctx, id, name, nodeID, projectDir, modelCopy)
	} else if m.brain != nil {
		created, err = m.brain.CreateSession(ctx, name, nodeID, projectDir, modelCopy)
	} else {
		return nil, nil, false, errors.New("当前服务端未挂载会话引擎")
	}
	if err != nil {
		return nil, nil, false, fmt.Errorf("创建新窗口失败: %w", err)
	}

	m.mu.Lock()
	item, ok = m.items[id]
	if !ok {
		m.mu.Unlock()
		return nil, nil, false, fmt.Errorf("助理已不存在: %s", id)
	}
	if oldSID != "" && oldSID != created.ID {
		filtered := make([]string, 0, len(item.HistoryIDs)+1)
		filtered = append(filtered, oldSID)
		for _, h := range item.HistoryIDs {
			if h != "" && h != oldSID && h != created.ID {
				filtered = append(filtered, h)
			}
		}
		if len(filtered) > maxAssistantHistorySize {
			filtered = filtered[:maxAssistantHistorySize]
		}
		item.HistoryIDs = filtered
	}
	item.SessionID = created.ID
	item.UpdatedAt = time.Now().UnixMilli()
	if err := m.saveLocked(); err != nil {
		m.mu.Unlock()
		return nil, nil, false, fmt.Errorf("保存新窗口绑定失败: %w", err)
	}
	view := m.buildViewLocked(item)
	m.mu.Unlock()

	m.publishChanged("new-window", id)
	return created, &view, false, nil
}

// BuildPromptContext 实时读取磁盘上的 persona.md 与 memory.md 并生成带内容哈希的注入块。
func (m *AssistantManager) BuildPromptContext(assistantID string) (AssistantPromptContext, bool) {
	id := strings.TrimSpace(assistantID)
	if id == "" {
		return AssistantPromptContext{}, false
	}
	m.mu.RLock()
	item, ok := m.items[id]
	if !ok {
		m.mu.RUnlock()
		return AssistantPromptContext{}, false
	}
	name := item.Name
	role := item.Role
	pPath := m.personaPath(item.Slug)
	mPath := m.memoryPath(item.Slug)
	m.mu.RUnlock()

	personaText := readTrimmedCapped(pPath, maxAssistantFileBytes)
	memoryText := readTrimmedCapped(mPath, maxAssistantFileBytes)

	sum := sha256.Sum256([]byte(name + "\x00" + role + "\x00" + personaText + "\x00" + memoryText))
	hash := hex.EncodeToString(sum[:8])

	var b strings.Builder
	b.WriteString(fmt.Sprintf("\n[专属助理身份]: 你当前扮演用户的专属业务助理「%s」", name))
	if role != "" {
		b.WriteString(fmt.Sprintf("（职责：%s）", role))
	}
	b.WriteString("。\n")
	if personaText != "" {
		b.WriteString(fmt.Sprintf("<ASSISTANT_PERSONA path=%q>\n%s\n</ASSISTANT_PERSONA>\n", pPath, personaText))
	}
	if memoryText != "" {
		b.WriteString(fmt.Sprintf("<ASSISTANT_MEMORY path=%q>\n%s\n</ASSISTANT_MEMORY>\n", mPath, memoryText))
	} else {
		b.WriteString(fmt.Sprintf("<ASSISTANT_MEMORY path=%q>(当前为空，待沉淀)</ASSISTANT_MEMORY>\n", mPath))
	}
	b.WriteString(fmt.Sprintf("[记忆维护约定]: 上述专属助理记忆文件位于腾讯云服务器本地路径 %s。当用户要求「沉淀记忆」或本轮产出了值得长期保留的新结论、核心配置、决策或待跟进项时，请直接使用云端本机文件工具（read_file/edit_file/write_file，不要去 Mac/Win 节点找该路径）将精炼要点更新进该文件，保持结构清晰、条目简洁。\n", mPath))

	brief := fmt.Sprintf("[专属助理身份]: 继续以「%s」身份与上文已注入的人设/长期记忆作答（记忆文件位于腾讯云本机 %s，有重要新结论或被要求沉淀记忆时直接更新该文件）。\n", name, mPath)

	return AssistantPromptContext{
		ID:            id,
		Name:          name,
		Hash:          hash,
		FullBlock:     b.String(),
		BriefReminder: brief,
	}, true
}

func readTrimmedCapped(path string, maxBytes int) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	truncated := false
	if len(data) > maxBytes {
		data = data[:maxBytes]
		truncated = true
	}
	text := strings.TrimSpace(string(data))
	if truncated {
		text += "\n\n[...内容超过长度上限，已截断]"
	}
	return text
}

func fallbackText(s, def string) string {
	if strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s)
	}
	return def
}

// RegisterRoutes 在主路由上注册专属 AI 助理的 REST API。
func (m *AssistantManager) RegisterRoutes(mux *http.ServeMux, auth *AuthManager, archive *ChatArchive) {
	mux.HandleFunc("GET /hub/api/assistants", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"assistants": m.List(),
		})
	}))

	mux.HandleFunc("POST /hub/api/assistants", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var in AssistantInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		detail, err := m.Create(in)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "assistant": detail})
	}))

	mux.HandleFunc("GET /hub/api/assistants/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		detail, err := m.GetDetail(id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"assistant": detail})
	}))

	mux.HandleFunc("PATCH /hub/api/assistants/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var in AssistantInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		detail, err := m.Update(r.Context(), id, in)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "未找到") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "assistant": detail})
	}))

	mux.HandleFunc("DELETE /hub/api/assistants/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := m.Delete(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	mux.HandleFunc("POST /hub/api/assistants/{id}/open", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		sess, view, err := m.OpenSession(r.Context(), id)
		if err != nil {
			status := http.StatusBadGateway
			if strings.Contains(err.Error(), "未找到") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		if archive != nil && m.brain != nil && sess != nil {
			go func(sid string) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = archive.SyncSession(ctx, m.brain, sid)
			}(sess.ID)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"session":   sess,
			"assistant": view,
		})
	}))

	mux.HandleFunc("POST /hub/api/assistants/{id}/new-window", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var req struct {
			ArchiveOld *bool `json:"archiveOld"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		archiveOld := true
		if req.ArchiveOld != nil {
			archiveOld = *req.ArchiveOld
		}
		sess, view, reused, err := m.NewWindow(r.Context(), id, archiveOld)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "未找到") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		if archive != nil && m.brain != nil && sess != nil {
			go func(sid string) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = archive.SyncSession(ctx, m.brain, sid)
			}(sess.ID)
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"reused":    reused,
			"session":   sess,
			"assistant": view,
		})
	}))
}
