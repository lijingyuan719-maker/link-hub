package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AutomationRun 记录单次自动化任务的触发与派发结果
type AutomationRun struct {
	ID         string `json:"id"`
	Trigger    string `json:"trigger"` // schedule | manual
	Status     string `json:"status"`  // running | ok | error | dispatched
	SessionID  string `json:"sessionId,omitempty"`
	Note       string `json:"note,omitempty"`
	StartedAt  int64  `json:"startedAt"`
	FinishedAt int64  `json:"finishedAt,omitempty"`
	Error      string `json:"error,omitempty"`
}

// AutomationTask 表示一条托管在云端的定时自动化任务
type AutomationTask struct {
	ID                      string          `json:"id"`
	Name                    string          `json:"name"`
	Enabled                 bool            `json:"enabled"`
	NodeID                  string          `json:"nodeId"`
	ProjectDir              string          `json:"projectDir"`
	Model                   *ModelRef       `json:"model,omitempty"`
	Prompt                  string          `json:"prompt"`
	ScheduleKind            string          `json:"scheduleKind"`           // daily | weekly | interval | once | cron
	TimeOfDay               string          `json:"timeOfDay,omitempty"`    // HH:MM（北京时间）
	Weekdays                []int           `json:"weekdays,omitempty"`     // 0=周日 .. 6=周六
	IntervalMins            int             `json:"intervalMins,omitempty"` // >= 5 分钟
	RunAt                   int64           `json:"runAt,omitempty"`        // 单次触发 Unix 毫秒
	CronExpr                string          `json:"cronExpr,omitempty"`     // 标准 5 段 Cron：分 时 日 月 周
	SessionMode             string          `json:"sessionMode"`                       // new_session | reuse_session
	SessionID               string          `json:"sessionId,omitempty"`               // reuse_session 绑定的固定会话 ID
	OriginSessionID         string          `json:"originSessionId,omitempty"`         // 派发/创建该自动化的来源会话 ID（用于待办与通知一键回到派发上下文）
	PrecheckCmd             string          `json:"precheckCmd,omitempty"`             // 0-Token 前置探针命令（需显式输出 PRECHECK_OK_IDLE 才跳过唤醒 AI）
	PrecheckTimeoutSec      int             `json:"precheckTimeoutSec,omitempty"`      // 探针/纯脚本超时秒数（默认 25s）
	ScriptOnly              bool            `json:"scriptOnly,omitempty"`              // 纯脚本直投模式：0-Token 不拉起 agy，直接执行脚本并按规则投递通知
	ScriptCmd               string          `json:"scriptCmd,omitempty"`               // 纯脚本执行命令（为空时自动回退使用 PrecheckCmd）
	NotifyOn                string          `json:"notifyOn,omitempty"`                // 纯脚本通知策略：output（默认，非空闲或报错通知）| always | error | never
	NotifyLevel             string          `json:"notifyLevel,omitempty"`             // 纯脚本正常通知级别：info（默认）| warn | urgent
	JitterSec               int             `json:"jitterSec,omitempty"`               // 随机错峰抖动秒数（0..3600），避免整点多条任务同时触发
	ConsecutiveFailures     int             `json:"consecutiveFailures,omitempty"`     // 连续失败次数（成功后自动清零）
	CooldownUntil           int64           `json:"cooldownUntil,omitempty"`           // 连续失败退避冷却截止时间（Unix 毫秒）
	LastPrecheckAt          int64           `json:"lastPrecheckAt,omitempty"`          // 最近一次探针执行时间戳
	LastPrecheckStatus      string          `json:"lastPrecheckStatus,omitempty"`      // idle | triggered | error
	LastPrecheckNote        string          `json:"lastPrecheckNote,omitempty"`        // 最近一次探针输出首行摘要
	PrecheckSkipCount       int             `json:"precheckSkipCount,omitempty"`       // 累计 0-Token 跳过唤醒次数
	LastPrecheckErrorWakeAt int64           `json:"lastPrecheckErrorWakeAt,omitempty"` // 上次探针报错唤醒 AI 的时间（同错 30m 防刷屏冷却）
	LastSessionID           string          `json:"lastSessionId,omitempty"`
	LastRunAt               int64           `json:"lastRunAt,omitempty"`
	LastStatus              string          `json:"lastStatus,omitempty"` // running | ok | error
	LastError               string          `json:"lastError,omitempty"`
	NextRunAt               int64           `json:"nextRunAt,omitempty"`
	RunCount                int             `json:"runCount"`
	RecentRuns              []AutomationRun `json:"recentRuns,omitempty"`
	CreatedAt               int64           `json:"createdAt"`
	UpdatedAt               int64           `json:"updatedAt"`
}

// AutomationInput 用于创建或更新自动化任务
type AutomationInput struct {
	Name               *string   `json:"name"`
	Enabled            *bool     `json:"enabled"`
	NodeID             *string   `json:"nodeId"`
	ProjectDir         *string   `json:"projectDir"`
	Model              *ModelRef `json:"model"`
	ClearModel         bool      `json:"clearModel,omitempty"`
	Prompt             *string   `json:"prompt"`
	ScheduleKind       *string   `json:"scheduleKind"`
	TimeOfDay          *string   `json:"timeOfDay"`
	Weekdays           []int     `json:"weekdays"`
	HasWeekdays        bool      `json:"-"`
	IntervalMins       *int      `json:"intervalMins"`
	RunAt              *int64    `json:"runAt"`
	CronExpr           *string   `json:"cronExpr"`
	SessionMode        *string   `json:"sessionMode"`
	SessionID          *string   `json:"sessionId"`
	OriginSessionID    *string   `json:"originSessionId"`
	PrecheckCmd        *string   `json:"precheckCmd"`
	PrecheckTimeoutSec *int      `json:"precheckTimeoutSec"`
	ScriptOnly         *bool     `json:"scriptOnly"`
	ScriptCmd          *string   `json:"scriptCmd"`
	NotifyOn           *string   `json:"notifyOn"`
	NotifyLevel        *string   `json:"notifyLevel"`
	JitterSec          *int      `json:"jitterSec"`
}

type automationFileStore struct {
	Version int               `json:"version"`
	Tasks   []*AutomationTask `json:"tasks"`
}

// AutomationManager 负责云端自动化任务的持久化、排程计算与定时派发执行
type AutomationManager struct {
	mu             sync.Mutex
	filePath       string
	loc            *time.Location
	brain          AgentAdapter
	nodes          *NodeManager
	archive        *ChatArchive
	todos          *TodoManager
	notepad        *AutomationNotepad
	tasks          map[string]*AutomationTask
	running        map[string]bool
	nowFn          func() time.Time
	jitterFn       func(maxSec int) int
	precheckRunner func(ctx context.Context, cmd string) (stdout string, stderr string, exitCode int, err error)
}

func loadBeijingLocation() *time.Location {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil && loc != nil {
		return loc
	}
	return time.FixedZone("CST", 8*3600)
}

func NewAutomationManager(filePath string, brain AgentAdapter, nodes *NodeManager, archive *ChatArchive) (*AutomationManager, error) {
	defaultNotepadPath := filepath.Join(filepath.Dir(filePath), "automation-notepad.json")
	notepad, err := NewAutomationNotepad(defaultNotepadPath)
	if err != nil {
		return nil, err
	}
	m := &AutomationManager{
		filePath: filePath,
		loc:      loadBeijingLocation(),
		brain:    brain,
		nodes:    nodes,
		archive:  archive,
		notepad:  notepad,
		tasks:    make(map[string]*AutomationTask),
		running:  make(map[string]bool),
		nowFn:    time.Now,
	}
	if err := m.load(); err != nil {
		return nil, err
	}
	return m, nil
}

// SetTodos 挂载待办与通知管理器，供纯脚本直投（ScriptOnly）任务零 Token 投递系统通知。
func (m *AutomationManager) SetTodos(todos *TodoManager) {
	m.mu.Lock()
	m.todos = todos
	m.mu.Unlock()
}

