package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeAutoBrain struct {
	sessions map[string]*HubSession
	sent     []struct {
		id   string
		text string
	}
	events []string
}

func (f *fakeAutoBrain) Name() string                                                     { return "fake" }
func (f *fakeAutoBrain) ListModels(ctx context.Context) ([]HubModel, error)               { return nil, nil }
func (f *fakeAutoBrain) ListSessions(ctx context.Context) ([]HubSession, error)           { return nil, nil }
func (f *fakeAutoBrain) GetMessages(ctx context.Context, id string) ([]HubMessage, error) { return nil, nil }
func (f *fakeAutoBrain) UpdateSession(ctx context.Context, id string, title, nodeID, projectDir *string, model *ModelRef) error {
	if s, ok := f.sessions[id]; ok && title != nil {
		s.Title = *title
	}
	return nil
}
func (f *fakeAutoBrain) PublishEvent(evType string, data map[string]any) {
	act, _ := data["action"].(string)
	f.events = append(f.events, evType+":"+act)
}
func (f *fakeAutoBrain) SetSessionArchived(ctx context.Context, id string, archived bool) error {
	return nil
}
func (f *fakeAutoBrain) DeleteSession(ctx context.Context, id string) error { return nil }
func (f *fakeAutoBrain) Interrupt(ctx context.Context, id string) error     { return nil }
func (f *fakeAutoBrain) StreamEvents(ctx context.Context, w io.Writer, flusher func()) error {
	return nil
}
func (f *fakeAutoBrain) GetSession(ctx context.Context, id string) (*HubSession, error) {
	s, ok := f.sessions[id]
	if !ok {
		return nil, context.DeadlineExceeded
	}
	return s, nil
}
func (f *fakeAutoBrain) CreateSession(ctx context.Context, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error) {
	if f.sessions == nil {
		f.sessions = make(map[string]*HubSession)
	}
	id := genAutoID("sess")
	s := &HubSession{ID: id, Title: title, NodeID: nodeID, ProjectDir: projectDir, Model: model}
	f.sessions[id] = s
	return s, nil
}
func (f *fakeAutoBrain) CreateHiddenSession(ctx context.Context, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error) {
	s, err := f.CreateSession(ctx, title, nodeID, projectDir, model)
	if err != nil {
		return nil, err
	}
	s.Hidden = true
	return s, nil
}
func (f *fakeAutoBrain) SetSessionHidden(ctx context.Context, id string, hidden bool) error {
	s, ok := f.sessions[id]
	if !ok {
		return context.DeadlineExceeded
	}
	s.Hidden = hidden
	return nil
}
func (f *fakeAutoBrain) SetSessionOrigin(ctx context.Context, id, originSessionID string) error {
	s, ok := f.sessions[id]
	if !ok {
		return context.DeadlineExceeded
	}
	s.OriginSessionID = originSessionID
	return nil
}
func (f *fakeAutoBrain) SendPrompt(ctx context.Context, id, text string, model *ModelRef) error {
	f.sent = append(f.sent, struct {
		id   string
		text string
	}{id: id, text: text})
	return nil
}

