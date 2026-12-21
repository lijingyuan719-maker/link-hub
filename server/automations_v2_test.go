package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAutomationManager_ScriptOnlyZeroTokenAndTodoNotify(t *testing.T) {
	dir := t.TempDir()
	brain := &fakeAutoBrain{sessions: map[string]*HubSession{}}
	mgr, err := NewAutomationManager(filepath.Join(dir, "hub-automations.json"), brain, nil, nil)
	if err != nil {
		t.Fatalf("NewAutomationManager 失败: %v", err)
	}
	todos, err := NewTodoManager(filepath.Join(dir, "hub-todos.json"), brain)
	if err != nil {
		t.Fatalf("NewTodoManager 失败: %v", err)
	}
	mgr.SetTodos(todos)

	// 1. 纯脚本模式未填脚本命令应报错
	name := "TokenHub 零成本脚本巡检"
	kind := "interval"
	iv := 15
	scriptOnly := true
	if _, err := mgr.Create(AutomationInput{
		Name:         &name,
		ScheduleKind: &kind,
		IntervalMins: &iv,
		ScriptOnly:   &scriptOnly,
	}); err == nil {
		t.Fatalf("未配置 scriptCmd/precheckCmd 时应拒绝创建 scriptOnly 任务")
	}

	// 2. 纯脚本模式允许 Prompt 为空
	cmd := "python3 probes/check_tokenhub.py"
	task, err := mgr.Create(AutomationInput{
		Name:         &name,
		ScheduleKind: &kind,
		IntervalMins: &iv,
		ScriptOnly:   &scriptOnly,
		ScriptCmd:    &cmd,
	})
	if err != nil {
		t.Fatalf("创建 scriptOnly 任务失败: %v", err)
	}

	// 3. 脚本输出 PRECHECK_OK_IDLE -> 0-Token、不建会话、不发通知、计数递增
	mgr.precheckRunner = func(ctx context.Context, c string) (string, string, int, error) {
		return "PRECHECK_OK_IDLE pending=0\n", "", 0, nil
	}
	sid, updated, err := mgr.RunNow(context.Background(), task.ID, "schedule")
	if err != nil {
		t.Fatalf("scriptOnly idle 运行失败: %v", err)
	}
	if sid != "" || len(brain.sent) != 0 || len(brain.sessions) != 0 {
		t.Fatalf("scriptOnly 绝不能创建会话或唤醒 AI: sid=%q sent=%d sessions=%d", sid, len(brain.sent), len(brain.sessions))
	}
	if updated.RunCount != 1 || updated.PrecheckSkipCount != 1 || updated.LastStatus != "ok" {
		t.Fatalf("scriptOnly idle 状态异常: %+v", updated)
	}
	items, _ := todos.List("notice", "", false)
	if len(items) != 0 {
		t.Fatalf("空闲输出不应发通知，实际收到 %d 条", len(items))
	}

	// 4. 脚本输出有效事件 -> 0-Token 直接写入系统通知，仍不拉起 AI
	mgr.precheckRunner = func(ctx context.Context, c string) (string, string, int, error) {
		return "PRECHECK_TRIGGER 发现 2 条待审批申请\n服务: ai-gateway / ocr-svc\n", "", 0, nil
	}
	sid, updated, err = mgr.RunNow(context.Background(), task.ID, "schedule")
	if err != nil {
		t.Fatalf("scriptOnly trigger 运行失败: %v", err)
	}
	if sid != "" || len(brain.sent) != 0 {
		t.Fatalf("scriptOnly 命中后也绝不能唤醒 AI")
	}
	if updated.RunCount != 2 || updated.ConsecutiveFailures != 0 {
		t.Fatalf("scriptOnly trigger 统计异常: %+v", updated)
	}
	items, _ = todos.List("notice", "", false)
	if len(items) != 1 || !strings.Contains(items[0].Detail, "待审批申请") {
		t.Fatalf("应直接写入 1 条系统通知，实际: %+v", items)
	}

	// 5. 脚本非零退出 -> 返回真实错误、累进 ConsecutiveFailures 并下发 warn 告警通知
	mgr.precheckRunner = func(ctx context.Context, c string) (string, string, int, error) {
		return "", "upstream timeout 504", 1, errors.New("exit status 1")
	}
	_, updated, err = mgr.RunNow(context.Background(), task.ID, "schedule")
	if err == nil {
		t.Fatalf("脚本失败时 RunNow 必须返回错误，不得吞错")
	}
	if updated.ConsecutiveFailures != 1 || updated.LastStatus != "error" {
		t.Fatalf("失败计数或状态不符: %+v", updated)
	}
	items, _ = todos.List("notice", "", false)
	if len(items) != 2 {
		t.Fatalf("脚本失败后应追加告警通知，实际共 %d 条", len(items))
	}
}