// SetNotepadPath 指定自动化任务游标 KV 文件路径并重新加载。
func (m *AutomationManager) SetNotepadPath(path string) error {
	np, err := NewAutomationNotepad(path)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.notepad = np
	m.mu.Unlock()
	return nil
}

// Notepad 返回自动化任务游标 KV 管理器。
func (m *AutomationManager) Notepad() *AutomationNotepad {
	m.mu.Lock()
	np := m.notepad
	m.mu.Unlock()
	return np
}

func genAutoID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%s_%d_%s", prefix, time.Now().UnixMilli(), hex.EncodeToString(b[:]))
}

func cloneAutomationTask(src *AutomationTask) *AutomationTask {
	if src == nil {
		return nil
	}
	cp := *src
	if src.Model != nil {
		m := *src.Model
		cp.Model = &m
	}
	if len(src.Weekdays) > 0 {
		cp.Weekdays = append([]int(nil), src.Weekdays...)
	}
	if len(src.RecentRuns) > 0 {
		cp.RecentRuns = append([]AutomationRun(nil), src.RecentRuns...)
	}
	return &cp
}

func (m *AutomationManager) load() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, err := os.ReadFile(m.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取自动化任务配置失败: %w", err)
	}
	var st automationFileStore
	if err := json.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("解析自动化任务配置失败: %w", err)
	}
	now := m.nowFn().In(m.loc)
	dirty := false
	for _, t := range st.Tasks {
		if t == nil || strings.TrimSpace(t.ID) == "" {
			continue
		}
		// 服务重启时，若存在遗留的 running 标记，恢复为明确状态
		if t.LastStatus == "running" {
			t.LastStatus = "error"
			t.LastError = "服务重启前未收到本轮终态，请核对会话结果"
			for i := range t.RecentRuns {
				r := &t.RecentRuns[i]
				if r.Status == "running" {
					r.Status, r.Error, r.FinishedAt = "error", t.LastError, now.UnixMilli()
				}
			}
			dirty = true
		}
		if t.Enabled {
			nowMs := now.UnixMilli()
			if t.ScheduleKind == "interval" && t.NextRunAt > 0 {
				// 间隔任务重启后保留原定触发时刻（含重启短暂错过的补触发），不再按重启时刻重置推迟一整轮
			} else if t.ScheduleKind == "once" && t.RunAt > 0 && t.RunAt <= nowMs && nowMs-t.RunAt <= 10*60*1000 {
				// 单次任务若恰好落在重启窗口内（10 分钟内错过），保留待补触发而非静默取消
				t.NextRunAt = t.RunAt
			} else if t.NextRunAt > nowMs {
				// 原定下次触发仍在未来，直接沿用持久化排程
			} else {
				next, err := ComputeNextRun(t, now, m.loc)
				if err == nil && !next.IsZero() {
					t.NextRunAt = next.UnixMilli()
				} else if t.ScheduleKind == "once" {
					t.Enabled = false
					t.NextRunAt = 0
					dirty = true
				}
			}
		} else {
			t.NextRunAt = 0
		}
		m.tasks[t.ID] = t
	}
	if dirty {
		_ = m.saveLocked()
	}
	return nil
}

func (m *AutomationManager) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(m.filePath), 0700); err != nil {
		return err
	}
	list := make([]*AutomationTask, 0, len(m.tasks))
	for _, t := range m.tasks {
		list = append(list, cloneAutomationTask(t))
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].CreatedAt != list[j].CreatedAt {
			return list[i].CreatedAt < list[j].CreatedAt
		}
		return list[i].ID < list[j].ID
	})
	raw, err := json.MarshalIndent(automationFileStore{Version: 1, Tasks: list}, "", "  ")
	if err != nil {
		return err
	}
	tmp := m.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, m.filePath)
}

func parseTimeOfDay(s string) (int, int, error) {
	s = strings.TrimSpace(s)
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return 0, 0, errors.New("时间格式必须为 HH:MM，例如 09:00")
	}
	h, err1 := strconv.Atoi(parts[0])
	mn, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || mn < 0 || mn > 59 {
		return 0, 0, errors.New("时间范围无效，小时需 00-23、分钟需 00-59")
	}
	return h, mn, nil
}

type cronMatcher struct {
	mins  [60]bool
	hours [24]bool
	doms  [32]bool
	mons  [13]bool
	dows  [7]bool
	domAny bool
	dowAny bool
}

func parseCronField(field string, minVal, maxVal int, allow7As0 bool) ([]bool, bool, error) {
	field = strings.TrimSpace(field)
	if field == "" {
		return nil, false, errors.New("Cron 字段不能为空")
	}
	res := make([]bool, maxVal+1)
	if field == "*" {
		for i := minVal; i <= maxVal; i++ {
			res[i] = true
		}
		return res, true, nil
	}
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, false, fmt.Errorf("Cron 表达式包含空项: %q", field)
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			sp := strings.Split(part, "/")
			if len(sp) != 2 {
				return nil, false, fmt.Errorf("无效的步长语法: %q", part)
			}
			var err error
			step, err = strconv.Atoi(strings.TrimSpace(sp[1]))
			if err != nil || step <= 0 {
				return nil, false, fmt.Errorf("无效的步长值: %q", part)
			}
			rangePart = strings.TrimSpace(sp[0])
		}

		var lo, hi int
		if rangePart == "*" {
			lo, hi = minVal, maxVal
		} else if strings.Contains(rangePart, "-") {
			rp := strings.Split(rangePart, "-")
			if len(rp) != 2 {
				return nil, false, fmt.Errorf("无效的范围语法: %q", part)
			}
			var err1, err2 error
			lo, err1 = strconv.Atoi(strings.TrimSpace(rp[0]))
			hi, err2 = strconv.Atoi(strings.TrimSpace(rp[1]))
			if err1 != nil || err2 != nil {
				return nil, false, fmt.Errorf("无效的起止数字: %q", part)
			}
		} else {
			v, err := strconv.Atoi(rangePart)
			if err != nil {
				return nil, false, fmt.Errorf("无效的数值: %q", part)
			}
			lo, hi = v, v
			if strings.Contains(part, "/") {
				hi = maxVal
			}
		}

		if allow7As0 && lo == 7 {
			lo = 0
		}
		if allow7As0 && hi == 7 {
			if lo == 0 && rangePart == "7" {
				hi = 0
			} else {
				hi = 6
				res[0] = true
			}
		}
		if lo < minVal || hi > maxVal || lo > hi {
			return nil, false, fmt.Errorf("数值超出允许范围 (%d-%d): %q", minVal, maxVal, part)
		}
		for v := lo; v <= hi; v += step {
			res[v] = true
		}
	}
	return res, false, nil
}

func parseCronExpr(expr string) (*cronMatcher, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return nil, errors.New("Cron 表达式必须为标准 5 段格式：分 时 日 月 周（例如 0 9 * * 1-5）")
	}
	mins, _, err := parseCronField(fields[0], 0, 59, false)
	if err != nil {
		return nil, fmt.Errorf("分钟字段错误: %w", err)
	}
	hours, _, err := parseCronField(fields[1], 0, 23, false)
	if err != nil {
		return nil, fmt.Errorf("小时字段错误: %w", err)
	}
	doms, domAny, err := parseCronField(fields[2], 1, 31, false)
	if err != nil {
		return nil, fmt.Errorf("日期字段错误: %w", err)
	}
	mons, _, err := parseCronField(fields[3], 1, 12, false)
	if err != nil {
		return nil, fmt.Errorf("月份字段错误: %w", err)
	}
	dows, dowAny, err := parseCronField(fields[4], 0, 6, true)
	if err != nil {
		return nil, fmt.Errorf("星期字段错误: %w", err)
	}
	cm := &cronMatcher{domAny: domAny, dowAny: dowAny}
	copy(cm.mins[:], mins)
	copy(cm.hours[:], hours)
	copy(cm.doms[:], doms)
	copy(cm.mons[:], mons)
	copy(cm.dows[:], dows)
	return cm, nil
}