func TestComputeNextRun_AllSchedules(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	// 2026-12-08 周二 10:15
	base := time.Date(2026, 12, 8, 10, 15, 0, 0, loc)

	// 1. daily（今天已过 09:00 -> 明天 09:00）
	next, err := ComputeNextRun(&AutomationTask{ScheduleKind: "daily", TimeOfDay: "09:00"}, base, loc)
	if err != nil {
		t.Fatalf("daily failed: %v", err)
	}
	if want := time.Date(2026, 12, 9, 9, 0, 0, 0, loc); !next.Equal(want) {
		t.Fatalf("daily got %v, want %v", next, want)
	}

	// 2. weekly（仅周一和周四 14:30 -> 下一次是周四 2026-12-10 14:30）
	next, err = ComputeNextRun(&AutomationTask{ScheduleKind: "weekly", TimeOfDay: "14:30", Weekdays: []int{1, 4}}, base, loc)
	if err != nil {
		t.Fatalf("weekly failed: %v", err)
	}
	if want := time.Date(2026, 12, 10, 14, 30, 0, 0, loc); !next.Equal(want) {
		t.Fatalf("weekly got %v, want %v", next, want)
	}

	// 3. interval（每 30 分钟）
	next, err = ComputeNextRun(&AutomationTask{ScheduleKind: "interval", IntervalMins: 30}, base, loc)
	if err != nil {
		t.Fatalf("interval failed: %v", err)
	}
	if want := time.Date(2026, 12, 8, 10, 45, 0, 0, loc); !next.Equal(want) {
		t.Fatalf("interval got %v, want %v", next, want)
	}

	// 4. cron（每小时第 30 分：30 * * * * -> 10:30）
	next, err = ComputeNextRun(&AutomationTask{ScheduleKind: "cron", CronExpr: "30 * * * *"}, base, loc)
	if err != nil {
		t.Fatalf("cron failed: %v", err)
	}
	if want := time.Date(2026, 12, 8, 10, 30, 0, 0, loc); !next.Equal(want) {
		t.Fatalf("cron got %v, want %v", next, want)
	}

	// 5. 非法 cron 应明确报错
	if _, err := ComputeNextRun(&AutomationTask{ScheduleKind: "cron", CronExpr: "bad cron"}, base, loc); err == nil {
		t.Fatalf("expected error for invalid cron expression")
	}
}

func TestAutomationManager_CRUDAndRun(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "hub-automations.json")
	brain := &fakeAutoBrain{}
	mgr, err := NewAutomationManager(storePath, brain, nil, nil)
	if err != nil {
		t.Fatalf("NewAutomationManager failed: %v", err)
	}

	name := "每日巡检"
	node := "mac"
	proj := "/tmp/demo"
	prompt := "检查服务状态"
	kind := "daily"
	tod := "09:00"
	mode := "reuse_session"
	task, err := mgr.Create(AutomationInput{
		Name: &name, NodeID: &node, ProjectDir: &proj, Prompt: &prompt,
		ScheduleKind: &kind, TimeOfDay: &tod, SessionMode: &mode,
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if !task.Enabled || task.NextRunAt <= 0 {
		t.Fatalf("created task should be enabled with NextRunAt > 0: %+v", task)
	}

	// 第一次手动运行创建固定会话，第二次复用同一会话
	sid1, updated1, err := mgr.RunNow(context.Background(), task.ID, "manual")
	if err != nil || sid1 == "" {
		t.Fatalf("RunNow #1 failed: %v", err)
	}
	sid2, updated2, err := mgr.RunNow(context.Background(), task.ID, "manual")
	if err != nil {
		t.Fatalf("RunNow #2 failed: %v", err)
	}
	if sid1 != sid2 {
		t.Fatalf("reuse_session 应复用会话，got %s vs %s", sid1, sid2)
	}
	if updated1.RunCount != 1 || updated2.RunCount != 2 || len(updated2.RecentRuns) != 2 {
		t.Fatalf("unexpected run stats: %+v", updated2)
	}

	// 重新加载验证 JSON 持久化
	mgr2, err := NewAutomationManager(storePath, brain, nil, nil)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	list := mgr2.List()
	if len(list) != 1 || list[0].SessionID != sid1 || list[0].RunCount != 2 {
		t.Fatalf("reloaded task mismatch: %+v", list)
	}
}

func TestAutomationManager_BindExistingSessionID(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "hub-automations.json")
	brain := &fakeAutoBrain{sessions: map[string]*HubSession{}}
	existing, err := brain.CreateSession(context.Background(), "原压测会话", "mac", "/tmp/bench", nil)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	mgr, err := NewAutomationManager(storePath, brain, nil, nil)
	if err != nil {
		t.Fatalf("NewAutomationManager failed: %v", err)
	}

	name := "910B压测延迟巡检"
	prompt := "检查容器内压测是否完成"
	kind := "interval"
	iv := 30
	sid := existing.ID
	task, err := mgr.Create(AutomationInput{
		Name:         &name,
		Prompt:       &prompt,
		ScheduleKind: &kind,
		IntervalMins: &iv,
		SessionID:    &sid,
	})
	if err != nil {
		t.Fatalf("Create with SessionID failed: %v", err)
	}
	if task.SessionMode != "reuse_session" || task.SessionID != existing.ID {
		t.Fatalf("期望自动绑定为 reuse_session + %s，实际 mode=%s sid=%s", existing.ID, task.SessionMode, task.SessionID)
	}

	gotSID, ran, err := mgr.RunNow(context.Background(), task.ID, "manual")
	if err != nil {
		t.Fatalf("RunNow failed: %v", err)
	}
	if gotSID != existing.ID || ran.LastSessionID != existing.ID || len(brain.sessions) != 1 {
		t.Fatalf("期望直接复用到原会话 %s，实际 gotSID=%s LastSessionID=%s sessions=%d", existing.ID, gotSID, ran.LastSessionID, len(brain.sessions))
	}
}

