package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// TodoItem 表示个人待办事项（kind="todo"）或重要通知提醒（kind="notice"）
type TodoItem struct {
	SnoozeUntil     int64    `json:"snoozeUntil,omitempty"`
	RemindedAt      int64    `json:"remindedAt,omitempty"`
	ID              string   `json:"id"`
	Kind            string   `json:"kind"`                      // todo | notice
	Title           string   `json:"title"`                     // 事项标题或通知主题
	Detail          string   `json:"detail,omitempty"`          // 详细说明、背景或处理要点
	Priority        string   `json:"priority"`                  // todo: urgent|high|normal; notice: urgent|warn|info
	Status          string   `json:"status"`                    // open | in_progress | done
	Read            bool     `json:"read"`                      // 通知是否已读（todo 默认 true）
	DueAt           string   `json:"dueAt,omitempty"`           // 可选截止时间描述
	Tags            []string `json:"tags,omitempty"`            // 标签列表
	Source          string   `json:"source,omitempty"`          // 来源：手动添加 / AI 对话 / 自动化任务名
	SessionID       string   `json:"sessionId,omitempty"`       // 关联执行/产出会话 ID（便于前端一键跳转回原对话继续）
	OriginSessionID string   `json:"originSessionId,omitempty"` // 派发该自动化任务的父会话 ID（便于跳回派发上下文）
	Note            string   `json:"note,omitempty"`            // 处理进展或结单备注
	MailStatus      string   `json:"mailStatus,omitempty"`      // 邮件同步状态：pending | sent | failed
	MailError       string   `json:"mailError,omitempty"`       // 邮件发送失败时的真实错误信息
	MailSentAt      int64    `json:"mailSentAt,omitempty"`      // 邮件发送成功时间戳
	CreatedAt       int64    `json:"createdAt"`
	UpdatedAt       int64    `json:"updatedAt"`
	CompletedAt     int64    `json:"completedAt,omitempty"`
}

// TodoInput 用于创建或局部更新待办/通知
type TodoInput struct {
	SnoozeUntil     *int64   `json:"snoozeUntil,omitempty"`
	Kind            *string  `json:"kind,omitempty"`
	Title           *string  `json:"title,omitempty"`
	Detail          *string  `json:"detail,omitempty"`
	Priority        *string  `json:"priority,omitempty"`
	Status          *string  `json:"status,omitempty"`
	Read            *bool    `json:"read,omitempty"`
	DueAt           *string  `json:"dueAt,omitempty"`
	Tags            []string `json:"tags,omitempty"`
	HasTags         bool     `json:"-"`
	Source          *string  `json:"source,omitempty"`
	SessionID       *string  `json:"sessionId,omitempty"`
	OriginSessionID *string  `json:"originSessionId,omitempty"`
	Note            *string  `json:"note,omitempty"`
}

// TodoSummary 汇总当前待办与未读通知数量，用于侧边栏实时角标
type TodoSummary struct {
	OpenTodos       int `json:"openTodos"`
	InProgressTodos int `json:"inProgressTodos"`
	DoneTodos       int `json:"doneTodos"`
	UnreadNotices   int `json:"unreadNotices"`
	TotalNotices    int `json:"totalNotices"`
	UrgentActive    int `json:"urgentActive"`
	TotalBadge      int `json:"totalBadge"`
}

// TodoManager 负责云端持久化管理个人待办与通知，并通过 EventPublisher 实时广播变更
type TodoManager struct {
	reminder  *time.Timer
	storePath string
	pub       EventPublisher
	mailer    *NoticeMailer
	mu        sync.RWMutex
	items     map[string]*TodoItem
}

// SetMailer 挂载云端邮件通知发送器；挂载后新建通知（kind="notice"）会自动异步同步发邮件
func (m *TodoManager) SetMailer(mailer *NoticeMailer) {
	m.mu.Lock()
	m.mailer = mailer
	m.mu.Unlock()
}