func (c *cronMatcher) nextAfter(from time.Time) (time.Time, error) {
	// 从下一整分钟开始向前搜索，最多跨越 2 年
	t := from.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(2, 0, 0)
	for !t.After(limit) {
		if !c.mons[int(t.Month())] {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
			continue
		}
		domMatch := c.doms[t.Day()]
		dowMatch := c.dows[int(t.Weekday())]
		var dayOK bool
		if c.domAny && c.dowAny {
			dayOK = true
		} else if c.domAny {
			dayOK = dowMatch
		} else if c.dowAny {
			dayOK = domMatch
		} else {
			dayOK = domMatch || dowMatch
		}
		if !dayOK {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !c.hours[t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if !c.mins[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		return t, nil
	}
	return time.Time{}, errors.New("该 Cron 表达式在未来 2 年内没有匹配触发时间")
}

// ComputeNextRun 按任务排程规则与北京时区计算下一次触发时刻
func ComputeNextRun(t *AutomationTask, from time.Time, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = loadBeijingLocation()
	}
	now := from.In(loc)
	switch t.ScheduleKind {
	case "daily":
		h, mn, err := parseTimeOfDay(t.TimeOfDay)
		if err != nil {
			return time.Time{}, err
		}
		cand := time.Date(now.Year(), now.Month(), now.Day(), h, mn, 0, 0, loc)
		if !cand.After(now) {
			cand = cand.AddDate(0, 0, 1)
		}
		return cand, nil
	case "weekly":
		h, mn, err := parseTimeOfDay(t.TimeOfDay)
		if err != nil {
			return time.Time{}, err
		}
		if len(t.Weekdays) == 0 {
			return time.Time{}, errors.New("每周定时至少需要勾选一个星期几")
		}
		allowed := make(map[int]bool, len(t.Weekdays))
		for _, wd := range t.Weekdays {
			if wd < 0 || wd > 6 {
				return time.Time{}, errors.New("星期取值必须为 0（周日）至 6（周六）")
			}
			allowed[wd] = true
		}
		for d := 0; d <= 7; d++ {
			day := now.AddDate(0, 0, d)
			if !allowed[int(day.Weekday())] {
				continue
			}
			cand := time.Date(day.Year(), day.Month(), day.Day(), h, mn, 0, 0, loc)
			if cand.After(now) {
				return cand, nil
			}
		}
		return time.Time{}, errors.New("无法计算每周触发时间")
	case "interval":
		if t.IntervalMins < 5 || t.IntervalMins > 10080 {
			return time.Time{}, errors.New("间隔分钟数需在 5 到 10080（7 天）之间")
		}
		return now.Add(time.Duration(t.IntervalMins) * time.Minute), nil
	case "once":
		if t.RunAt <= 0 {
			return time.Time{}, errors.New("单次定时需要指定明确的触发时间")
		}
		target := time.UnixMilli(t.RunAt).In(loc)
		if !target.After(now) {
			return time.Time{}, errors.New("单次定时触发时间必须晚于当前时间")
		}
		return target, nil
	case "cron":
		cm, err := parseCronExpr(t.CronExpr)
		if err != nil {
			return time.Time{}, err
		}
		return cm.nextAfter(now)
	default:
		return time.Time{}, fmt.Errorf("不支持的排程类型: %s", t.ScheduleKind)
	}
}

func normalizeJitterSec(sec int) int {
	if sec <= 0 {
		return 0
	}
	if sec > 3600 {
		return 3600
	}
	return sec
}

func normalizeNotifyOn(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "output":
		return "output", nil
	case "always", "error", "never":
		return strings.ToLower(strings.TrimSpace(raw)), nil
	default:
		return "", fmt.Errorf("不支持的纯脚本通知策略: %s（仅支持 output / always / error / never）", raw)
	}
}

func normalizeNotifyLevel(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "info", "normal":
		return "info", nil
	case "warn", "warning":
		return "warn", nil
	case "urgent", "critical":
		return "urgent", nil
	default:
		return "", fmt.Errorf("不支持的通知级别: %s（仅支持 info / warn / urgent）", raw)
	}
}

// failureCooldownDuration 根据连续失败次数计算退避冷却时长（第 2 次起退避，防高频任务故障时告警轰炸）。
func failureCooldownDuration(consecutiveFailures int) time.Duration {
	switch {
	case consecutiveFailures < 2:
		return 0
	case consecutiveFailures == 2:
		return 15 * time.Minute
	case consecutiveFailures == 3:
		return 30 * time.Minute
	case consecutiveFailures == 4:
		return 60 * time.Minute
	case consecutiveFailures == 5:
		return 120 * time.Minute
	default:
		return 360 * time.Minute
	}
}

// recordRunOutcomeLocked 更新任务的连续失败计数与退避冷却截止时间（调用方必须已持有 m.mu）。
func recordRunOutcomeLocked(cur *AutomationTask, nowMs int64, succeeded bool) {
	if cur == nil {
		return
	}
	if succeeded {
		cur.ConsecutiveFailures = 0
		cur.CooldownUntil = 0
		return
	}
	cur.ConsecutiveFailures++
	if d := failureCooldownDuration(cur.ConsecutiveFailures); d > 0 {
		cur.CooldownUntil = nowMs + d.Milliseconds()
	}
}

func (m *AutomationManager) pickJitterSec(maxSec int) int {
	maxSec = normalizeJitterSec(maxSec)
	if maxSec <= 0 {
		return 0
	}
	if m.jitterFn != nil {
		v := m.jitterFn(maxSec)
		if v < 0 {
			return 0
		}
		if v > maxSec {
			return maxSec
		}
		return v
	}
	n, err := rand.Int(rand.Reader, big.NewInt(int64(maxSec+1)))
	if err != nil {
		return 0
	}
	return int(n.Int64())
}

// computeNextRunWithJitter 计算下一次触发时刻；若配置了 JitterSec（且非单次定时），叠加随机错峰秒数避免整点并发洪峰。
func (m *AutomationManager) computeNextRunWithJitter(t *AutomationTask, from time.Time) (time.Time, error) {
	next, err := ComputeNextRun(t, from, m.loc)
	if err != nil {
		return time.Time{}, err
	}
	if t != nil && t.JitterSec > 0 && t.ScheduleKind != "once" {
		if offset := m.pickJitterSec(t.JitterSec); offset > 0 {
			next = next.Add(time.Duration(offset) * time.Second)
		}
	}
	return next, nil
}

