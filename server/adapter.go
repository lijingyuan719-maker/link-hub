package main

import (
	"context"
	"io"
)

// HubSession 表示前端展示的统一会话，CLI 的原生线程与这一层的 ID 分开维护。
type HubSession struct {
	ID              string            `json:"id"`
	Title           string            `json:"title"`
	CreatedAt       int64             `json:"createdAt"`
	UpdatedAt       int64             `json:"updatedAt"`
	Busy            bool              `json:"busy"`
	BusyStartedAt   int64             `json:"busyStartedAt,omitempty"`
	Archived        bool              `json:"archived,omitempty"`
	ArchivedAt      int64             `json:"archivedAt,omitempty"`
	Hidden          bool              `json:"hidden,omitempty"`          // 后台/自动化内部子会话，默认不在用户左侧会话栏展示
	OriginSessionID string            `json:"originSessionId,omitempty"` // 后台/自动化子会话对应的派发主会话 ID（任务删后仍可回溯）
	AssistantID     string            `json:"assistantId,omitempty"`     // 专属助理 ID（绑定某位常驻 AI 助理的人设与记忆）
	ForkedFrom      string            `json:"forkedFrom,omitempty"`
	Outcome         string            `json:"outcome,omitempty"`
	ResultID        string            `json:"resultId,omitempty"`
	ResultAt        int64             `json:"resultAt,omitempty"`
	UnreadResult    bool              `json:"unreadResult,omitempty"`
	OpenedAt        int64             `json:"openedAt,omitempty"`
	OpenedFrom      string            `json:"openedFrom,omitempty"`
	NodeID          string            `json:"nodeId"`
	ProjectDir      string            `json:"projectDir"`
	HomeNodeID      string            `json:"homeNodeId,omitempty"`     // 左侧目录树固定归属机器（切换工作机器时保持不变）
	HomeProjectDir  string            `json:"homeProjectDir,omitempty"` // 左侧目录树固定归属项目目录（切换工作目录时保持不变）
	Model           *ModelRef         `json:"model,omitempty"`
	ActiveTasks     []HubActiveTask   `json:"activeTasks,omitempty"` // 当前正在执行中的主线与并行子任务列表
	QueuedCount     int               `json:"queuedCount,omitempty"` // 当前排队待执行的指令条数
	QueuedItems     []HubQueuedPrompt `json:"queuedItems,omitempty"` // 排队中的指令摘要列表
	Metadata        map[string]any    `json:"metadata,omitempty"`
}

// HubLiveState 表示当前运行轮次真实的等待/执行态势（用于前端区分后台子代理、长耗时工具、定时等待与思考中）
type HubLiveState struct {
	Kind           string `json:"kind,omitempty"`           // thinking | tool | subagent | schedule | workflow
	Title          string `json:"title,omitempty"`          // 状态短标签：Thinking / Working / 后台任务 / 定时等待 / 后台工作流
	Detail         string `json:"detail,omitempty"`         // 状态主文案（前端结合时间戳拼接实时耗时或活跃秒数）
	SubagentCount  int    `json:"subagentCount,omitempty"`  // 当前活跃子代理数量
	SubagentRole   string `json:"subagentRole,omitempty"`   // 单个活跃子代理的角色名
	SubagentSteps  int    `json:"subagentSteps,omitempty"`  // 单个活跃子代理累计步数
	StepStartedAt  int64  `json:"stepStartedAt,omitempty"`  // 当前阻塞步骤/等待起始时间戳（毫秒）
	LastActivityAt int64  `json:"lastActivityAt,omitempty"` // 最近一次真实进展时间戳（毫秒，含子代理 transcript mtime）
}

// HubActiveTask 表示会话中当前正在运行的主线任务或后台派发子任务
type HubActiveTask struct {
	TaskID             string        `json:"taskId"`
	AssistantMessageID string        `json:"assistantMessageId"`
	ReplyToID          string        `json:"replyToId,omitempty"`
	Label              string        `json:"label,omitempty"`
	CurrentStep        string        `json:"currentStep,omitempty"`
	LiveState          *HubLiveState `json:"liveState,omitempty"`
	StartedAt          int64         `json:"startedAt"`
	Parallel           bool          `json:"parallel,omitempty"`
}