func TestAutomationManager_JitterAndFailureCooldown(t *testing.T) {
	dir := t.TempDir()
	brain := &fakeAutoBrain{sessions: map[string]*HubSession{}}
	loc := time.FixedZone("CST", 8*3600)
	curTime := time.Date(2026, 12, 21, 9, 55, 0, 0, loc)

	mgr, err := NewAutomationManager(filepath.Join(dir, "hub-automations.json"), brain, nil, nil)
	if err != nil {
		t.Fatalf("NewAutomationManager 失败: %v", err)
	}
	mgr.nowFn = func() time.Time { return curTime }
	mgr.jitterFn = func(maxSec int) int { return 42 }

	name := "整点错峰巡检"
	kind := "cron"
	expr := "0 10 * * *"
	jitter := 120
	scriptOnly := true
	cmd := "echo ok"
	task, err := mgr.Create(AutomationInput{
		Name:         &name,
		ScheduleKind: &kind,
		CronExpr:     &expr,
		JitterSec:    &jitter,
		ScriptOnly:   &scriptOnly,
		ScriptCmd:    &cmd,
	})
	if err != nil {
		t.Fatalf("创建带错峰任务失败: %v", err)
	}
	wantNext := time.Date(2026, 12, 21, 10, 0, 42, 0, loc).UnixMilli()
	if task.NextRunAt != wantNext {
		t.Fatalf("JitterSec 未按预期叠加 42 秒: got %v, want %v", time.UnixMilli(task.NextRunAt).In(loc), time.UnixMilli(wantNext).In(loc))
	}

	// 模拟连续 2 次失败 -> 触发 15 分钟冷却
	mgr.precheckRunner = func(ctx context.Context, c string) (string, string, int, error) {
		return "", "network down", 1, errors.New("exit 1")
	}
	_, u1, _ := mgr.RunNow(context.Background(), task.ID, "schedule")
	if u1.ConsecutiveFailures != 1 || u1.CooldownUntil != 0 {
		t.Fatalf("第 1 次失败不应提前进入冷却: %+v", u1)
	}
	_, u2, _ := mgr.RunNow(context.Background(), task.ID, "schedule")
	wantCooldown := curTime.Add(15 * time.Minute).UnixMilli()
	if u2.ConsecutiveFailures != 2 || u2.CooldownUntil != wantCooldown {
		t.Fatalf("第 2 次连续失败应进入 15 分钟冷却: failures=%d cooldown=%d want=%d", u2.ConsecutiveFailures, u2.CooldownUntil, wantCooldown)
	}

	// 推进到 10:01（已过 NextRunAt 但仍在 10:10 冷却期内），tickDueTasks 必须跳过执行并把 NextRunAt 推迟到冷却之后
	var ranCount int
	mgr.precheckRunner = func(ctx context.Context, c string) (string, string, int, error) {
		ranCount++
		return "PRECHECK_OK_IDLE\n", "", 0, nil
	}
	curTime = time.Date(2026, 12, 21, 10, 1, 0, 0, loc)
	mgr.tickDueTasks()
	time.Sleep(30 * time.Millisecond)
	if ranCount != 0 {
		t.Fatalf("冷却期内 tickDueTasks 不应派发任务，实际执行 %d 次", ranCount)
	}
	afterTick := mgr.List()[0]
	if afterTick.NextRunAt <= u2.CooldownUntil {
		t.Fatalf("冷却跳过后 NextRunAt 应推进至冷却截止之后: next=%d cooldown=%d", afterTick.NextRunAt, u2.CooldownUntil)
	}

	// 手动运行成功应立即清零连续失败计数与冷却
	_, u3, err := mgr.RunNow(context.Background(), task.ID, "manual")
	if err != nil {
		t.Fatalf("恢复后手动运行应成功: %v", err)
	}
	if u3.ConsecutiveFailures != 0 || u3.CooldownUntil != 0 {
		t.Fatalf("执行成功后应清零连续失败与冷却: failures=%d cooldown=%d", u3.ConsecutiveFailures, u3.CooldownUntil)
	}
}