func (m *AutomationManager) validateAndNormalize(t *AutomationTask, now time.Time) error {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" {
		return errors.New("任务名称不能为空")
	}
	t.Prompt = strings.TrimSpace(t.Prompt)
	t.ScriptCmd = strings.TrimSpace(t.ScriptCmd)
	t.PrecheckCmd = strings.TrimSpace(t.PrecheckCmd)
	t.JitterSec = normalizeJitterSec(t.JitterSec)
	if t.NotifyOn != "" {
		normOn, err := normalizeNotifyOn(t.NotifyOn)
		if err != nil {
			return err
		}
		t.NotifyOn = normOn
	}
	if t.NotifyLevel != "" {
		normLvl, err := normalizeNotifyLevel(t.NotifyLevel)
		if err != nil {
			return err
		}
		t.NotifyLevel = normLvl
	}
	if t.ScriptOnly {
		if t.ScriptCmd == "" && t.PrecheckCmd == "" {
			return errors.New("纯脚本直投模式（scriptOnly）必须配置 scriptCmd 或 precheckCmd")
		}
	} else if t.Prompt == "" {
		return errors.New("执行指令（Prompt）不能为空")
	}
	t.NodeID = strings.TrimSpace(t.NodeID)
	if t.NodeID == "" {
		if m.nodes != nil {
			t.NodeID = m.nodes.DefaultNodeID()
		} else {
			t.NodeID = "mac"
		}
	} else if m.nodes != nil {
		if cfg, ok := m.nodes.ResolveNode(t.NodeID); ok {
			t.NodeID = cfg.ID
		}
	}
	t.ProjectDir = strings.TrimSpace(t.ProjectDir)
	if t.ProjectDir == "" && m.nodes != nil {
		if cfg, ok := m.nodes.FindNode(t.NodeID); ok {
			t.ProjectDir = cfg.DefaultDir
		}
	}
	if t.SessionMode != "reuse_session" {
		t.SessionMode = "new_session"
	}
	if t.ScheduleKind == "" {
		t.ScheduleKind = "daily"
	}
	if t.ScheduleKind == "daily" || t.ScheduleKind == "weekly" {
		if strings.TrimSpace(t.TimeOfDay) == "" {
			t.TimeOfDay = "09:00"
		}
		h, mn, err := parseTimeOfDay(t.TimeOfDay)
		if err != nil {
			return err
		}
		t.TimeOfDay = fmt.Sprintf("%02d:%02d", h, mn)
	}
	if t.ScheduleKind == "weekly" && len(t.Weekdays) > 0 {
		seen := make(map[int]bool)
		dedup := make([]int, 0, len(t.Weekdays))
		for _, wd := range t.Weekdays {
			if !seen[wd] {
				seen[wd] = true
				dedup = append(dedup, wd)
			}
		}
		sort.Ints(dedup)
		t.Weekdays = dedup
	}
	if t.Enabled {
		next, err := m.computeNextRunWithJitter(t, now)
		if err != nil {
			return err
		}
		t.NextRunAt = next.UnixMilli()
	} else {
		// 即便暂时禁用，也校验排程配置本身合法（单次定时允许保存过去的草稿除外）
		if t.ScheduleKind != "once" {
			if _, err := ComputeNextRun(t, now, m.loc); err != nil {
				return err
			}
		}
		t.NextRunAt = 0
	}
	return nil
}

func (m *AutomationManager) List() []*AutomationTask {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*AutomationTask, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, cloneAutomationTask(t))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Enabled != out[j].Enabled {
			return out[i].Enabled
		}
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out
}

func (m *AutomationManager) Create(in AutomationInput) (*AutomationTask, error) {
	m.mu.Lock()
	now := m.nowFn().In(m.loc)
	nowMs := now.UnixMilli()

	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	t := &AutomationTask{
		ID:          genAutoID("auto"),
		Enabled:     enabled,
		SessionMode: "new_session",
		CreatedAt:   nowMs,
		UpdatedAt:   nowMs,
	}
	if in.Name != nil {
		t.Name = *in.Name
	}
	if in.NodeID != nil {
		t.NodeID = *in.NodeID
	}
	if in.ProjectDir != nil {
		t.ProjectDir = *in.ProjectDir
	}
	if in.Model != nil && strings.TrimSpace(in.Model.ID) != "" {
		cp := *in.Model
		t.Model = &cp
	}
	if in.Prompt != nil {
		t.Prompt = *in.Prompt
	}
	if in.ScheduleKind != nil {
		t.ScheduleKind = strings.TrimSpace(*in.ScheduleKind)
	}
	if in.TimeOfDay != nil {
		t.TimeOfDay = *in.TimeOfDay
	}
	if len(in.Weekdays) > 0 {
		t.Weekdays = append([]int(nil), in.Weekdays...)
	}
	if in.IntervalMins != nil {
		t.IntervalMins = *in.IntervalMins
	}
	if in.RunAt != nil {
		t.RunAt = *in.RunAt
	}
	if in.CronExpr != nil {
		t.CronExpr = strings.TrimSpace(*in.CronExpr)
	}
	if in.SessionMode != nil {
		t.SessionMode = strings.TrimSpace(*in.SessionMode)
	}
	if in.SessionID != nil && strings.TrimSpace(*in.SessionID) != "" {
		t.SessionID = strings.TrimSpace(*in.SessionID)
		if in.SessionMode == nil {
			t.SessionMode = "reuse_session"
		}
	}
	if in.OriginSessionID != nil {
		t.OriginSessionID = strings.TrimSpace(*in.OriginSessionID)
	}
	if in.PrecheckCmd != nil {
		t.PrecheckCmd = strings.TrimSpace(*in.PrecheckCmd)
	}
	if in.PrecheckTimeoutSec != nil {
		t.PrecheckTimeoutSec = normalizePrecheckTimeout(*in.PrecheckTimeoutSec)
	}
	if in.ScriptOnly != nil {
		t.ScriptOnly = *in.ScriptOnly
	}
	if in.ScriptCmd != nil {
		t.ScriptCmd = strings.TrimSpace(*in.ScriptCmd)
	}
	if in.NotifyOn != nil {
		t.NotifyOn = strings.TrimSpace(*in.NotifyOn)
	}
	if in.NotifyLevel != nil {
		t.NotifyLevel = strings.TrimSpace(*in.NotifyLevel)
	}
	if in.JitterSec != nil {
		t.JitterSec = normalizeJitterSec(*in.JitterSec)
	}
	if t.SessionMode == "new_session" {
		t.SessionID = ""
	}

	if err := m.validateAndNormalize(t, now); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.tasks[t.ID] = t
	if err := m.saveLocked(); err != nil {
		delete(m.tasks, t.ID)
		m.mu.Unlock()
		return nil, fmt.Errorf("保存自动化任务失败: %w", err)
	}
	res := cloneAutomationTask(t)
	m.mu.Unlock()
	m.notifyChanged("created", res.ID)
	return res, nil
}

func (m *AutomationManager) Update(id string, in AutomationInput) (*AutomationTask, error) {
	m.mu.Lock()
	cur, ok := m.tasks[id]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("自动化任务不存在: %s", id)
	}
	cand := cloneAutomationTask(cur)
	if in.Name != nil {
		cand.Name = *in.Name
	}
	if in.Enabled != nil {
		cand.Enabled = *in.Enabled
	}
	if in.NodeID != nil {
		cand.NodeID = *in.NodeID
	}
	if in.ProjectDir != nil {
		cand.ProjectDir = *in.ProjectDir
	}
	if in.ClearModel {
		cand.Model = nil
	} else if in.Model != nil {
		if strings.TrimSpace(in.Model.ID) == "" {
			cand.Model = nil
		} else {
			cp := *in.Model
			cand.Model = &cp
		}
	}
	if in.Prompt != nil {
		cand.Prompt = *in.Prompt
	}
	if in.ScheduleKind != nil {
		cand.ScheduleKind = strings.TrimSpace(*in.ScheduleKind)
	}
	if in.TimeOfDay != nil {
		cand.TimeOfDay = *in.TimeOfDay
	}
	if in.HasWeekdays {
		cand.Weekdays = append([]int(nil), in.Weekdays...)
	}
	if in.IntervalMins != nil {
		cand.IntervalMins = *in.IntervalMins
	}
	if in.RunAt != nil {
		cand.RunAt = *in.RunAt
	}
	if in.CronExpr != nil {
		cand.CronExpr = strings.TrimSpace(*in.CronExpr)
	}
	if in.SessionMode != nil {
		nextMode := strings.TrimSpace(*in.SessionMode)
		if nextMode != cand.SessionMode && nextMode == "new_session" {
			cand.SessionID = ""
		}
		cand.SessionMode = nextMode
	}
	if in.SessionID != nil {
		cand.SessionID = strings.TrimSpace(*in.SessionID)
		if cand.SessionID != "" && in.SessionMode == nil {
			cand.SessionMode = "reuse_session"
		}
	}
	if in.OriginSessionID != nil {
		cand.OriginSessionID = strings.TrimSpace(*in.OriginSessionID)
	}
	if in.PrecheckCmd != nil {
		cand.PrecheckCmd = strings.TrimSpace(*in.PrecheckCmd)
		if cand.PrecheckCmd == "" {
			cand.LastPrecheckStatus = ""
			cand.LastPrecheckNote = ""
			cand.LastPrecheckErrorWakeAt = 0
		}
	}
	if in.PrecheckTimeoutSec != nil {
		cand.PrecheckTimeoutSec = normalizePrecheckTimeout(*in.PrecheckTimeoutSec)
	}
	if in.ScriptOnly != nil {
		cand.ScriptOnly = *in.ScriptOnly
	}
	if in.ScriptCmd != nil {
		cand.ScriptCmd = strings.TrimSpace(*in.ScriptCmd)
	}
	if in.NotifyOn != nil {
		cand.NotifyOn = strings.TrimSpace(*in.NotifyOn)
	}
	if in.NotifyLevel != nil {
		cand.NotifyLevel = strings.TrimSpace(*in.NotifyLevel)
	}
	if in.JitterSec != nil {
		cand.JitterSec = normalizeJitterSec(*in.JitterSec)
	}
	// 用户重新启用或修改了脚本/指令配置时，自动清零连续失败退避冷却以便立刻生效
	if (!cur.Enabled && cand.Enabled) || in.ScriptCmd != nil || in.PrecheckCmd != nil || in.Prompt != nil {
		cand.ConsecutiveFailures = 0
		cand.CooldownUntil = 0
	}
	if cand.SessionMode == "new_session" {
		cand.SessionID = ""
	}

	now := m.nowFn().In(m.loc)
	cand.UpdatedAt = now.UnixMilli()
	if err := m.validateAndNormalize(cand, now); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	m.tasks[id] = cand
	if err := m.saveLocked(); err != nil {
		m.tasks[id] = cur
		m.mu.Unlock()
		return nil, fmt.Errorf("保存自动化任务失败: %w", err)
	}
	var clearSIDs []string
	if cur.Enabled && !cand.Enabled {
		clearSIDs = m.collectUnboundSessionIDsLocked(cand.SessionID, cand.LastSessionID)
	}
	res := cloneAutomationTask(cand)
	m.mu.Unlock()
	for _, sid := range clearSIDs {
		m.clearSessionAlarmPrefix(sid)
	}
	m.notifyChanged("updated", id)
	return res, nil
}