type todoDiskPayload struct {
	Version int         `json:"version"`
	Items   []*TodoItem `json:"items"`
}

// NewTodoManager 创建并加载云端待办与通知管理器
func NewTodoManager(storePath string, brain AgentAdapter) (*TodoManager, error) {
	var pub EventPublisher
	if p, ok := brain.(EventPublisher); ok {
		pub = p
	}
	m := &TodoManager{
		storePath: storePath,
		pub:       pub,
		items:     make(map[string]*TodoItem),
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.armReminderLocked()
	m.mu.Unlock()
	return m, nil
}

func newTodoID(kind string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	prefix := "td"
	if kind == "notice" {
		prefix = "nt"
	}
	return fmt.Sprintf("%s_%d_%s", prefix, time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

func normalizeTodoKind(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "todo", "task":
		return "todo", nil
	case "notice", "notification", "alert":
		return "notice", nil
	default:
		return "", fmt.Errorf("不支持的事项类型: %s（仅支持 todo / notice）", raw)
	}
}

func normalizeTodoPriority(kind, raw string) (string, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	if kind == "notice" {
		switch v {
		case "", "info", "normal":
			return "info", nil
		case "warn", "warning", "high":
			return "warn", nil
		case "urgent", "critical", "error":
			return "urgent", nil
		default:
			return "", fmt.Errorf("不支持的通知级别: %s（仅支持 info / warn / urgent）", raw)
		}
	}
	switch v {
	case "", "normal", "medium", "low":
		return "normal", nil
	case "high", "important":
		return "high", nil
	case "urgent", "p0", "critical":
		return "urgent", nil
	default:
		return "", fmt.Errorf("不支持的待办优先级: %s（仅支持 normal / high / urgent）", raw)
	}
}

func normalizeTodoStatus(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "open", "todo", "pending":
		return "open", nil
	case "in_progress", "doing", "progress":
		return "in_progress", nil
	case "done", "completed", "resolved":
		return "done", nil
	default:
		return "", fmt.Errorf("不支持的待办状态: %s（仅支持 open / in_progress / done）", raw)
	}
}

func sanitizeTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, t := range tags {
		s := strings.TrimSpace(t)
		if s == "" {
			continue
		}
		if len([]rune(s)) > 24 {
			s = string([]rune(s)[:24])
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func cloneTodoItem(it *TodoItem) TodoItem {
	cp := *it
	if len(it.Tags) > 0 {
		cp.Tags = append([]string(nil), it.Tags...)
	}
	return cp
}

func (m *TodoManager) load() error {
	raw, err := os.ReadFile(m.storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var payload todoDiskPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("解析待办与通知配置失败: %w", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, it := range payload.Items {
		if it == nil || strings.TrimSpace(it.ID) == "" {
			continue
		}
		if it.Kind != "notice" {
			it.Kind = "todo"
		}
		m.items[it.ID] = it
	}
	return nil
}

func (m *TodoManager) saveLocked() error {
	list := make([]*TodoItem, 0, len(m.items))
	for _, it := range m.items {
		list = append(list, it)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt < list[j].CreatedAt })
	raw, err := json.MarshalIndent(todoDiskPayload{Version: 1, Items: list}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.storePath), 0700); err != nil {
		return err
	}
	tmp := m.storePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, m.storePath)
}

func (it *TodoItem) pending() bool {
	if it.Kind == "notice" {
		return !it.Read
	}
	return it.Status != "done"
}

// 只维护一个最近到期的计时器；重启后从持久化的时间点重新排程。
func (m *TodoManager) armReminderLocked() {
	if m.reminder != nil {
		m.reminder.Stop()
		m.reminder = nil
	}
	var next int64
	for _, it := range m.items {
		if it.pending() && it.SnoozeUntil > 0 && (next == 0 || it.SnoozeUntil < next) {
			next = it.SnoozeUntil
		}
	}
	if next > 0 {
		m.reminder = time.AfterFunc(time.Until(time.UnixMilli(next)), m.wakeReminders)
	}
}

func (m *TodoManager) wakeReminders() {
	m.mu.Lock()
	now := time.Now().UnixMilli()
	var before, ready []TodoItem
	for _, it := range m.items {
		if it.pending() && it.SnoozeUntil > 0 && it.SnoozeUntil <= now {
			before = append(before, cloneTodoItem(it))
			it.SnoozeUntil = 0
			it.RemindedAt = now
			it.UpdatedAt = now
			ready = append(ready, cloneTodoItem(it))
		}
	}
	if len(ready) > 0 {
		if err := m.saveLocked(); err != nil {
			for _, old := range before {
				*m.items[old.ID] = old
			}
			log.Printf("暂缓提醒未能写入，稍后重试: %v", err)
			m.reminder = time.AfterFunc(time.Minute, m.wakeReminders)
			m.mu.Unlock()
			return
		}
	}
	sum := m.summaryLocked()
	m.armReminderLocked()
	m.mu.Unlock()
	for _, it := range ready {
		m.publishChanged("remind", it.ID, sum, &it)
	}
}

func (m *TodoManager) summaryLocked() TodoSummary {
	var s TodoSummary
	for _, it := range m.items {
		if it.SnoozeUntil > 0 && it.pending() {
			if it.Kind == "notice" {
				s.TotalNotices++
			}
			continue
		}
		if it.Kind == "notice" {
			s.TotalNotices++
			if !it.Read {
				s.UnreadNotices++
				if it.Priority == "urgent" || it.Priority == "warn" {
					s.UrgentActive++
				}
			}
			continue
		}
		switch it.Status {
		case "in_progress":
			s.InProgressTodos++
			if it.Priority == "urgent" {
				s.UrgentActive++
			}
		case "done":
			s.DoneTodos++
		default:
			s.OpenTodos++
			if it.Priority == "urgent" {
				s.UrgentActive++
			}
		}
	}
	s.TotalBadge = s.OpenTodos + s.InProgressTodos + s.UnreadNotices
	return s
}

func (m *TodoManager) publishChanged(action, id string, summary TodoSummary, item *TodoItem) {
	if m.pub == nil {
		return
	}
	payload := map[string]any{
		"action":  action,
		"id":      id,
		"summary": summary,
	}
	if item != nil {
		payload["item"] = *item
	}
	m.pub.PublishEvent("todos.changed", payload)
}

func priorityRank(it TodoItem) int {
	if it.Kind == "notice" {
		switch it.Priority {
		case "urgent":
			return 0
		case "warn":
			return 1
		default:
			return 2
		}
	}
	switch it.Priority {
	case "urgent":
		return 0
	case "high":
		return 1
	default:
		return 2
	}
}

func statusRank(st string) int {
	switch st {
	case "in_progress":
		return 0
	case "open":
		return 1
	default:
		return 2
	}
}

// List 按过滤条件返回排序后的待办/通知清单与汇总统计
func (m *TodoManager) List(kindFilter, statusFilter string, unreadOnly bool) ([]TodoItem, TodoSummary) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	kf := strings.ToLower(strings.TrimSpace(kindFilter))
	sf := strings.ToLower(strings.TrimSpace(statusFilter))
	out := make([]TodoItem, 0, len(m.items))
	for _, it := range m.items {
		if kf != "" && kf != "all" && it.Kind != kf {
			continue
		}
		if sf != "" && sf != "all" && it.Kind == "todo" && it.Status != sf {
			continue
		}
		if unreadOnly && (it.Kind != "notice" || it.Read || it.SnoozeUntil > 0) {
			continue
		}
		out = append(out, cloneTodoItem(it))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Kind != b.Kind {
			return a.Kind == "todo"
		}
		if a.Kind == "notice" {
			if a.Read != b.Read {
				return !a.Read
			}
			if prA, prB := priorityRank(a), priorityRank(b); prA != prB {
				return prA < prB
			}
			return a.CreatedAt > b.CreatedAt
		}
		if srA, srB := statusRank(a.Status), statusRank(b.Status); srA != srB {
			return srA < srB
		}
		if prA, prB := priorityRank(a), priorityRank(b); prA != prB {
			return prA < prB
		}
		return a.UpdatedAt > b.UpdatedAt
	})
	return out, m.summaryLocked()
}