func TestAutomationNotepad_CRUDPersistenceAndCleanup(t *testing.T) {
	dir := t.TempDir()
	brain := &fakeAutoBrain{sessions: map[string]*HubSession{}}
	mgr, err := NewAutomationManager(filepath.Join(dir, "hub-automations.json"), brain, nil, nil)
	if err != nil {
		t.Fatalf("NewAutomationManager 失败: %v", err)
	}
	npPath := filepath.Join(dir, "data", "automation-notepad.json")
	if err := mgr.SetNotepadPath(npPath); err != nil {
		t.Fatalf("SetNotepadPath 失败: %v", err)
	}

	name := "游标巡检"
	kind := "interval"
	iv := 10
	scriptOnly := true
	cmd := "echo PRECHECK_OK_IDLE"
	task, err := mgr.Create(AutomationInput{
		Name: &name, ScheduleKind: &kind, IntervalMins: &iv, ScriptOnly: &scriptOnly, ScriptCmd: &cmd,
	})
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	// Set / Get / List
	if _, err := mgr.Notepad().Set(task.ID, "last_ticket_id", "9042"); err != nil {
		t.Fatalf("Notepad.Set 失败: %v", err)
	}
	entry, found, err := mgr.Notepad().Get(task.ID, "last_ticket_id")
	if err != nil || !found || entry.Value != "9042" {
		t.Fatalf("Notepad.Get 结果异常: entry=%+v found=%v err=%v", entry, found, err)
	}

	// 重新加载验证落盘持久性
	np2, err := NewAutomationNotepad(npPath)
	if err != nil {
		t.Fatalf("重载 Notepad 失败: %v", err)
	}
	entry2, found2, err := np2.Get(task.ID, "last_ticket_id")
	if err != nil || !found2 || entry2.Value != "9042" {
		t.Fatalf("重启重载后游标丢失: entry=%+v found=%v err=%v", entry2, found2, err)
	}

	// Delete 单个键
	deleted, err := mgr.Notepad().Delete(task.ID, "last_ticket_id")
	if err != nil || !deleted {
		t.Fatalf("Notepad.Delete 失败: deleted=%v err=%v", deleted, err)
	}
	if _, ok, _ := mgr.Notepad().Get(task.ID, "last_ticket_id"); ok {
		t.Fatalf("删除后不应再查到游标")
	}

	// 删除自动化任务时同步清理关联游标
	_, _ = mgr.Notepad().Set(task.ID, "cursor_ts", "1797855000")
	if err := mgr.Delete(task.ID); err != nil {
		t.Fatalf("删除任务失败: %v", err)
	}
	listAfter, _ := mgr.Notepad().List(task.ID)
	if len(listAfter) != 0 {
		t.Fatalf("删除自动化任务后应清理关联游标，实际剩余 %d 条", len(listAfter))
	}
}