func (m *AutomationManager) Delete(id string) error {
	m.mu.Lock()
	prev, ok := m.tasks[id]
	if !ok {
		m.mu.Unlock()
		return fmt.Errorf("自动化任务不存在: %s", id)
	}
	delete(m.tasks, id)
	if err := m.saveLocked(); err != nil {
		m.tasks[id] = prev
		m.mu.Unlock()
		return fmt.Errorf("删除自动化任务失败: %w", err)
	}
	clearSIDs := m.collectUnboundSessionIDsLocked(prev.SessionID, prev.LastSessionID)
	np := m.notepad
	m.mu.Unlock()

	if np != nil {
		_ = np.ClearJob(id)
	}
	for _, sid := range clearSIDs {
		m.clearSessionAlarmPrefix(sid)
	}
	m.notifyChanged("deleted", id)
	return nil
}

// notifyChanged 向所有在线客户端广播自动化列表变更事件，实时刷新角标与弹窗
func (m *AutomationManager) notifyChanged(action, taskID string) {
	if ep, ok := m.brain.(EventPublisher); ok {
		ep.PublishEvent("automations.changed", map[string]any{
			"action": action,
			"taskId": taskID,
		})
	}
}

// collectUnboundSessionIDsLocked 返回传入会话 ID 中不再被任何启用中自动化任务绑定的去重集合
func (m *AutomationManager) collectUnboundSessionIDsLocked(candidates ...string) []string {
	bound := make(map[string]bool)
	for _, t := range m.tasks {
		if t == nil || !t.Enabled {
			continue
		}
		if s := strings.TrimSpace(t.SessionID); s != "" {
			bound[s] = true
		}
		if s := strings.TrimSpace(t.LastSessionID); s != "" {
			bound[s] = true
		}
	}
	seen := make(map[string]bool)
	var out []string
	for _, raw := range candidates {
		sid := strings.TrimSpace(raw)
		if sid == "" || seen[sid] || bound[sid] {
			continue
		}
		seen[sid] = true
		out = append(out, sid)
	}
	return out
}

// clearSessionAlarmPrefix 自动化任务删除、暂停或单次执行完毕自动停用后，自动摘除对应会话标题开头的「⏰ 」前缀
func (m *AutomationManager) clearSessionAlarmPrefix(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || m.brain == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sess, err := m.brain.GetSession(ctx, sid)
	if err != nil || sess == nil {
		return
	}
	if !strings.HasPrefix(sess.Title, "⏰ ") {
		return
	}
	cleaned := strings.TrimSpace(strings.TrimPrefix(sess.Title, "⏰ "))
	if cleaned == "" {
		return
	}
	if err := m.brain.UpdateSession(ctx, sid, &cleaned, nil, nil, nil); err != nil {
		log.Printf("摘除自动化会话闹钟前缀失败 (%s): %v", sid, err)
	}
}

// Start 启动云端 24/7 定时扫描循环，每 15 秒检查到期任务
func (m *AutomationManager) Start(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	log.Printf("云端自动化调度器已启动（时区: %s，已加载 %d 条任务）", m.loc.String(), len(m.tasks))
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.tickDueTasks()
		}
	}
}

func (m *AutomationManager) tickDueTasks() {
	now := m.nowFn().In(m.loc)
	nowMs := now.UnixMilli()

	var dueIDs []string
	m.mu.Lock()
	dirty := false
	for id, t := range m.tasks {
		if !t.Enabled || t.NextRunAt <= 0 || nowMs < t.NextRunAt {
			continue
		}
		if m.running[id] {
			continue
		}
		// 连续失败冷却期内跳过本次定时调度（防故障告警轰炸），并平滑推算冷却后的下一次计划时间
		if t.CooldownUntil > 0 && nowMs < t.CooldownUntil {
			if t.ScheduleKind != "once" {
				cdTime := time.UnixMilli(t.CooldownUntil).In(m.loc)
				if next, err := m.computeNextRunWithJitter(t, cdTime); err == nil {
					t.NextRunAt = next.UnixMilli()
				}
			} else {
				t.NextRunAt = t.CooldownUntil
			}
			dirty = true
			continue
		}
		// 立即推进下一次触发时间，避免重复派发
		if t.ScheduleKind == "once" {
			t.Enabled = false
			t.NextRunAt = 0
		} else if next, err := m.computeNextRunWithJitter(t, now.Add(time.Second)); err == nil {
			t.NextRunAt = next.UnixMilli()
		} else {
			t.Enabled = false
			t.NextRunAt = 0
			t.LastStatus = "error"
			t.LastError = err.Error()
		}
		dirty = true
		dueIDs = append(dueIDs, id)
	}
	if dirty {
		_ = m.saveLocked()
	}
	m.mu.Unlock()

	for _, id := range dueIDs {
		go func(tid string) {
			if _, _, err := m.RunNow(context.Background(), tid, "schedule"); err != nil {
				log.Printf("定时自动化任务 %s 派发失败: %v", tid, err)
			}
		}(id)
	}
}

type autoScriptEnvKey struct{}

type autoScriptEnv struct {
	TaskID      string
	TaskName    string
	NotepadPath string
}

func (m *AutomationManager) withScriptEnv(ctx context.Context, snap *AutomationTask) context.Context {
	npPath := ""
	if m.notepad != nil {
		npPath = m.notepad.filePath
	}
	return context.WithValue(ctx, autoScriptEnvKey{}, autoScriptEnv{
		TaskID:      snap.ID,
		TaskName:    snap.Name,
		NotepadPath: npPath,
	})
}