// HubFinishedTask 表示近期已完成的后台派发子任务摘要（纯轻量元数据，无常驻进程，支持按 taskId 原脉络续接）
type HubFinishedTask struct {
	TaskID     string `json:"taskId"`
	Label      string `json:"label,omitempty"`
	Status     string `json:"status"` // succeeded | failed | interrupted
	StartedAt  int64  `json:"startedAt,omitempty"`
	FinishedAt int64  `json:"finishedAt"`
	NodeID     string `json:"nodeId,omitempty"`
	ProjectDir string `json:"projectDir,omitempty"`
	Summary    string `json:"summary,omitempty"`
	HasThread  bool   `json:"hasThread,omitempty"`
}

// HubBackgroundTaskSteer 表示运行中或续接期间向后台任务追加的一条补充/调整指令
type HubBackgroundTaskSteer struct {
	Message    string `json:"message"`
	EnqueuedAt int64  `json:"enqueuedAt"`
	Applied    bool   `json:"applied,omitempty"`
}

// HubBackgroundTaskDetail 表示后台任务的实时或已完成详情快照（供前端抽屉轮询查看执行轨迹、阶段输出与续接状态）
type HubBackgroundTaskDetail struct {
	SessionID          string                   `json:"sessionId"`
	TaskID             string                   `json:"taskId"`
	AssistantMessageID string                   `json:"assistantMessageId,omitempty"`
	Label              string                   `json:"label,omitempty"`
	Status             string                   `json:"status"` // running | completed | failed | canceled
	StartedAt          int64                    `json:"startedAt,omitempty"`
	FinishedAt         int64                    `json:"finishedAt,omitempty"`
	ElapsedMs          int64                    `json:"elapsedMs"`
	NodeID             string                   `json:"nodeId,omitempty"`
	ProjectDir         string                   `json:"projectDir,omitempty"`
	CurrentStep        string                   `json:"currentStep,omitempty"`
	LiveState          *HubLiveState            `json:"liveState,omitempty"`
	Prompt             string                   `json:"prompt,omitempty"`
	Steers             []HubBackgroundTaskSteer `json:"steers"`
	Parts              []HubPart                `json:"parts"`
	Summary            string                   `json:"summary,omitempty"`
	Error              string                   `json:"error,omitempty"`
	CanFollowUp        bool                     `json:"canFollowUp,omitempty"`
	CanCancel          bool                     `json:"canCancel,omitempty"`
	UpdatedAt          int64                    `json:"updatedAt"`
}

// HubQueuedPrompt 表示会话忙时排队等待顺序执行的待发指令摘要
type HubQueuedPrompt struct {
	QueueID       string `json:"queueId"`
	UserMessageID string `json:"userMessageId,omitempty"`
	Text          string `json:"text"`
	Preview       string `json:"preview,omitempty"`
	EnqueuedAt    int64  `json:"enqueuedAt"`
	ImageCount    int    `json:"imageCount,omitempty"`
}

// ModelRef 表示模型标识
type ModelRef struct {
	ProviderID string `json:"providerID"`
	ID         string `json:"id"`
}

// HubPart 表示消息内部片段（文本、思考过程、工具调用）
type HubPart struct {
	Type          string   `json:"type"` // text | reasoning | tool
	Text          string   `json:"text,omitempty"`
	ToolID        string   `json:"toolId,omitempty"`
	ToolName      string   `json:"toolName,omitempty"`
	Status        string   `json:"status,omitempty"`
	Input         any      `json:"input,omitempty"`
	Output        string   `json:"output,omitempty"`
	DetailOmitted bool     `json:"detailOmitted,omitempty"`
	SubTools      []string `json:"subTools,omitempty"`
}

// HubMessage 表示统一消息条目
type HubMessage struct {
	ID           string    `json:"id"`
	Role         string    `json:"role"` // user | assistant | error
	CreatedAt    int64     `json:"createdAt"`
	Model        *ModelRef `json:"model,omitempty"`
	Text         string    `json:"text,omitempty"`
	Parts        []HubPart `json:"parts,omitempty"`
	ReplyToID    string    `json:"replyToId,omitempty"`    // 指向所回复的用户消息 ID（并发乱序回复溯源）
	ReplyPreview string    `json:"replyPreview,omitempty"` // 所回复用户消息的精简摘要
	TaskID       string    `json:"taskId,omitempty"`       // 并行子任务 ID（主线对话为空）
	TaskLabel    string    `json:"taskLabel,omitempty"`    // 并行子任务简短标签
}