// Create 新增待办或重要通知
func (m *TodoManager) Create(in TodoInput) (*TodoItem, TodoSummary, error) {
	rawKind := "todo"
	if in.Kind != nil {
		rawKind = *in.Kind
	}
	kind, err := normalizeTodoKind(rawKind)
	if err != nil {
		return nil, TodoSummary{}, err
	}
	title := ""
	if in.Title != nil {
		title = strings.TrimSpace(*in.Title)
	}
	if title == "" {
		return nil, TodoSummary{}, errors.New("标题不能为空")
	}
	rawPriority := ""
	if in.Priority != nil {
		rawPriority = *in.Priority
	}
	priority, err := normalizeTodoPriority(kind, rawPriority)
	if err != nil {
		return nil, TodoSummary{}, err
	}
	status := "open"
	if in.Status != nil {
		status, err = normalizeTodoStatus(*in.Status)
		if err != nil {
			return nil, TodoSummary{}, err
		}
	}
	now := time.Now().UnixMilli()
	read := kind != "notice"
	if in.Read != nil {
		read = *in.Read
	}
	item := &TodoItem{
		ID:        newTodoID(kind),
		Kind:      kind,
		Title:     title,
		Priority:  priority,
		Status:    status,
		Read:      read,
		Tags:      sanitizeTags(in.Tags),
		CreatedAt: now,
		UpdatedAt: now,
	}
	if in.Detail != nil {
		item.Detail = strings.TrimSpace(*in.Detail)
	}
	if in.DueAt != nil {
		item.DueAt = strings.TrimSpace(*in.DueAt)
	}
	if in.Source != nil {
		item.Source = strings.TrimSpace(*in.Source)
	}
	if item.Source == "" {
		item.Source = "手动添加"
	}
	if in.SessionID != nil {
		item.SessionID = strings.TrimSpace(*in.SessionID)
	}
	if in.OriginSessionID != nil {
		item.OriginSessionID = strings.TrimSpace(*in.OriginSessionID)
	}
	if in.Note != nil {
		item.Note = strings.TrimSpace(*in.Note)
	}
	if item.Kind == "todo" && item.Status == "done" {
		item.CompletedAt = now
	}

	m.mu.Lock()
	autoMail := item.Kind == "notice" && m.mailer != nil && m.mailer.Enabled()
	if autoMail {
		item.MailStatus = "pending"
	}
	m.items[item.ID] = item
	if err := m.saveLocked(); err != nil {
		delete(m.items, item.ID)
		m.mu.Unlock()
		return nil, TodoSummary{}, err
	}
	cp := cloneTodoItem(item)
	sum := m.summaryLocked()
	mailer := m.mailer
	m.mu.Unlock()

	m.publishChanged("create", cp.ID, sum, &cp)
	if autoMail && mailer != nil {
		go m.dispatchNoticeMail(cp.ID, mailer)
	}
	return &cp, sum, nil
}