// deliverScriptNotice 将纯脚本直投任务的有效输出或异常直接写入系统待办与通知（自动同步邮件），0-Token 不启动 AI。
func (m *AutomationManager) deliverScriptNotice(snap *AutomationTask, title, detail, level string) {
	m.mu.Lock()
	todos := m.todos
	m.mu.Unlock()
	if todos == nil {
		log.Printf("[automation:script-only] 任务 %s (%s) 触发通知 [%s]: %s | %s", snap.Name, snap.ID, level, title, detail)
		return
	}
	kind := "notice"
	src := fmt.Sprintf("自动化(纯脚本): %s", snap.Name)
	safeTitle := truncatePrecheckRunes(strings.TrimSpace(title), 24)
	safeDetail := truncatePrecheckRunes(strings.TrimSpace(detail), 150)
	if safeTitle == "" {
		safeTitle = truncatePrecheckRunes(snap.Name, 24)
	}
	in := TodoInput{
		Kind:     &kind,
		Title:    &safeTitle,
		Detail:   &safeDetail,
		Priority: &level,
		Source:   &src,
	}
	if strings.TrimSpace(snap.OriginSessionID) != "" {
		origin := strings.TrimSpace(snap.OriginSessionID)
		in.OriginSessionID = &origin
	}
	if _, _, err := todos.Create(in); err != nil {
		log.Printf("[automation:script-only] 投递系统通知失败 (%s): %v", snap.ID, err)
	}
}

// runScriptOnly 执行 0-Token 纯脚本直投任务，全程不创建会话、不拉起 agy 进程。
func (m *AutomationManager) runScriptOnly(ctx context.Context, snap *AutomationTask, runID, trigger string, startedAt time.Time) (string, *AutomationTask, error) {
	cmdStr := strings.TrimSpace(snap.ScriptCmd)
	if cmdStr == "" {
		cmdStr = strings.TrimSpace(snap.PrecheckCmd)
	}
	if cmdStr == "" {
		return "", nil, errors.New("纯脚本任务未配置可执行命令")
	}

	pTimeout := time.Duration(normalizePrecheckTimeout(snap.PrecheckTimeoutSec)) * time.Second
	pctx, pcancel := context.WithTimeout(m.withScriptEnv(ctx, snap), pTimeout)
	runner := m.precheckRunner
	if runner == nil {
		runner = runPrecheckShell
	}
	pOut, pErrStr, pCode, pErr := runner(pctx, cmdStr)
	pcancel()

	finishedAt := m.nowFn().In(m.loc).UnixMilli()
	trimmedOut := strings.TrimSpace(pOut)
	firstLine := firstNonEmptyLine(trimmedOut)
	notifyOn, _ := normalizeNotifyOn(snap.NotifyOn)
	notifyLevel, _ := normalizeNotifyLevel(snap.NotifyLevel)

	if pErr == nil && pCode == 0 {
		isIdle := trimmedOut == "" || strings.HasPrefix(firstLine, "PRECHECK_OK_IDLE") || strings.HasPrefix(firstLine, "SCRIPT_OK_SILENT")
		note := firstLine
		if strings.HasPrefix(firstLine, "PRECHECK_OK_IDLE") {
			note = strings.TrimSpace(strings.TrimPrefix(firstLine, "PRECHECK_OK_IDLE"))
			if note == "" {
				note = "纯脚本核验空闲"
			}
		} else if strings.HasPrefix(firstLine, "SCRIPT_OK_SILENT") {
			note = strings.TrimSpace(strings.TrimPrefix(firstLine, "SCRIPT_OK_SILENT"))
			if note == "" {
				note = "纯脚本执行完成（静默）"
			}
		} else if strings.HasPrefix(firstLine, "PRECHECK_TRIGGER") {
			note = strings.TrimSpace(strings.TrimPrefix(firstLine, "PRECHECK_TRIGGER"))
			if note == "" {
				note = "纯脚本命中触发"
			}
		}
		if note == "" {
			note = "纯脚本执行完成（无输出）"
		}
		note = truncatePrecheckRunes(note, 180)

		runRec := AutomationRun{
			ID:         runID,
			Trigger:    trigger,
			Status:     "ok",
			Note:       note,
			StartedAt:  startedAt.UnixMilli(),
			FinishedAt: finishedAt,
		}
		m.mu.Lock()
		var outTask *AutomationTask
		if cur, exists := m.tasks[snap.ID]; exists {
			cur.LastRunAt = startedAt.UnixMilli()
			cur.LastStatus = "ok"
			cur.LastError = ""
			cur.LastPrecheckAt = finishedAt
			cur.LastPrecheckNote = note
			if isIdle {
				cur.LastPrecheckStatus = "idle"
				cur.PrecheckSkipCount++
			} else {
				cur.LastPrecheckStatus = "triggered"
			}
			cur.LastPrecheckErrorWakeAt = 0
			cur.RunCount++
			recordRunOutcomeLocked(cur, finishedAt, true)
			cur.RecentRuns = append([]AutomationRun{runRec}, cur.RecentRuns...)
			if len(cur.RecentRuns) > 10 {
				cur.RecentRuns = cur.RecentRuns[:10]
			}
			cur.UpdatedAt = finishedAt
			_ = m.saveLocked()
			outTask = cloneAutomationTask(cur)
		}
		m.mu.Unlock()

		shouldNotify := notifyOn == "always" || (notifyOn == "output" && !isIdle)
		if shouldNotify {
			detail := trimmedOut
			if strings.HasPrefix(firstLine, "PRECHECK_TRIGGER") {
				lines := strings.SplitN(trimmedOut, "\n", 2)
				head := strings.TrimSpace(strings.TrimPrefix(lines[0], "PRECHECK_TRIGGER"))
				if len(lines) == 2 && strings.TrimSpace(lines[1]) != "" {
					if head != "" {
						detail = head + "\n" + strings.TrimSpace(lines[1])
					} else {
						detail = strings.TrimSpace(lines[1])
					}
				} else if head != "" {
					detail = head
				}
			}
			if detail == "" {
				detail = note
			}
			m.deliverScriptNotice(snap, snap.Name, detail, notifyLevel)
		}
		m.notifyChanged("script_ok", snap.ID)
		return "", outTask, nil
	}

	// 纯脚本执行失败：累进连续失败次数并启动指数退避冷却，按配置发送告警通知
	errReason := firstNonEmptyLine(strings.TrimSpace(pErrStr))
	if errReason == "" && firstLine != "" {
		errReason = firstLine
	}
	if errReason == "" && pErr != nil {
		errReason = pErr.Error()
	}
	if errReason == "" {
		errReason = fmt.Sprintf("脚本非零退出 (exit=%d)", pCode)
	}
	errSummary := truncatePrecheckRunes(fmt.Sprintf("exit=%d: %s", pCode, errReason), 180)
	runRec := AutomationRun{
		ID:         runID,
		Trigger:    trigger,
		Status:     "error",
		Error:      errSummary,
		StartedAt:  startedAt.UnixMilli(),
		FinishedAt: finishedAt,
	}

	var failures int
	var outTask *AutomationTask
	m.mu.Lock()
	if cur, exists := m.tasks[snap.ID]; exists {
		cur.LastRunAt = startedAt.UnixMilli()
		cur.LastStatus = "error"
		cur.LastError = errSummary
		cur.LastPrecheckAt = finishedAt
		cur.LastPrecheckStatus = "error"
		cur.LastPrecheckNote = errSummary
		recordRunOutcomeLocked(cur, finishedAt, false)
		failures = cur.ConsecutiveFailures
		cur.RecentRuns = append([]AutomationRun{runRec}, cur.RecentRuns...)
		if len(cur.RecentRuns) > 10 {
			cur.RecentRuns = cur.RecentRuns[:10]
		}
		cur.UpdatedAt = finishedAt
		_ = m.saveLocked()
		outTask = cloneAutomationTask(cur)
	}
	m.mu.Unlock()

	if notifyOn != "never" {
		errLevel := "warn"
		if failures >= 3 {
			errLevel = "urgent"
		}
		detail := fmt.Sprintf("纯脚本执行失败（连续第 %d 次）：%s", failures, errSummary)
		m.deliverScriptNotice(snap, snap.Name+"异常", detail, errLevel)
	}
	m.notifyChanged("script_error", snap.ID)
	return "", outTask, fmt.Errorf("纯脚本任务执行失败: %s", errSummary)
}

