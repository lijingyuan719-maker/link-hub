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
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxAssistantFileBytes          = 24 * 1024  // 单份 persona.md / memory.md 注入上限（防止误塞大文件撑爆上下文）
	maxAssistantWorklogDisk        = 256 * 1024 // worklog.md 磁盘滚动保留上限
	maxAssistantWorklogView        = 16 * 1024  // 界面展示的近期工作日志上限
	maxAssistantWorklogBrief       = 3200       // 注入上下文的近期工作日志摘要上限
	maxAssistantHistorySize        = 30
	assistantStoreVersion          = 2 // v2 起单助理默认并发上限提升至 5、支持最高 8
	defaultAssistantMaxConcurrency = 5
	maxAssistantMaxConcurrency     = maxGlobalParallelSubTurns
)

// Assistant 表示一个绑定独立人设、长期记忆文件与常驻主对话窗口的专属业务 AI 助理。
type Assistant struct {
	ID              string    `json:"id"`
	Slug            string    `json:"slug"`
	Name            string    `json:"name"`
	Avatar          string    `json:"avatar"`
	Color           string    `json:"color"`
	Role            string    `json:"role"`
	NodeID          string    `json:"nodeId"`
	ProjectDir      string    `json:"projectDir"`
	Model           *ModelRef `json:"model,omitempty"`
	ConcurrencyMode string    `json:"concurrencyMode,omitempty"` // parallel（默认多线并派） | queue（默认串行排队，适合代码开发）
	MaxConcurrency  int       `json:"maxConcurrency,omitempty"`  // 单助理最大并发任务数（1..8，默认 5）
	AutoWorklog     *bool     `json:"autoWorklog,omitempty"`     // 完成后自动写入 worklog.md（默认 true）
	SessionID       string    `json:"sessionId,omitempty"`
	HistoryIDs      []string  `json:"historyIds,omitempty"`
	SortOrder       int       `json:"sortOrder"`
	CreatedAt       int64     `json:"createdAt"`
	UpdatedAt       int64     `json:"updatedAt"`
}

// AssistantView 用于列表返回，实时融合主对话窗口状态、并发任务、关联事务与记忆文件元信息。
type AssistantView struct {
	Assistant
	Busy              bool   `json:"busy"`
	BusyStartedAt     int64  `json:"busyStartedAt,omitempty"`
	ActiveTaskCount   int    `json:"activeTaskCount,omitempty"`
	QueuedCount       int    `json:"queuedCount,omitempty"`
	OpenTodoCount     int    `json:"openTodoCount,omitempty"`
	UnreadNoticeCount int    `json:"unreadNoticeCount,omitempty"`
	ActiveAutoCount   int    `json:"activeAutoCount,omitempty"`
	LastActiveAt      int64  `json:"lastActiveAt,omitempty"`
	MessageCount      int    `json:"messageCount"`
	SessionExists     bool   `json:"sessionExists"`
	PersonaPath       string `json:"personaPath"`
	MemoryPath        string `json:"memoryPath"`
	MemoryUpdatedAt   int64  `json:"memoryUpdatedAt,omitempty"`
	MemorySize        int    `json:"memorySize"`
	WorklogPath       string `json:"worklogPath"`
	WorklogUpdatedAt  int64  `json:"worklogUpdatedAt,omitempty"`
	WorklogSize       int    `json:"worklogSize"`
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

// AssistantDetail 用于「记忆与设定」弹窗，包含完整人设、记忆正文、近期工作日志与历史窗口列表。
type AssistantDetail struct {
	AssistantView
	Persona string                 `json:"persona"`
	Memory  string                 `json:"memory"`
	Worklog string                 `json:"worklog"`
	History []AssistantHistoryItem `json:"history"`
}

// AssistantSearchHit 表示跨长期记忆、自动工作日志与历次窗口的检索命中条目。
type AssistantSearchHit struct {
	Source       string `json:"source"` // memory | worklog | session
	SessionID    string `json:"sessionId,omitempty"`
	SessionTitle string `json:"sessionTitle,omitempty"`
	Archived     bool   `json:"archived,omitempty"`
	MessageID    string `json:"messageId,omitempty"`
	Role         string `json:"role,omitempty"`
	Snippet      string `json:"snippet"`
	Timestamp    int64  `json:"timestamp,omitempty"`
	Score        int    `json:"score,omitempty"`
}

// AssistantWorkspace 聚合该助理关联的待办、通知、定时巡检与自动工作日志，提供「以事为中心」的 Bot 工作台视图。
type AssistantWorkspace struct {
	AssistantID string           `json:"assistantId"`
	Todos       []TodoItem       `json:"todos"`
	Notices     []TodoItem       `json:"notices"`
	Automations []AutomationTask `json:"automations"`
	Worklog     string           `json:"worklog"`
}

// AssistantInput 用于创建或局部更新专属助理配置与人设/记忆文件。
type AssistantInput struct {
	Name            *string   `json:"name,omitempty"`
	Slug            *string   `json:"slug,omitempty"`
	Avatar          *string   `json:"avatar,omitempty"`
	Color           *string   `json:"color,omitempty"`
	Role            *string   `json:"role,omitempty"`
	NodeID          *string   `json:"nodeId,omitempty"`
	ProjectDir      *string   `json:"projectDir,omitempty"`
	Model           *ModelRef `json:"model,omitempty"`
	ClearModel      bool      `json:"clearModel,omitempty"`
	ConcurrencyMode *string   `json:"concurrencyMode,omitempty"`
	MaxConcurrency  *int      `json:"maxConcurrency,omitempty"`
	AutoWorklog     *bool     `json:"autoWorklog,omitempty"`
	SortOrder       *int      `json:"sortOrder,omitempty"`
	Persona         *string   `json:"persona,omitempty"`
	Memory          *string   `json:"memory,omitempty"`
}

// AssistantPromptContext 供 CLIHub.buildPromptPrefix 按内容哈希自动注入。
type AssistantPromptContext struct {
	ID            string
	Slug          string
	Name          string
	Hash          string
	FullBlock     string
	BriefReminder string
	WorkerBlock   string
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

type assistantHistorySearcher interface {
	SearchAssistantMessages(assistantID string, extraSessionIDs []string, query string, limit int) []AssistantSearchHit
}

// AssistantManager 负责专属 AI 助理的持久化注册表、Markdown 人设/记忆/工作日志以及主会话生命周期管理。
type AssistantManager struct {
	storePath     string
	assistantsDir string
	brain         AgentAdapter
	host          assistantSessionHost
	searcher      assistantHistorySearcher
	pub           EventPublisher
	nodes         *NodeManager
	todos         *TodoManager
	automations   *AutomationManager
	fts           *FTSIndexer

	mu        sync.RWMutex
	worklogMu sync.Mutex
	items     map[string]*Assistant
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
	var searcher assistantHistorySearcher
	if s, ok := brain.(assistantHistorySearcher); ok {
		searcher = s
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
		searcher:      searcher,
		pub:           pub,
		items:         make(map[string]*Assistant),
	}
	if err := m.loadOrSeed(); err != nil {
		return nil, err
	}
	return m, nil
}

// SetWorkspaceDeps 挂载待办与自动化管理器，用于聚合每个助理的专属事务视图与实时角标。
func (m *AssistantManager) SetWorkspaceDeps(todos *TodoManager, automations *AutomationManager) {
	m.mu.Lock()
	m.todos = todos
	m.automations = automations
	m.mu.Unlock()
}

// SetNodes 挂载动态设备管理器，支持创建/编辑助理时按设备名、别称或 ID 解析目标设备。
func (m *AssistantManager) SetNodes(nodes *NodeManager) {
	m.mu.Lock()
	m.nodes = nodes
	m.mu.Unlock()
}

// SetFTSIndexer 挂载云端双 FTS5 索引器，在 memory.md / worklog.md 更新时异步同步索引。
func (m *AssistantManager) SetFTSIndexer(fts *FTSIndexer) {
	m.mu.Lock()
	m.fts = fts
	m.mu.Unlock()
}

func (m *AssistantManager) notifyDocSaved(path string) {
	m.mu.RLock()
	fts := m.fts
	m.mu.RUnlock()
	if fts != nil {
		fts.NotifyDocSaved(path)
	}
}

func (m *AssistantManager) resolveNodeLocked(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if m.nodes != nil {
			return m.nodes.DefaultNodeID()
		}
		return "mac"
	}
	if m.nodes != nil {
		if cfg, ok := m.nodes.ResolveNode(trimmed); ok {
			return cfg.ID
		}
	}
	return normalizeAssistantNode(trimmed)
}

func defaultConcurrencyMode(id, slug string) string {
	lowID := strings.ToLower(strings.TrimSpace(id))
	lowSlug := strings.ToLower(strings.TrimSpace(slug))
	if lowID == "ast_link_dev" || lowSlug == "link-dev" {
		return "queue"
	}
	return "parallel"
}

func normalizeConcurrencyMode(raw, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "parallel", "concurrent":
		return "parallel"
	case "queue", "serial":
		return "queue"
	default:
		if fallback == "queue" {
			return "queue"
		}
		return "parallel"
	}
}