func TestAutomationManager_ClearsAlarmPrefixAndPublishesEvents(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "hub-automations.json")
	brain := &fakeAutoBrain{sessions: map[string]*HubSession{}}
	mgr, err := NewAutomationManager(storePath, brain, nil, nil)
	if err != nil {
		t.Fatalf("NewAutomationManager failed: %v", err)
	}

	name := "BW1000 模型下载巡检"
	prompt := "检查下载进度"
	kind := "interval"
	iv := 30
	mode := "reuse_session"
	task, err := mgr.Create(AutomationInput{
		Name:         &name,
		Prompt:       &prompt,
		ScheduleKind: &kind,
		IntervalMins: &iv,
		SessionMode:  &mode,
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	sid, _, err := mgr.RunNow(context.Background(), task.ID, "schedule")
	if err != nil {
		t.Fatalf("RunNow failed: %v", err)
	}
	if brain.sessions[sid].Title != "BW1000 模型下载巡检" {
		t.Fatalf("新建自动化会话应保持干净标题（由前端渲染实时时钟图标），实际 %q", brain.sessions[sid].Title)
	}

	// 兼容旧历史遗留的「⏰ 」标题前缀：删除自动化任务后仍应自动摘除
	brain.sessions[sid].Title = "⏰ BW1000 模型下载巡检"
	if err := mgr.Delete(task.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if brain.sessions[sid].Title != "BW1000 模型下载巡检" {
		t.Fatalf("删除自动化后未摘除历史遗留闹钟前缀，实际 %q", brain.sessions[sid].Title)
	}
	wantEvents := []string{"automations.changed:created", "automations.changed:ran", "automations.changed:deleted"}
	if len(brain.events) != len(wantEvents) {
		t.Fatalf("事件广播数量不符: got %v want %v", brain.events, wantEvents)
	}
	for i, w := range wantEvents {
		if brain.events[i] != w {
			t.Fatalf("事件[%d] = %q, want %q", i, brain.events[i], w)
		}
	}
}

func TestAutomationManager_ReloadPreservesIntervalNextRun(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "hub-automations.json")
	brain := &fakeAutoBrain{sessions: map[string]*HubSession{}}
	loc := time.FixedZone("CST", 8*3600)
	t0 := time.Date(2026, 12, 9, 0, 30, 0, 0, loc)

	mgr, err := NewAutomationManager(storePath, brain, nil, nil)
	if err != nil {
		t.Fatalf("NewAutomationManager failed: %v", err)
	}
	mgr.nowFn = func() time.Time { return t0 }

	name := "BW1000巡检"
	prompt := "检查进度"
	kind := "interval"
	iv := 30
	task, err := mgr.Create(AutomationInput{
		Name:         &name,
		Prompt:       &prompt,
		ScheduleKind: &kind,
		IntervalMins: &iv,
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	wantNext := t0.Add(30 * time.Minute).UnixMilli()
	if task.NextRunAt != wantNext {
		t.Fatalf("初始 NextRunAt = %d, want %d", task.NextRunAt, wantNext)
	}

	// 模拟 9 分钟后服务热更新重启，interval 任务应保持原定 01:00 触发，不得顺延至 01:09
	mgr2, err := NewAutomationManager(storePath, brain, nil, nil)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	list := mgr2.List()
	if len(list) != 1 || list[0].NextRunAt != wantNext {
		t.Fatalf("重启后 NextRunAt 被篡改: got %d, want %d", list[0].NextRunAt, wantNext)
	}
}

func TestAutomationManager_NewSessionCreatesHiddenSession(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "hub-automations.json")
	brain := &fakeAutoBrain{sessions: map[string]*HubSession{}}
	mgr, err := NewAutomationManager(storePath, brain, nil, nil)
	if err != nil {
		t.Fatalf("NewAutomationManager failed: %v", err)
	}

	// 1. new_session 模式自动创建的会话应为后台隐藏会话，不污染左侧对话栏
	name := "后台习惯观察"
	prompt := "只读扫描增量聊天记录"
	kind := "daily"
	tod := "09:30"
	mode := "new_session"
	task, err := mgr.Create(AutomationInput{
		Name:         &name,
		Prompt:       &prompt,
		ScheduleKind: &kind,
		TimeOfDay:    &tod,
		SessionMode:  &mode,
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	sid1, _, err := mgr.RunNow(context.Background(), task.ID, "schedule")
	if err != nil {
		t.Fatalf("RunNow failed: %v", err)
	}
	created, ok := brain.sessions[sid1]
	if !ok {
		t.Fatalf("未找到自动化新建会话 %s", sid1)
	}
	if !created.Hidden {
		t.Fatalf("new_session 自动化创建的会话应标记 Hidden=true，实际为 false")
	}

	// 验证可通过自动化子会话 ID 反查回派发主会话 ID
	mainHQ := "agy_main_hq_001"
	if _, err := mgr.Update(task.ID, AutomationInput{OriginSessionID: &mainHQ}); err != nil {
		t.Fatalf("Update OriginSessionID failed: %v", err)
	}
	if gotOrigin := mgr.ResolveOriginSessionID(sid1); gotOrigin != mainHQ {
		t.Fatalf("ResolveOriginSessionID(%s) = %q, want %q", sid1, gotOrigin, mainHQ)
	}

	// 2. reuse_session 复用用户已存在的可见会话时，应保持原会话可见（Hidden=false）
	userSess, _ := brain.CreateSession(context.Background(), "我的主会话", "cloud", "/tmp", nil)
	name2 := "复用主会话汇报"
	mode2 := "reuse_session"
	sid2 := userSess.ID
	task2, err := mgr.Create(AutomationInput{
		Name:         &name2,
		Prompt:       &prompt,
		ScheduleKind: &kind,
		TimeOfDay:    &tod,
		SessionMode:  &mode2,
		SessionID:    &sid2,
	})
	if err != nil {
		t.Fatalf("Create task2 failed: %v", err)
	}
	gotSID2, _, err := mgr.RunNow(context.Background(), task2.ID, "schedule")
	if err != nil {
		t.Fatalf("RunNow task2 failed: %v", err)
	}
	if gotSID2 != userSess.ID {
		t.Fatalf("应复用原会话 %s，实际为 %s", userSess.ID, gotSID2)
	}
	if userSess.Hidden {
		t.Fatalf("复用用户已有可见会话不应改为 Hidden=true")
	}

	// 3. 带 OriginSessionID 的临时后台任务在跑完并自删后，仍能通过子会话自身持久化字段反查回原主会话
	name3 := "临时守望自删回溯"
	mode3 := "new_session"
	task3, err := mgr.Create(AutomationInput{
		Name:            &name3,
		Prompt:          &prompt,
		ScheduleKind:    &kind,
		TimeOfDay:       &tod,
		SessionMode:     &mode3,
		OriginSessionID: &mainHQ,
	})
	if err != nil {
		t.Fatalf("Create task3 failed: %v", err)
	}
	sid3, _, err := mgr.RunNow(context.Background(), task3.ID, "schedule")
	if err != nil {
		t.Fatalf("RunNow task3 failed: %v", err)
	}
	if err := mgr.Delete(task3.ID); err != nil {
		t.Fatalf("Delete task3 failed: %v", err)
	}
	if gotOrigin := mgr.ResolveOriginSessionID(sid3); gotOrigin != mainHQ {
		t.Fatalf("任务删除后 ResolveOriginSessionID(%s) = %q, want %q", sid3, gotOrigin, mainHQ)
	}
}

func TestAutomationManager_PrecheckZeroTokenAndCooldown(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "hub-automations.json")
	brain := &fakeAutoBrain{sessions: map[string]*HubSession{}}
	loc := time.FixedZone("CST", 8*3600)
	curTime := time.Date(2026, 12, 12, 10, 0, 0, 0, loc)

	mgr, err := NewAutomationManager(storePath, brain, nil, nil)
	if err != nil {
		t.Fatalf("NewAutomationManager failed: %v", err)
	}
	mgr.nowFn = func() time.Time { return curTime }

	name := "TokenHub 审批探针"
	prompt := "审批并提醒异常"
	kind := "cron"
	expr := "*/3 9-20 * * 1-5"
	pre := "python3 probes/tokenhub_pending_probe.py"
	task, err := mgr.Create(AutomationInput{
		Name:         &name,
		Prompt:       &prompt,
		ScheduleKind: &kind,
		CronExpr:     &expr,
		PrecheckCmd:  &pre,
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}

	// 1. 探针显式返回 PRECHECK_OK_IDLE -> 0-Token 跳过，不创建会话、不发 prompt
	mgr.precheckRunner = func(ctx context.Context, cmd string) (string, string, int, error) {
		return "PRECHECK_OK_IDLE pending_count=0\n", "", 0, nil
	}
	sid, updated, err := mgr.RunNow(context.Background(), task.ID, "schedule")
	if err != nil {
		t.Fatalf("idle RunNow failed: %v", err)
	}
	if sid != "" || len(brain.sent) != 0 {
		t.Fatalf("PRECHECK_OK_IDLE 不应唤醒 AI: sid=%q sent=%d", sid, len(brain.sent))
	}
	if updated.PrecheckSkipCount != 1 || updated.LastPrecheckStatus != "idle" {
		t.Fatalf("探针跳过计数或状态错误: %+v", updated)
	}

	// 2. 探针返回 PRECHECK_TRIGGER -> 唤醒 AI 并注入探针摘要
	curTime = curTime.Add(3 * time.Minute)
	mgr.precheckRunner = func(ctx context.Context, cmd string) (string, string, int, error) {
		return "PRECHECK_TRIGGER pending_count=1\n[{\"id\":18,\"service_name\":\"测试服务\"}]\n", "", 0, nil
	}
	sid, updated, err = mgr.RunNow(context.Background(), task.ID, "schedule")
	if err != nil || sid == "" || len(brain.sent) != 1 {
		t.Fatalf("PRECHECK_TRIGGER 应唤醒 AI: sid=%q sent=%d err=%v", sid, len(brain.sent), err)
	}
	if !strings.Contains(brain.sent[0].text, "[0-Token 探针命中触发]") || !strings.Contains(brain.sent[0].text, "测试服务") {
		t.Fatalf("探针输出未注入 prompt: %s", brain.sent[0].text)
	}

	// 3. 探针失败（非 0 / 缺少成功标记）-> 首次立即唤醒 AI 告警
	curTime = curTime.Add(3 * time.Minute)
	mgr.precheckRunner = func(ctx context.Context, cmd string) (string, string, int, error) {
		return "", "TokenHub 登录态已过期 (401)", 2, errors.New("exit status 2")
	}
	sid, updated, err = mgr.RunNow(context.Background(), task.ID, "schedule")
	if err != nil || sid == "" || len(brain.sent) != 2 {
		t.Fatalf("探针首次失败应唤醒 AI: sid=%q sent=%d err=%v", sid, len(brain.sent), err)
	}
	if !strings.Contains(brain.sent[1].text, "[0-Token 探针异常告警") || updated.LastPrecheckStatus != "error" {
		t.Fatalf("探针异常提示未注入: %s", brain.sent[1].text)
	}

	// 4. 3 分钟后相同错误再次定时触发 -> 30 分钟冷却期内不重复唤醒 AI 烧 Token
	curTime = curTime.Add(3 * time.Minute)
	sid, _, err = mgr.RunNow(context.Background(), task.ID, "schedule")
	if err != nil || sid != "" || len(brain.sent) != 2 {
		t.Fatalf("相同探针错误在 30 分钟冷却期内不应重复唤醒 AI: sid=%q sent=%d err=%v", sid, len(brain.sent), err)
	}
}