// RunNow 立即执行指定自动化任务（支持手动测试与定时触发）
func (m *AutomationManager) RunNow(ctx context.Context, id, trigger string) (string, *AutomationTask, error) {
	if trigger == "" {
		trigger = "manual"
	}

	m.mu.Lock()
	t, ok := m.tasks[id]
	if !ok {
		m.mu.Unlock()
		return "", nil, fmt.Errorf("自动化任务不存在: %s", id)
	}
	if m.running[id] {
		m.mu.Unlock()
		return "", nil, errors.New("该自动化任务正在派发中，请稍候")
	}
	m.running[id] = true
	snap := cloneAutomationTask(t)
	now := m.nowFn().In(m.loc)
	runID := genAutoID("run")
	if snap.PrecheckCmd == "" && !snap.ScriptOnly {
		t.LastRunAt = now.UnixMilli()
		t.LastStatus = "running"
		t.LastError = ""
	}
	m.mu.Unlock()

	var completion <-chan error
	defer func() {
		if completion != nil {
			go m.awaitRun(id, runID, completion)
			return
		}
		m.mu.Lock()
		delete(m.running, id)
		m.mu.Unlock()
	}()

	if snap.ScriptOnly {
		return m.runScriptOnly(ctx, snap, runID, trigger, now)
	}

	// 0. 若配置了 0-Token 前置探针：仅当显式输出 PRECHECK_OK_IDLE 且 exit 0 时跳过唤醒 AI；
	//    命中事件（PRECHECK_TRIGGER）或任何探针失败/超时/缺少成功标记时均唤醒 AI 处理（同错定时 30 分钟冷却防刷屏）。
	var precheckPrefix string
	if snap.PrecheckCmd != "" {
		pTimeout := time.Duration(normalizePrecheckTimeout(snap.PrecheckTimeoutSec)) * time.Second
		pctx, pcancel := context.WithTimeout(m.withScriptEnv(ctx, snap), pTimeout)
		runner := m.precheckRunner
		if runner == nil {
			runner = runPrecheckShell
		}
		pOut, pErrStr, pCode, pErr := runner(pctx, snap.PrecheckCmd)
		pcancel()

		trimmedOut := strings.TrimSpace(pOut)
		firstLine := firstNonEmptyLine(trimmedOut)
		nowMs := m.nowFn().In(m.loc).UnixMilli()

		if pErr == nil && pCode == 0 && strings.HasPrefix(firstLine, "PRECHECK_OK_IDLE") {
			note := strings.TrimSpace(strings.TrimPrefix(firstLine, "PRECHECK_OK_IDLE"))
			if note == "" {
				note = "已核验无新事件"
			}
			m.mu.Lock()
			var outTask *AutomationTask
			if cur, exists := m.tasks[id]; exists {
				cur.LastPrecheckAt = nowMs
				cur.LastPrecheckStatus = "idle"
				cur.LastPrecheckNote = truncatePrecheckRunes(note, 180)
				cur.PrecheckSkipCount++
				cur.LastPrecheckErrorWakeAt = 0
				recordRunOutcomeLocked(cur, nowMs, true)
				cur.UpdatedAt = nowMs
				_ = m.saveLocked()
				outTask = cloneAutomationTask(cur)
			}
			m.mu.Unlock()
			m.notifyChanged("precheck_idle", id)
			return "", outTask, nil
		}

		if pErr == nil && pCode == 0 && strings.HasPrefix(firstLine, "PRECHECK_TRIGGER") {
			note := strings.TrimSpace(strings.TrimPrefix(firstLine, "PRECHECK_TRIGGER"))
			if note == "" {
				note = "命中触发条件"
			}
			m.mu.Lock()
			if cur, exists := m.tasks[id]; exists {
				cur.LastPrecheckAt = nowMs
				cur.LastPrecheckStatus = "triggered"
				cur.LastPrecheckNote = truncatePrecheckRunes(note, 180)
				cur.LastPrecheckErrorWakeAt = 0
				cur.LastRunAt = now.UnixMilli()
				cur.LastStatus = "running"
				cur.LastError = ""
				_ = m.saveLocked()
			}
			m.mu.Unlock()
			precheckPrefix = fmt.Sprintf("[0-Token 探针命中触发]\n%s\n\n", truncatePrecheckRunes(trimmedOut, 2500))
		} else {
			errReason := firstNonEmptyLine(strings.TrimSpace(pErrStr))
			if errReason == "" && firstLine != "" {
				errReason = firstLine
			}
			if errReason == "" && pErr != nil {
				errReason = pErr.Error()
			}
			if errReason == "" {
				errReason = fmt.Sprintf("探针未输出 PRECHECK_OK_IDLE 成功标记 (exit=%d)", pCode)
			}
			note := truncatePrecheckRunes(fmt.Sprintf("exit=%d: %s", pCode, errReason), 180)

			// 定时触发且与上次错误完全一致时，30 分钟冷却期内不重复唤醒 AI 消耗 Token
			const errCooldownMs int64 = 30 * 60 * 1000
			m.mu.Lock()
			skipCooldown := false
			var outTask *AutomationTask
			if cur, exists := m.tasks[id]; exists {
				sameErr := cur.LastPrecheckStatus == "error" && cur.LastPrecheckNote == note
				if trigger == "schedule" && sameErr && cur.LastPrecheckErrorWakeAt > 0 && (nowMs-cur.LastPrecheckErrorWakeAt) < errCooldownMs {
					skipCooldown = true
					cur.LastPrecheckAt = nowMs
					cur.UpdatedAt = nowMs
					_ = m.saveLocked()
					outTask = cloneAutomationTask(cur)
				} else {
					cur.LastPrecheckAt = nowMs
					cur.LastPrecheckStatus = "error"
					cur.LastPrecheckNote = note
					cur.LastPrecheckErrorWakeAt = nowMs
					cur.LastRunAt = now.UnixMilli()
					cur.LastStatus = "running"
					cur.LastError = ""
					_ = m.saveLocked()
				}
			}
			m.mu.Unlock()
			if skipCooldown {
				m.notifyChanged("precheck_error_cooldown", id)
				return "", outTask, nil
			}
			detailOut := truncatePrecheckRunes(strings.TrimSpace(trimmedOut+"\n"+strings.TrimSpace(pErrStr)), 1600)
			precheckPrefix = fmt.Sprintf("[0-Token 探针异常告警，需介入检查或兜底]\n探针状态：%s\n原始输出：\n%s\n\n", note, detailOut)
		}
	}

	runCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()

	var targetSessionID string
	var runErr error

	// 1. 准备或复用目标会话
	if snap.SessionMode == "reuse_session" && snap.SessionID != "" {
		if _, err := m.brain.GetSession(runCtx, snap.SessionID); err != nil {
			runErr = fmt.Errorf("复用指定会话失败: %w", err)
		} else {
			targetSessionID = snap.SessionID
		}
	}
	if targetSessionID == "" && runErr == nil {
		// 激活中的自动化由前端侧边栏实时展示时钟状态图标，不再向会话标题硬编码「⏰ 」前缀
		title := snap.Name
		if snap.SessionMode != "reuse_session" {
			title = fmt.Sprintf("%s · %s", snap.Name, now.Format("01-02 15:04"))
		}
		// 自动化自动新建的后台子会话默认标记为 hidden，避免污染用户左侧会话列表
		// （若任务复用了用户显式绑定的会话，则保持该原会话可见性不变）
		var sess *HubSession
		var err error
		if hiddenBrain, ok := m.brain.(HiddenSessionAdapter); ok {
			sess, err = hiddenBrain.CreateHiddenSession(runCtx, title, snap.NodeID, snap.ProjectDir, snap.Model)
		} else {
			sess, err = m.brain.CreateSession(runCtx, title, snap.NodeID, snap.ProjectDir, snap.Model)
		}
		if err != nil {
			runErr = fmt.Errorf("创建自动化会话失败: %w", err)
		} else {
			targetSessionID = sess.ID
			if snap.OriginSessionID != "" {
				if originBrain, ok := m.brain.(OriginSessionAdapter); ok {
					_ = originBrain.SetSessionOrigin(runCtx, sess.ID, snap.OriginSessionID)
				}
			}
		}
	}

	// 2. 派发 Prompt 到大脑执行
	if runErr == nil {
		triggerLabel := "定时触发"
		if trigger == "manual" {
			triggerLabel = "手动立即运行"
		}
		metaLine := fmt.Sprintf("[执行会话 ID: %s]", targetSessionID)
		if snap.OriginSessionID != "" {
			metaLine = fmt.Sprintf("[执行会话 ID: %s | 派发来源会话 ID: %s]", targetSessionID, snap.OriginSessionID)
		}
		wrappedPrompt := fmt.Sprintf(
			"[云端自动化任务：%s (ID: %s) | %s | %s]\n%s\n\n%s%s",
			snap.Name, snap.ID, triggerLabel, now.Format("2006-01-02 15:04"), metaLine, precheckPrefix, snap.Prompt,
		)
		if starter, ok := m.brain.(turnStarter); ok {
			receipt, err := starter.startTurn(runCtx, targetSessionID, turnRequest{
				text: wrappedPrompt, model: snap.Model, background: true,
			})
			if err != nil {
				runErr = fmt.Errorf("派发自动化指令失败: %w", err)
			} else {
				completion = receipt.done
			}
		} else if err := m.brain.SendPrompt(runCtx, targetSessionID, wrappedPrompt, snap.Model); err != nil {
			runErr = fmt.Errorf("派发自动化指令失败: %w", err)
		}
	}

	finishedAt := m.nowFn().In(m.loc).UnixMilli()
	runRec := AutomationRun{
		ID:         runID,
		Trigger:    trigger,
		Status:     "dispatched",
		SessionID:  targetSessionID,
		StartedAt:  now.UnixMilli(),
		FinishedAt: finishedAt,
	}
	if runErr != nil {
		runRec.Status = "error"
		runRec.Error = runErr.Error()
	} else if completion != nil {
		runRec.Status, runRec.FinishedAt = "running", 0
	}

	// 3. 回写状态与最近 10 条执行历史
	m.mu.Lock()
	cur, stillExists := m.tasks[id]
	var outTask *AutomationTask
	if stillExists {
		cur.LastRunAt = runRec.StartedAt
		cur.LastStatus = runRec.Status
		cur.LastError = runRec.Error
		if targetSessionID != "" {
			cur.LastSessionID = targetSessionID
			if cur.SessionMode == "reuse_session" {
				cur.SessionID = targetSessionID
			}
		}
		if runErr == nil {
			cur.RunCount++
			if completion == nil {
				recordRunOutcomeLocked(cur, finishedAt, true)
			}
		} else {
			recordRunOutcomeLocked(cur, finishedAt, false)
		}
		cur.RecentRuns = append([]AutomationRun{runRec}, cur.RecentRuns...)
		if len(cur.RecentRuns) > 10 {
			cur.RecentRuns = cur.RecentRuns[:10]
		}
		cur.UpdatedAt = finishedAt
		_ = m.saveLocked()
		outTask = cloneAutomationTask(cur)
	}
	var clearSIDs []string
	if stillExists && !cur.Enabled {
		clearSIDs = m.collectUnboundSessionIDsLocked(targetSessionID, cur.SessionID, cur.LastSessionID)
	}
	m.mu.Unlock()

	for _, sid := range clearSIDs {
		m.clearSessionAlarmPrefix(sid)
	}
	m.notifyChanged("ran", id)

	if targetSessionID != "" && m.archive != nil {
		go func(sid string) {
			sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer scancel()
			_ = m.archive.SyncSession(sctx, m.brain, sid)
		}(targetSessionID)
	}

	if runErr != nil {
		return targetSessionID, outTask, runErr
	}
	log.Printf("云端自动化任务已触发: %s (%s) -> 会话 %s", snap.Name, trigger, targetSessionID)
	return targetSessionID, outTask, nil
}