// Update 局部更新待办/通知状态、内容、优先级、已读标记或备注
func (m *TodoManager) Update(id string, in TodoInput) (*TodoItem, TodoSummary, error) {
	m.mu.Lock()
	it, ok := m.items[strings.TrimSpace(id)]
	if !ok {
		m.mu.Unlock()
		return nil, TodoSummary{}, fmt.Errorf("未找到事项: %s", id)
	}
	before := cloneTodoItem(it)

	if in.Title != nil {
		t := strings.TrimSpace(*in.Title)
		if t == "" {
			m.mu.Unlock()
			return nil, TodoSummary{}, errors.New("标题不能为空")
		}
		it.Title = t
	}
	if in.Detail != nil {
		it.Detail = strings.TrimSpace(*in.Detail)
	}
	if in.Priority != nil {
		p, err := normalizeTodoPriority(it.Kind, *in.Priority)
		if err != nil {
			*it = before
			m.mu.Unlock()
			return nil, TodoSummary{}, err
		}
		it.Priority = p
	}
	if in.Status != nil {
		st, err := normalizeTodoStatus(*in.Status)
		if err != nil {
			*it = before
			m.mu.Unlock()
			return nil, TodoSummary{}, err
		}
		it.Status = st
		if st == "done" {
			if it.CompletedAt == 0 {
				it.CompletedAt = time.Now().UnixMilli()
			}
		} else {
			it.CompletedAt = 0
		}
	}
	if in.Read != nil {
		it.Read = *in.Read
	}
	if in.SnoozeUntil != nil {
		if !it.pending() && *in.SnoozeUntil > 0 {
			*it = before
			m.mu.Unlock()
			return nil, TodoSummary{}, errors.New("事项已处理，无需再次提醒")
		}
		it.SnoozeUntil = *in.SnoozeUntil
	}
	if !it.pending() {
		it.SnoozeUntil = 0
	}
	if in.DueAt != nil {
		it.DueAt = strings.TrimSpace(*in.DueAt)
	}
	if in.HasTags {
		it.Tags = sanitizeTags(in.Tags)
	}
	if in.Source != nil {
		it.Source = strings.TrimSpace(*in.Source)
	}
	if in.SessionID != nil {
		it.SessionID = strings.TrimSpace(*in.SessionID)
	}
	if in.OriginSessionID != nil {
		it.OriginSessionID = strings.TrimSpace(*in.OriginSessionID)
	}
	if in.Note != nil {
		it.Note = strings.TrimSpace(*in.Note)
	}
	it.UpdatedAt = time.Now().UnixMilli()

	if err := m.saveLocked(); err != nil {
		*it = before
		m.mu.Unlock()
		return nil, TodoSummary{}, err
	}
	cp := cloneTodoItem(it)
	sum := m.summaryLocked()
	m.armReminderLocked()
	m.mu.Unlock()

	m.publishChanged("update", cp.ID, sum, &cp)
	return &cp, sum, nil
}