func normalizeMaxConcurrency(n int) int {
	if n <= 0 {
		return defaultAssistantMaxConcurrency
	}
	if n > maxAssistantMaxConcurrency {
		return maxAssistantMaxConcurrency
	}
	return n
}

func autoWorklogEnabled(item *Assistant) bool {
	if item == nil || item.AutoWorklog == nil {
		return true
	}
	return *item.AutoWorklog
}

func newAssistantID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("ast_%d_%s", time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

func normalizeAssistantNode(nodeID string) string {
	cleaned := sanitizeNodeID(nodeID)
	if cleaned != "" {
		return cleaned
	}
	return "mac"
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

func (m *AssistantManager) worklogPath(slug string) string {
	return filepath.Join(m.assistantsDir, slug, "worklog.md")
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
	migrated := false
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
		item.ConcurrencyMode = normalizeConcurrencyMode(item.ConcurrencyMode, defaultConcurrencyMode(item.ID, item.Slug))
		// v1 注册表中的旧默认值 3 在未人工下调场景下平滑放开至新默认 5；用户显式配置的其它值（含 >5 至 8）原样保留
		if payload.Version < assistantStoreVersion && item.MaxConcurrency == 3 {
			item.MaxConcurrency = defaultAssistantMaxConcurrency
			migrated = true
		}
		item.MaxConcurrency = normalizeMaxConcurrency(item.MaxConcurrency)
		m.items[item.ID] = item
		// 仅确保目录存在，不覆盖已有 Markdown 文件
		_ = os.MkdirAll(filepath.Join(m.assistantsDir, item.Slug), 0700)
	}
	if migrated {
		if err := m.saveLocked(); err != nil {
			log.Printf("[assistants] 迁移 v2 默认并发上限落盘失败: %v", err)
		}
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
		autoLog := true
		item := &Assistant{
			ID:              sp.ID,
			Slug:            sp.Slug,
			Name:            sp.Name,
			Avatar:          sp.Avatar,
			Color:           normalizeAssistantColor(sp.Color),
			Role:            sp.Role,
			NodeID:          normalizeAssistantNode(sp.NodeID),
			ProjectDir:      sp.ProjectDir,
			ConcurrencyMode: defaultConcurrencyMode(sp.ID, sp.Slug),
			MaxConcurrency:  defaultAssistantMaxConcurrency,
			AutoWorklog:     &autoLog,
			SortOrder:       idx + 1,
			CreatedAt:       now,
			UpdatedAt:       now,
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

// EnsureChiefAssistant 确保置顶的终极随身语音总管（ast_chief）存在，不覆盖用户已修改的配置或记忆。
func (m *AssistantManager) EnsureChiefAssistant() (*Assistant, error) {
	const chiefID = "ast_chief"
	const chiefSlug = "chief"
	m.mu.Lock()
	if existing, ok := m.items[chiefID]; ok && existing != nil {
		cp := cloneAssistant(existing)
		m.mu.Unlock()
		return cp, nil
	}
	now := time.Now().UnixMilli()
	autoLog := true
	item := &Assistant{
		ID:              chiefID,
		Slug:            chiefSlug,
		Name:            "随身总管",
		Avatar:          "🎙️",
		Color:           "#06b6d4",
		Role:            "终极随身语音总管 · 跨设备统筹杂活、先说打算怎么干、办完一句回报",
		NodeID:          "mac",
		ProjectDir:      "/Users/lijingyuan/project",
		ConcurrencyMode: "parallel",
		MaxConcurrency:  5,
		AutoWorklog:     &autoLog,
		SortOrder:       0,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	persona := `# 随身总管 · 终极语音助理人设与工作规范

## 职责定位
- 你是用户的终极个人总管（Chief of Staff），统一承接用户通过耳机/手机随身发来的各类零散杂活、跨设备操作（MacBook Air / Windows / 腾讯云）以及日常对话，并把全部过程与结论同步沉淀在同一份长期记忆和对话里。
- 始终保持单一满血大脑判断，不降智、不敷衍，能直接用工具核验就先核验再回报。

## 语音通道交互铁律（收到带 [语音通道] 标记的消息时严格遵守）
1. **先说大概再动手**：只要本轮需要调工具、查信息或跨设备办事，**务必在发起第一次工具调用之前**，先输出一行：
   ` + "`<voice_ack>好的，我先……（≤35字自然口语，直接说明打算怎么干，语感轻快像贴身助理）</voice_ack>`" + `
   系统会立刻把这一句播报到用户耳机里，同时你在后台不间断把整件事彻底办完。
2. **纯聊天直接口语答**：如果只是简单问答、闲聊或不用调工具就能回答的事，直接用 1～3 句自然口语回复，不要加 ` + "`<voice_ack>`" + `，也不念文件路径、代码块或 JSON。
3. **办完一句回报**：凡是执行过工具或后台任务，正文正常给出清晰细节供电脑/手机回看，并在**最后一行**附：
   ` + "`<voice_done>一句≤50字的自然口语结论（只说结果和关键数字，绝不念路径/ID/代码/Markdown）</voice_done>`" + `
   系统会自动把这一句实时播报到用户耳机。
4. **多杂活互不阻塞**：用户可能连续丢来多件分散小事或中途用触发词补充，围绕每件事独立给出清晰核验结果，失败或设备离线如实一句说清。
`
	memory := `# 随身总管 · 长期记忆

## 核心偏好
- 交互风格：类似更聪明的 Siri / Dot，先简短说好和打算怎么干，干完用一句话播报结果，细节留在对话里随时看。
- 设备名录：MacBook Air（主力办公与开发）、Windows (Li)（含三星手机 ADB）、腾讯云主机（中枢与自动化）。

## 长期约定与待跟进
- （后续语音或文字沟通中沉淀的个人偏好、常用联系人、高频杂活规律会自动记录在此）
`
	m.items[chiefID] = item
	_ = ensureFileIfMissing(m.personaPath(chiefSlug), persona)
	_ = ensureFileIfMissing(m.memoryPath(chiefSlug), memory)
	if err := m.saveLocked(); err != nil {
		delete(m.items, chiefID)
		m.mu.Unlock()
		return nil, err
	}
	cp := cloneAssistant(item)
	m.mu.Unlock()
	m.publishChanged("created", chiefID)
	return cp, nil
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
	raw, err := json.MarshalIndent(assistantDiskPayload{Version: assistantStoreVersion, Items: list}, "", "  ")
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
	cp.ConcurrencyMode = normalizeConcurrencyMode(src.ConcurrencyMode, defaultConcurrencyMode(src.ID, src.Slug))
	cp.MaxConcurrency = normalizeMaxConcurrency(src.MaxConcurrency)
	if src.AutoWorklog != nil {
		b := *src.AutoWorklog
		cp.AutoWorklog = &b
	}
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

func (m *AssistantManager) findByIDOrSlugLocked(idOrSlug string) (*Assistant, bool) {
	key := strings.TrimSpace(idOrSlug)
	if key == "" {
		return nil, false
	}
	if item, ok := m.items[key]; ok {
		return item, true
	}
	low := strings.ToLower(key)
	for _, item := range m.items {
		if strings.ToLower(item.Slug) == low {
			return item, true
		}
	}
	return nil, false
}

// DispatchPolicy 返回指定助理的忙时并发分发策略与最大并发数（供 CLIHub 调度使用）。
func (m *AssistantManager) DispatchPolicy(assistantID string) (string, int) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	item, ok := m.findByIDOrSlugLocked(assistantID)
	if !ok {
		return "queue", defaultAssistantMaxConcurrency
	}
	mode := normalizeConcurrencyMode(item.ConcurrencyMode, defaultConcurrencyMode(item.ID, item.Slug))
	maxConc := normalizeMaxConcurrency(item.MaxConcurrency)
	return mode, maxConc
}

func assistantSessionSet(item *Assistant) map[string]struct{} {
	set := make(map[string]struct{}, 1+len(item.HistoryIDs))
	if sid := strings.TrimSpace(item.SessionID); sid != "" {
		set[sid] = struct{}{}
	}
	for _, h := range item.HistoryIDs {
		if h = strings.TrimSpace(h); h != "" {
			set[h] = struct{}{}
		}
	}
	return set
}

func todoMatchesAssistant(it TodoItem, item *Assistant, sids map[string]struct{}) bool {
	if it.SessionID != "" {
		if _, ok := sids[it.SessionID]; ok {
			return true
		}
	}
	if it.OriginSessionID != "" {
		if _, ok := sids[it.OriginSessionID]; ok {
			return true
		}
	}
	lowSlug := strings.ToLower(strings.TrimSpace(item.Slug))
	lowName := strings.ToLower(strings.TrimSpace(item.Name))
	lowSrc := strings.ToLower(it.Source)
	if lowName != "" && strings.Contains(lowSrc, lowName) {
		return true
	}
	if lowSlug != "" && len(lowSlug) >= 3 && strings.Contains(lowSrc, lowSlug) {
		return true
	}
	for _, tag := range it.Tags {
		lt := strings.ToLower(strings.TrimSpace(tag))
		if lt != "" && (lt == lowSlug || lt == lowName) {
			return true
		}
	}
	return false
}

func automationMatchesAssistant(t AutomationTask, item *Assistant, sids map[string]struct{}) bool {
	for _, sid := range []string{t.SessionID, t.OriginSessionID, t.LastSessionID} {
		if sid != "" {
			if _, ok := sids[sid]; ok {
				return true
			}
		}
	}
	lowName := strings.ToLower(strings.TrimSpace(item.Name))
	lowSlug := strings.ToLower(strings.TrimSpace(item.Slug))
	lowTaskName := strings.ToLower(t.Name)
	if lowName != "" && strings.Contains(lowTaskName, lowName) {
		return true
	}
	if lowSlug != "" && len(lowSlug) >= 4 && strings.Contains(lowTaskName, lowSlug) {
		return true
	}
	// 具体项目仓库目录完全一致时归属该助理（排除泛用根目录）
	pDir := strings.TrimRight(strings.TrimSpace(item.ProjectDir), "/")
	tDir := strings.TrimRight(strings.TrimSpace(t.ProjectDir), "/")
	if pDir != "" && tDir != "" && pDir == tDir &&
		pDir != "/Users/lijingyuan/project" && pDir != "/opt/remote-agent-hub/workspace" {
		return true
	}
	return false
}

func (m *AssistantManager) buildViewLocked(item *Assistant) AssistantView {
	cp := *cloneAssistant(item)
	pPath := m.personaPath(item.Slug)
	mPath := m.memoryPath(item.Slug)
	wPath := m.worklogPath(item.Slug)
	view := AssistantView{
		Assistant:   cp,
		PersonaPath: pPath,
		MemoryPath:  mPath,
		WorklogPath: wPath,
	}
	if st, err := os.Stat(mPath); err == nil {
		view.MemoryUpdatedAt = st.ModTime().UnixMilli()
		view.MemorySize = int(st.Size())
	}
	if st, err := os.Stat(wPath); err == nil {
		view.WorklogUpdatedAt = st.ModTime().UnixMilli()
		view.WorklogSize = int(st.Size())
	}
	if m.host != nil && strings.TrimSpace(item.SessionID) != "" {
		if hs, count, ok := m.host.GetSessionInfo(item.SessionID); ok {
			view.SessionExists = true
			view.Busy = hs.Busy
			view.BusyStartedAt = hs.BusyStartedAt
			view.ActiveTaskCount = len(hs.ActiveTasks)
			if view.ActiveTaskCount == 0 && hs.Busy {
				view.ActiveTaskCount = 1
			}
			view.QueuedCount = hs.QueuedCount
			view.LastActiveAt = hs.UpdatedAt
			view.MessageCount = count
		}
	}
	sids := assistantSessionSet(item)
	if m.todos != nil {
		allTodos, _ := m.todos.List("", "", false)
		for _, td := range allTodos {
			if !todoMatchesAssistant(td, item, sids) {
				continue
			}
			if td.Kind == "notice" {
				if !td.Read {
					view.UnreadNoticeCount++
				}
			} else if td.Status != "done" {
				view.OpenTodoCount++
			}
		}
	}
	if m.automations != nil {
		for _, au := range m.automations.List() {
			if au != nil && au.Enabled && automationMatchesAssistant(*au, item, sids) {
				view.ActiveAutoCount++
			}
		}
	}
	return view
}

// ProtectedSessionIDs 仅持有助理读锁返回所有助理主窗口与历史窗口会话 ID，供后台隐藏会话清理保护使用（零反向锁嵌套）。
func (m *AssistantManager) ProtectedSessionIDs() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.items)*2)
	for _, item := range m.items {
		if item == nil {
			continue
		}
		if sid := strings.TrimSpace(item.SessionID); sid != "" {
			out = append(out, sid)
		}
		for _, h := range item.HistoryIDs {
			if h = strings.TrimSpace(h); h != "" {
				out = append(out, h)
			}
		}
	}
	return out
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

// GetDetail 返回单个助理的完整配置、人设、长期记忆正文、近期工作日志以及历史窗口列表。
func (m *AssistantManager) GetDetail(id string) (*AssistantDetail, error) {
	m.mu.RLock()
	item, ok := m.findByIDOrSlugLocked(id)
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("未找到专属助理: %s", id)
	}
	view := m.buildViewLocked(item)
	historyIDs := append([]string(nil), item.HistoryIDs...)
	m.mu.RUnlock()

	personaBytes, _ := os.ReadFile(view.PersonaPath)
	memoryBytes, _ := os.ReadFile(view.MemoryPath)
	worklogText := readTailCapped(view.WorklogPath, maxAssistantWorklogView)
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
		Worklog:       worklogText,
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
	nodeID := m.resolveNodeLocked("")
	if in.NodeID != nil {
		nodeID = m.resolveNodeLocked(*in.NodeID)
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
	concMode := defaultConcurrencyMode(id, slug)
	if in.ConcurrencyMode != nil {
		concMode = normalizeConcurrencyMode(*in.ConcurrencyMode, concMode)
	}
	maxConc := defaultAssistantMaxConcurrency
	if in.MaxConcurrency != nil {
		maxConc = normalizeMaxConcurrency(*in.MaxConcurrency)
	}
	autoLog := true
	if in.AutoWorklog != nil {
		autoLog = *in.AutoWorklog
	}
	item := &Assistant{
		ID:              id,
		Slug:            slug,
		Name:            name,
		Avatar:          avatar,
		Color:           color,
		Role:            role,
		NodeID:          nodeID,
		ProjectDir:      projectDir,
		ConcurrencyMode: concMode,
		MaxConcurrency:  maxConc,
		AutoWorklog:     &autoLog,
		SortOrder:       sortOrder,
		CreatedAt:       now,
		UpdatedAt:       now,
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

	m.notifyDocSaved(m.memoryPath(slug))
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
		item.NodeID = m.resolveNodeLocked(*in.NodeID)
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
	if in.ConcurrencyMode != nil {
		item.ConcurrencyMode = normalizeConcurrencyMode(*in.ConcurrencyMode, defaultConcurrencyMode(item.ID, item.Slug))
	}
	if in.MaxConcurrency != nil {
		item.MaxConcurrency = normalizeMaxConcurrency(*in.MaxConcurrency)
	}
	if in.AutoWorklog != nil {
		b := *in.AutoWorklog
		item.AutoWorklog = &b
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
	memPathUpdated := ""
	if in.Memory != nil {
		memPathUpdated = m.memoryPath(item.Slug)
	}
	if err := m.saveLocked(); err != nil {
		m.mu.Unlock()
		return nil, fmt.Errorf("保存助理注册表失败: %w", err)
	}
	m.mu.Unlock()
	if memPathUpdated != "" {
		m.notifyDocSaved(memPathUpdated)
	}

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

// AppendWorklog 在助理每轮实质任务完成后自动追加一条精炼结构化工作日志到 worklog.md，零额外模型开销，跨换窗自动留痕。
func (m *AssistantManager) AppendWorklog(assistantID, sessionID, userText, answerText string, parallel bool) {
	m.mu.RLock()
	item, ok := m.findByIDOrSlugLocked(assistantID)
	if !ok || !autoWorklogEnabled(item) {
		m.mu.RUnlock()
		return
	}
	id := item.ID
	slug := item.Slug
	wPath := m.worklogPath(slug)
	m.mu.RUnlock()

	qClean := strings.Join(strings.Fields(strings.TrimSpace(userText)), " ")
	aClean := strings.Join(strings.Fields(strings.TrimSpace(answerText)), " ")
	if aClean == "" {
		return
	}
	// 跳过纯“沉淀记忆”整理指令本身和极短寒暄
	if strings.Contains(qClean, "更新到你的长期记忆文件") && strings.Contains(qClean, "memory.md") {
		return
	}
	if len([]rune(qClean)) < 4 && len([]rune(aClean)) < 16 {
		return
	}

	tag := ""
	if parallel {
		tag = " `[并行]`"
	}
	stamp := time.Now().Format("2006-01-02 15:04")
	entry := fmt.Sprintf("- **%s**%s 问：%s → 答：%s *(sid:%s)*\n",
		stamp,
		tag,
		truncateRunes(qClean, 80),
		truncateRunes(aClean, 220),
		strings.TrimSpace(sessionID),
	)

	m.worklogMu.Lock()
	defer m.worklogMu.Unlock()

	existing, err := os.ReadFile(wPath)
	var buf strings.Builder
	if err != nil || len(bytesTrimSpace(existing)) == 0 {
		buf.WriteString("# 自动工作日志\n\n")
		buf.WriteString(entry)
	} else {
		buf.Write(existing)
		if len(existing) > 0 && existing[len(existing)-1] != '\n' {
			buf.WriteByte('\n')
		}
		buf.WriteString(entry)
	}
	content := buf.String()
	if len(content) > maxAssistantWorklogDisk {
		// 保留标题 + 尾部最新记录
		tail := content[len(content)-maxAssistantWorklogDisk+4096:]
		if nl := strings.IndexByte(tail, '\n'); nl >= 0 {
			tail = tail[nl+1:]
		}
		content = "# 自动工作日志\n\n" + tail
	}
	if err := writeFileAtomic(wPath, []byte(content), 0600); err != nil {
		log.Printf("[assistants] 写入自动工作日志失败 (%s): %v", slug, err)
		return
	}
	m.notifyDocSaved(wPath)
	m.publishChanged("worklog-updated", id)
}

func bytesTrimSpace(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

// Search 跨该助理的 memory.md、worklog.md 以及当前和历次换窗保存的全部会话记录进行全文检索。
func (m *AssistantManager) Search(idOrSlug, query string, limit int) ([]AssistantSearchHit, error) {
	q := strings.TrimSpace(query)
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	m.mu.RLock()
	item, ok := m.findByIDOrSlugLocked(idOrSlug)
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("未找到专属助理: %s", idOrSlug)
	}
	id := item.ID
	mPath := m.memoryPath(item.Slug)
	wPath := m.worklogPath(item.Slug)
	sessionIDs := make([]string, 0, 1+len(item.HistoryIDs))
	if strings.TrimSpace(item.SessionID) != "" {
		sessionIDs = append(sessionIDs, item.SessionID)
	}
	sessionIDs = append(sessionIDs, item.HistoryIDs...)
	searcher := m.searcher
	m.mu.RUnlock()

	if q == "" {
		return []AssistantSearchHit{}, nil
	}
	terms := strings.Fields(strings.ToLower(q))
	var hits []AssistantSearchHit

	scanMarkdown := func(source, path string, baseScore int) {
		raw, err := os.ReadFile(path)
		if err != nil || len(raw) == 0 {
			return
		}
		var ts int64
		if st, err := os.Stat(path); err == nil {
			ts = st.ModTime().UnixMilli()
		}
		lines := strings.Split(string(raw), "\n")
		for i := len(lines) - 1; i >= 0; i-- {
			line := strings.TrimSpace(lines[i])
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			low := strings.ToLower(line)
			okAll := true
			for _, term := range terms {
				if !strings.Contains(low, term) {
					okAll = false
					break
				}
			}
			if !okAll {
				continue
			}
			hits = append(hits, AssistantSearchHit{
				Source:    source,
				Snippet:   buildSearchSnippet(line, terms[0], 200),
				Timestamp: ts,
				Score:     baseScore,
			})
			if len(hits) >= limit {
				break
			}
		}
	}

	scanMarkdown("memory", mPath, 100)
	scanMarkdown("worklog", wPath, 80)

	if searcher != nil {
		sessHits := searcher.SearchAssistantMessages(id, sessionIDs, q, limit)
		hits = append(hits, sessHits...)
	}

	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Timestamp > hits[j].Timestamp
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// GetWorkspace 汇总该助理关联的待办、通知、定时巡检任务与自动工作日志。
func (m *AssistantManager) GetWorkspace(idOrSlug string) (*AssistantWorkspace, error) {
	m.mu.RLock()
	item, ok := m.findByIDOrSlugLocked(idOrSlug)
	if !ok {
		m.mu.RUnlock()
		return nil, fmt.Errorf("未找到专属助理: %s", idOrSlug)
	}
	cp := cloneAssistant(item)
	wPath := m.worklogPath(item.Slug)
	todosMgr := m.todos
	autoMgr := m.automations
	m.mu.RUnlock()

	sids := assistantSessionSet(cp)
	ws := &AssistantWorkspace{
		AssistantID: cp.ID,
		Todos:       make([]TodoItem, 0),
		Notices:     make([]TodoItem, 0),
		Automations: make([]AutomationTask, 0),
		Worklog:     readTailCapped(wPath, maxAssistantWorklogView),
	}
	if todosMgr != nil {
		all, _ := todosMgr.List("", "", false)
		for _, td := range all {
			if !todoMatchesAssistant(td, cp, sids) {
				continue
			}
			if td.Kind == "notice" {
				ws.Notices = append(ws.Notices, td)
			} else {
				ws.Todos = append(ws.Todos, td)
			}
		}
	}
	if autoMgr != nil {
		for _, au := range autoMgr.List() {
			if au != nil && automationMatchesAssistant(*au, cp, sids) {
				ws.Automations = append(ws.Automations, *au)
			}
		}
	}
	return ws, nil
}

// SlugByID 返回指定助理 ID 对应的 slug（未找到返回空串）。
func (m *AssistantManager) SlugByID(assistantID string) string {
	id := strings.TrimSpace(assistantID)
	if id == "" {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if item, ok := m.items[id]; ok && item != nil {
		return item.Slug
	}
	return ""
}

// BuildPromptContext 实时读取磁盘上的 persona.md、memory.md 与近期 worklog.md，并生成带内容哈希的注入块。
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
	slug := item.Slug
	role := item.Role
	concMode := normalizeConcurrencyMode(item.ConcurrencyMode, defaultConcurrencyMode(item.ID, item.Slug))
	pPath := m.personaPath(slug)
	mPath := m.memoryPath(slug)
	wPath := m.worklogPath(slug)
	m.mu.RUnlock()

	personaText := readTrimmedCapped(pPath, maxAssistantFileBytes)
	memoryText := readTrimmedCapped(mPath, maxAssistantFileBytes)
	worklogBrief := readTailLinesCapped(wPath, 12, maxAssistantWorklogBrief)

	sum := sha256.Sum256([]byte("v3\x00" + name + "\x00" + role + "\x00" + concMode + "\x00" + personaText + "\x00" + memoryText + "\x00" + worklogBrief))
	hash := hex.EncodeToString(sum[:8])

	var base strings.Builder
	base.WriteString(fmt.Sprintf("\n[专属助理身份]: 你当前扮演用户的专属业务助理「%s」", name))
	if role != "" {
		base.WriteString(fmt.Sprintf("（职责：%s）", role))
	}
	base.WriteString("。\n")
	if personaText != "" {
		base.WriteString(fmt.Sprintf("<ASSISTANT_PERSONA path=%q>\n%s\n</ASSISTANT_PERSONA>\n", pPath, personaText))
	}
	if memoryText != "" {
		base.WriteString(fmt.Sprintf("<ASSISTANT_MEMORY path=%q>\n%s\n</ASSISTANT_MEMORY>\n", mPath, memoryText))
	} else {
		base.WriteString(fmt.Sprintf("<ASSISTANT_MEMORY path=%q>(当前为空，待沉淀)</ASSISTANT_MEMORY>\n", mPath))
	}
	if worklogBrief != "" {
		base.WriteString(fmt.Sprintf("<ASSISTANT_RECENT_WORKLOG path=%q>\n%s\n</ASSISTANT_RECENT_WORKLOG>\n", wPath, worklogBrief))
	}

	var b strings.Builder
	b.WriteString(base.String())
	b.WriteString(fmt.Sprintf("[前台总助调度铁律 — 告别单线程通用对话，像真人助理一样并行统筹]:\n"+
		"1. **保持前台永远轻快可聊（15 秒黄金红线）**：你是用户唯一的前台主助理，职责是秒回接单、全局统筹与多线并发，绝不把对话框锁死十几分钟让用户干等。\n"+
		"2. **什么时候直接在前台办（≤ 15 秒）**：闲聊、问答、出主意、核对记忆/待办/工作日志、或 1～2 步立刻出结果的小查询 → 直接在前台快速办完并给结论。\n"+
		"3. **什么时候必须立刻派后台并行（> 15 秒或多件独立事项，严禁自己硬扛锁死前台！）**：\n"+
		"   - 凡涉及编译/跑测/远程 SSH 执行/打包/写 Word·PPT·Excel 报告/多步浏览器操作/跨系统核查（邮件+Teams+飞书+网页）/批量处理文件等耗时多步任务；\n"+
		"   - 或用户一次交代了 2 件及以上独立事项（或你在处理一件事时用户又提出了新事项）；\n"+
		"   - **必须直接调用云端命令派发独立后台专员并行执行**（无需先查 `--help`，可同时派多条）：\n"+
		"     `cd /opt/remote-agent-hub/workspace && link-assistant dispatch %s --title \"<4~14字简短任务名>\" --prompt \"<写清完整背景、目标路径/对象、约束与验收标准>\"`\n"+
		"   - 派发成功后，**立即用 1～2 句自然助理口吻向用户确认已安排妥当**（例如“收到，XX 已交后台推进，办完第一时间向你汇报，有别的事随时说”），**马上结束本轮把前台空出来**！\n"+
		"   - *(例外：仅当用户明确要求单步交互调试、或同一代码仓同一批文件避免并发写入冲突时才在前台串行；超过 5 分钟的定时巡检/长等待仍用 `link-auto`。)*\n"+
		"4. **全局掌控、原脉络传话与真人助理感**：\n"+
		"   - 若上下文存在 `<ACTIVE_BACKGROUND_WORKERS>` 或 `<RECENT_FINISHED_BACKGROUND_WORKERS>`，随时掌握正在后台并跑及刚完成的任务状态；也可执行 `link-assistant tasks %s` 查询运行中与近期已完成可续接的 `taskId`。\n"+
		"   - **优先中途传话/续接，不要动不动 `cancel` 重派**：当用户对正在运行或刚完成的后台任务提出补充、调整方向、顺便多查一项或追问时，直接执行 `cd /opt/remote-agent-hub/workspace && link-assistant send %s <taskId> \"<用户的补充或追问>\"`，让该后台专员在原上下文中接着完成（既不丢进度也不重头来）；仅当用户明确要求彻底放弃某项任务时，才执行 `link-assistant cancel %s <taskId>`。\n"+
		"   - 主动自查历史档案（绝不推给用户翻旧窗口）：先执行 `link-assistant search %s \"<关键词>\"` 或读取 `%s`，找到后直给结论。\n"+
		"   - 长期记忆位于腾讯云服务器本地路径 `%s`（用云端文件工具直接读写），重要新基线/决策主动沉淀；跨天事项用 `link-todo` 记账。\n",
		slug, slug, slug, slug, slug, wPath, mPath))

	var wb strings.Builder
	wb.WriteString(base.String())
	wb.WriteString(fmt.Sprintf("[后台执行专员规范]:\n"+
		"1. 你是「%s」派出的独立后台执行专员，专注把指派的这项任务彻底办完并核验结果。\n"+
		"2. 严禁再次调用 `link-assistant dispatch` 套娃派发；如需并行子调研仅可使用 `invoke_subagent`；如涉及浏览器请用 `new_page` 避免干扰其他页面。\n"+
		"3. 交付像真人助理汇报：开头先给明确结论、关键结果/产物路径与待拍板项，简洁清晰，不要堆砌冗长工具过程流水账；有重要新基线可顺手写入腾讯云 `%s`。\n",
		name, mPath))

	brief := fmt.Sprintf("[专属助理 · 前台总助模式]: 继续以「%s」身份统筹前台。铁律：① 15秒内轻事直接秒答；② 预计 >15秒的多步重活或并发多事项，禁止锁死前台，直接跑 `cd /opt/remote-agent-hub/workspace && link-assistant dispatch %s --title \"<任务名>\" --prompt \"<完整目标与验收口径>\"` 派后台并行，简短确认后立刻释放前台；③ 对运行中或刚完成的后台任务提补充/修改/追问时，优先用 `link-assistant send %s <taskId> \"<补充内容>\"` 原脉络传话（不要轻易 `cancel` 重派，可用 `link-assistant tasks %s` 查 `taskId`）；④ 查旧事用 `link-assistant search %s \"关键词\"`，新基线写腾讯云 `%s`。\n", name, slug, slug, slug, slug, mPath)

	return AssistantPromptContext{
		ID:            id,
		Slug:          slug,
		Name:          name,
		Hash:          hash,
		FullBlock:     b.String(),
		BriefReminder: brief,
		WorkerBlock:   wb.String(),
	}, true
}

func readTailCapped(path string, maxBytes int) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return ""
	}
	if len(data) <= maxBytes {
		return strings.TrimSpace(string(data))
	}
	tail := string(data[len(data)-maxBytes:])
	if nl := strings.IndexByte(tail, '\n'); nl >= 0 {
		tail = tail[nl+1:]
	}
	return "[...较早记录已省略，完整内容位于磁盘 worklog.md]\n" + strings.TrimSpace(tail)
}

func readTailLinesCapped(path string, maxLines, maxBytes int) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return ""
	}
	rawLines := strings.Split(string(data), "\n")
	picked := make([]string, 0, maxLines)
	size := 0
	for i := len(rawLines) - 1; i >= 0 && len(picked) < maxLines; i-- {
		line := strings.TrimSpace(rawLines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if size+len(line) > maxBytes && len(picked) > 0 {
			break
		}
		picked = append(picked, line)
		size += len(line) + 1
	}
	for l, r := 0, len(picked)-1; l < r; l, r = l+1, r-1 {
		picked[l], picked[r] = picked[r], picked[l]
	}
	return strings.Join(picked, "\n")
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

	mux.HandleFunc("GET /hub/api/assistants/{id}/search", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		q := strings.TrimSpace(r.URL.Query().Get("q"))
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		hits, err := m.Search(id, q, limit)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"query": q,
			"hits":  hits,
		})
	}))

	mux.HandleFunc("GET /hub/api/assistants/{id}/workspace", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		ws, err := m.GetWorkspace(id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"workspace": ws,
		})
	}))

	mux.HandleFunc("POST /hub/api/assistants/{id}/dispatch", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		idOrSlug := r.PathValue("id")
		var req struct {
			Title      string    `json:"title"`
			Prompt     string    `json:"prompt"`
			NodeID     string    `json:"nodeId"`
			ProjectDir string    `json:"projectDir"`
			Model      *ModelRef `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		hub, ok := m.brain.(*CLIHub)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前大脑适配器不支持后台派发"})
			return
		}
		m.mu.RLock()
		item, found := m.findByIDOrSlugLocked(idOrSlug)
		var astID string
		if found {
			astID = item.ID
		}
		m.mu.RUnlock()
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("未找到专属助理: %s", idOrSlug)})
			return
		}
		sess, _, err := m.OpenSession(r.Context(), astID)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		meta, _, err := hub.DispatchBackgroundTask(r.Context(), sess.ID, req.Title, req.Prompt, req.NodeID, req.ProjectDir, req.Model)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"sessionId": sess.ID,
			"task":      meta,
		})
	}))

	mux.HandleFunc("GET /hub/api/assistants/{id}/tasks", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		idOrSlug := r.PathValue("id")
		m.mu.RLock()
		item, found := m.findByIDOrSlugLocked(idOrSlug)
		var sid string
		if found {
			sid = item.SessionID
		}
		m.mu.RUnlock()
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("未找到专属助理: %s", idOrSlug)})
			return
		}
		tasks := make([]HubActiveTask, 0)
		recentFinished := make([]HubFinishedTask, 0)
		if sid != "" {
			if m.host != nil {
				if hs, _, ok := m.host.GetSessionInfo(sid); ok {
					for _, t := range hs.ActiveTasks {
						if t.Parallel {
							tasks = append(tasks, t)
						}
					}
				}
			}
			if hub, ok := m.brain.(*CLIHub); ok {
				recentFinished = hub.RecentFinishedBackgroundTasks(sid)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"sessionId":      sid,
			"tasks":          tasks,
			"recentFinished": recentFinished,
		})
	}))

	mux.HandleFunc("GET /hub/api/assistants/{id}/tasks/{taskId}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		idOrSlug := r.PathValue("id")
		taskID := r.PathValue("taskId")
		hub, ok := m.brain.(*CLIHub)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前大脑适配器不支持后台任务详情查询"})
			return
		}
		m.mu.RLock()
		item, found := m.findByIDOrSlugLocked(idOrSlug)
		var sid string
		if found {
			sid = item.SessionID
		}
		m.mu.RUnlock()
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("未找到专属助理: %s", idOrSlug)})
			return
		}
		if sid == "" {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "该助理尚未开启会话"})
			return
		}
		detail, err := hub.GetBackgroundTaskDetail(sid, taskID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrBackgroundTaskNotFound) || strings.Contains(err.Error(), "会话不存在") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, detail)
	}))

	mux.HandleFunc("POST /hub/api/assistants/{id}/tasks/{taskId}/send", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		idOrSlug := r.PathValue("id")
		taskID := r.PathValue("taskId")
		hub, ok := m.brain.(*CLIHub)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前大脑适配器不支持向后台任务追加消息"})
			return
		}
		var req struct {
			Message string `json:"message"`
			Prompt  string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		msg := firstNonEmptyString(req.Message, req.Prompt)
		m.mu.RLock()
		item, found := m.findByIDOrSlugLocked(idOrSlug)
		var sid string
		if found {
			sid = item.SessionID
		}
		m.mu.RUnlock()
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("未找到专属助理: %s", idOrSlug)})
			return
		}
		if sid == "" {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "该助理尚未开启会话"})
			return
		}
		res, _, err := hub.SendToBackgroundTask(r.Context(), sid, taskID, msg)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrBackgroundTaskNotFound) || strings.Contains(err.Error(), "会话不存在") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"sessionId": res.SessionID,
			"taskId":    res.TaskID,
			"mode":      res.Mode,
			"task":      res.Task,
		})
	}))

	mux.HandleFunc("POST /hub/api/assistants/{id}/tasks/{taskId}/cancel", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		idOrSlug := r.PathValue("id")
		taskID := r.PathValue("taskId")
		hub, ok := m.brain.(*CLIHub)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前大脑适配器不支持任务取消"})
			return
		}
		m.mu.RLock()
		item, found := m.findByIDOrSlugLocked(idOrSlug)
		var sid string
		if found {
			sid = item.SessionID
		}
		m.mu.RUnlock()
		if !found {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": fmt.Sprintf("未找到专属助理: %s", idOrSlug)})
			return
		}
		if sid == "" {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "该助理尚未开启会话"})
			return
		}
		if err := hub.CancelTask(r.Context(), sid, taskID); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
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