// awaitRun 仅接受本次派发对应的执行回执，避免主会话后续消息或并发任务串单。
func (m *AutomationManager) awaitRun(id, runID string, completion <-chan error) {
	err, ok := <-completion
	if !ok {
		err = errors.New("执行通道关闭，未收到本轮终态")
	}
	m.mu.Lock()
	delete(m.running, id)
	t := m.tasks[id]
	if t == nil || len(t.RecentRuns) == 0 || t.RecentRuns[0].ID != runID {
		m.mu.Unlock()
		return
	}
	r := &t.RecentRuns[0]
	r.FinishedAt = m.nowFn().UnixMilli()
	r.Status = "ok"
	if err != nil {
		r.Status, r.Error = "error", err.Error()
		if errors.Is(err, context.Canceled) {
			r.Error = "本轮执行已中断"
		}
		recordRunOutcomeLocked(t, r.FinishedAt, false)
	} else {
		recordRunOutcomeLocked(t, r.FinishedAt, true)
	}
	t.LastStatus, t.LastError, t.UpdatedAt = r.Status, r.Error, r.FinishedAt
	if err := m.saveLocked(); err != nil {
		log.Printf("自动化 %s 执行终态保存失败: %v", id, err)
	}
	m.mu.Unlock()
	m.notifyChanged("finished", id)
}

// ResolveOriginSessionID 根据某次自动化执行产生的子会话 ID，反查派发该自动化任务的主会话 ID
// （先查活跃自动化任务，若临时任务已收尾自删则回退读取子会话自身持久化的 OriginSessionID）
func (m *AutomationManager) ResolveOriginSessionID(runSessionID string) string {
	sid := strings.TrimSpace(runSessionID)
	if sid == "" {
		return ""
	}
	m.mu.Lock()
	for _, t := range m.tasks {
		if t.OriginSessionID == "" {
			continue
		}
		if t.LastSessionID == sid || t.SessionID == sid {
			origin := t.OriginSessionID
			m.mu.Unlock()
			return origin
		}
		for _, r := range t.RecentRuns {
			if r.SessionID == sid {
				origin := t.OriginSessionID
				m.mu.Unlock()
				return origin
			}
		}
	}
	brain := m.brain
	m.mu.Unlock()
	if brain != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if sess, err := brain.GetSession(ctx, sid); err == nil && sess != nil {
			return strings.TrimSpace(sess.OriginSessionID)
		}
	}
	return ""
}

func normalizePrecheckTimeout(sec int) int {
	if sec <= 0 {
		return 25
	}
	if sec < 5 {
		return 5
	}
	if sec > 60 {
		return 60
	}
	return sec
}

func firstNonEmptyLine(s string) string {
	for _, ln := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(ln); t != "" {
			return t
		}
	}
	return ""
}

func truncatePrecheckRunes(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes]) + "…"
}

type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.buf.Len() < l.max {
		rem := l.max - l.buf.Len()
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

// runPrecheckShell 在云端本机执行 0-Token 前置探针或纯脚本直投命令（限时与限流输出，避免阻塞）
func runPrecheckShell(ctx context.Context, cmdStr string) (string, string, int, error) {
	cmd := exec.CommandContext(ctx, "bash", "-lc", cmdStr)
	if st, err := os.Stat("/opt/remote-agent-hub/workspace"); err == nil && st.IsDir() {
		cmd.Dir = "/opt/remote-agent-hub/workspace"
	}
	if envMeta, ok := ctx.Value(autoScriptEnvKey{}).(autoScriptEnv); ok {
		env := append(os.Environ(),
			"LINK_AUTO_TASK_ID="+envMeta.TaskID,
			"LINK_AUTO_TASK_NAME="+envMeta.TaskName,
		)
		if envMeta.NotepadPath != "" {
			env = append(env, "LINK_AUTO_NOTEPAD_PATH="+envMeta.NotepadPath)
		}
		cmd.Env = env
	}
	stdout := &limitedBuffer{max: 8192}
	stderr := &limitedBuffer{max: 4096}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return stdout.buf.String(), stderr.buf.String(), exitCode, err
}