// ConvertNoticeToTodo 将一条通知快速转为可跟进待办，同时把原通知标记已读
func (m *TodoManager) ConvertNoticeToTodo(id string) (*TodoItem, TodoSummary, error) {
	m.mu.Lock()
	src, ok := m.items[strings.TrimSpace(id)]
	if !ok {
		m.mu.Unlock()
		return nil, TodoSummary{}, fmt.Errorf("未找到通知: %s", id)
	}
	now := time.Now().UnixMilli()
	prio := "normal"
	switch src.Priority {
	case "urgent":
		prio = "urgent"
	case "warn":
		prio = "high"
	}
	todo := &TodoItem{
		ID:              newTodoID("todo"),
		Kind:            "todo",
		Title:           src.Title,
		Detail:          src.Detail,
		Priority:        prio,
		Status:          "open",
		Read:            true,
		Tags:            append([]string(nil), src.Tags...),
		Source:          src.Source,
		SessionID:       src.SessionID,
		OriginSessionID: src.OriginSessionID,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	prevRead := src.Read
	prevSnooze := src.SnoozeUntil
	src.SnoozeUntil = 0
	src.Read = true
	src.UpdatedAt = now
	m.items[todo.ID] = todo
	if err := m.saveLocked(); err != nil {
		delete(m.items, todo.ID)
		src.Read = prevRead
		src.SnoozeUntil = prevSnooze
		m.mu.Unlock()
		return nil, TodoSummary{}, err
	}
	cp := cloneTodoItem(todo)
	sum := m.summaryLocked()
	m.mu.Unlock()

	m.publishChanged("convert", cp.ID, sum, &cp)
	return &cp, sum, nil
}

// MarkAllNoticesRead 将全部未读通知一键标为已读
func (m *TodoManager) MarkAllNoticesRead() (int, TodoSummary, error) {
	m.mu.Lock()
	now := time.Now().UnixMilli()
	changed := 0
	for _, it := range m.items {
		if it.Kind == "notice" && !it.Read {
			it.Read = true
			it.SnoozeUntil = 0
			it.UpdatedAt = now
			changed++
		}
	}
	if changed > 0 {
		if err := m.saveLocked(); err != nil {
			m.mu.Unlock()
			return 0, TodoSummary{}, err
		}
	}
	sum := m.summaryLocked()
	m.mu.Unlock()
	if changed > 0 {
		m.publishChanged("mark_all_read", "", sum, nil)
	}
	return changed, sum, nil
}

// Delete 删除指定待办或通知
func (m *TodoManager) Delete(id string) (TodoSummary, error) {
	m.mu.Lock()
	cleanID := strings.TrimSpace(id)
	prev, ok := m.items[cleanID]
	if !ok {
		m.mu.Unlock()
		return TodoSummary{}, fmt.Errorf("未找到事项: %s", id)
	}
	delete(m.items, cleanID)
	if err := m.saveLocked(); err != nil {
		m.items[cleanID] = prev
		m.mu.Unlock()
		return TodoSummary{}, err
	}
	sum := m.summaryLocked()
	m.mu.Unlock()

	m.publishChanged("delete", cleanID, sum, nil)
	return sum, nil
}

// dispatchNoticeMail 异步投递单条通知邮件并回写实际结果（失败绝不伪装成功）
func (m *TodoManager) dispatchNoticeMail(id string, mailer *NoticeMailer) {
	m.mu.RLock()
	it, ok := m.items[id]
	if !ok {
		m.mu.RUnlock()
		return
	}
	snapshot := cloneTodoItem(it)
	m.mu.RUnlock()

	err := mailer.SendNotice(context.Background(), snapshot)
	now := time.Now().UnixMilli()

	m.mu.Lock()
	cur, ok := m.items[id]
	if !ok {
		m.mu.Unlock()
		return
	}
	if err != nil {
		cur.MailStatus = "failed"
		cur.MailError = err.Error()
	} else {
		cur.MailStatus = "sent"
		cur.MailError = ""
		cur.MailSentAt = now
	}
	_ = m.saveLocked()
	cp := cloneTodoItem(cur)
	sum := m.summaryLocked()
	m.mu.Unlock()

	m.publishChanged("mail_status", id, sum, &cp)
}

// ResendNoticeMail 对指定通知重新触发一次同步邮件发送
func (m *TodoManager) ResendNoticeMail(id string) (*TodoItem, error) {
	m.mu.Lock()
	cleanID := strings.TrimSpace(id)
	it, ok := m.items[cleanID]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("未找到通知: %s", id)
	}
	if it.Kind != "notice" {
		m.mu.Unlock()
		return nil, errors.New("仅通知支持发送邮件提醒")
	}
	mailer := m.mailer
	if mailer == nil || !mailer.Enabled() {
		m.mu.Unlock()
		return nil, errors.New("云端邮件推送未启用")
	}
	it.MailStatus = "pending"
	it.MailError = ""
	_ = m.saveLocked()
	cp := cloneTodoItem(it)
	sum := m.summaryLocked()
	m.mu.Unlock()

	m.publishChanged("mail_status", cleanID, sum, &cp)
	go m.dispatchNoticeMail(cleanID, mailer)
	return &cp, nil
}