// HubModel 表示可供用户选择的模型
type HubModel struct {
	ProviderID    string `json:"providerID"`
	ID            string `json:"id"`
	Name          string `json:"name"`
	Free          bool   `json:"free"`
	Effort        string `json:"effort,omitempty"`
	DefaultEffort bool   `json:"defaultEffort,omitempty"`
}

// AgentAdapter 定义云端大脑适配器接口；未来更换 Codex / Antigravity 时仅替换此接口实现
type AgentAdapter interface {
	Name() string
	ListSessions(ctx context.Context) ([]HubSession, error)
	CreateSession(ctx context.Context, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error)
	GetSession(ctx context.Context, id string) (*HubSession, error)
	UpdateSession(ctx context.Context, id string, title *string, nodeID, projectDir *string, model *ModelRef) error
	SetSessionArchived(ctx context.Context, id string, archived bool) error
	DeleteSession(ctx context.Context, id string) error
	GetMessages(ctx context.Context, id string) ([]HubMessage, error)
	SendPrompt(ctx context.Context, id, text string, model *ModelRef) error
	Interrupt(ctx context.Context, id string) error
	ListModels(ctx context.Context) ([]HubModel, error)
	StreamEvents(ctx context.Context, w io.Writer, flusher func()) error
}

// SessionOrganizer 为大脑适配器提供可选的智能命名与会话分叉能力
type SessionOrganizer interface {
	AutoTitleSession(ctx context.Context, id string) (string, error)
	ForkSession(ctx context.Context, srcID, upToMessageID string) (*HubSession, error)
}

// HubQuotaBucket 表示单个额度窗口（5 小时或每周）
type HubQuotaBucket struct {
	ID                string  `json:"id"`
	Name              string  `json:"name"`
	Window            string  `json:"window"` // 5h | weekly
	RemainingFraction float64 `json:"remainingFraction"`
	RemainingPercent  int     `json:"remainingPercent"`
	ResetTime         string  `json:"resetTime,omitempty"`
	Description       string  `json:"description,omitempty"`
}

// HubQuotaGroup 表示一组共享额度的模型
type HubQuotaGroup struct {
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Buckets     []HubQuotaBucket `json:"buckets"`
}

// HubQuota 表示账户额度快照
type HubQuota struct {
	Supported   bool            `json:"supported"`
	Description string          `json:"description,omitempty"`
	Groups      []HubQuotaGroup `json:"groups"`
	UpdatedAt   int64           `json:"updatedAt"`
}

// PromptImage 表示随消息临时上传的图片或文件引用（仅保存在云端 /tmp，执行完毕即删）
type PromptImage struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Kind string `json:"kind,omitempty"` // image | file（空值默认视为 image）
}

// QuotaProvider 可选接口：支持实时额度查询的大脑适配器可实现
type QuotaProvider interface {
	GetQuota(ctx context.Context, forceRefresh bool) (*HubQuota, error)
}

// ImagePromptAdapter 可选接口：支持附带临时图片路径执行提问
type ImagePromptAdapter interface {
	SendPromptWithImages(ctx context.Context, id, text string, images []PromptImage, model *ModelRef) error
}

// EventBroker 可选接口：支持 WebSocket/SSE 多路实时事件订阅
type EventBroker interface {
	SubscribeEvents() (<-chan []byte, func())
}

// EventPublisher 可选接口：允许服务端模块向在线客户端广播实时事件
type EventPublisher interface {
	PublishEvent(evType string, data map[string]any)
}

// BusySessionInfo 表示当前正在执行中的活跃会话摘要（用于防打断安全热更新检查）
type BusySessionInfo struct {
	ID            string `json:"id"`
	Title         string `json:"title,omitempty"`
	NodeID        string `json:"nodeId,omitempty"`
	BusyStartedAt int64  `json:"busyStartedAt,omitempty"`
}

// BusyStatusProvider 可选接口：支持实时查询正在运行中的活跃会话
type BusyStatusProvider interface {
	BusySessions() []BusySessionInfo
}

// HiddenSessionAdapter 可选接口：支持创建或切换不展示在左侧对话栏的后台内部会话
type HiddenSessionAdapter interface {
	CreateHiddenSession(ctx context.Context, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error)
	SetSessionHidden(ctx context.Context, id string, hidden bool) error
}

// OriginSessionAdapter 可选接口：将后台子会话持久化关联到派发它的主会话 ID
type OriginSessionAdapter interface {
	SetSessionOrigin(ctx context.Context, id, originSessionID string) error
}
