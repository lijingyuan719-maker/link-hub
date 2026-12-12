package main

import (
	"path/filepath"
	"testing"
)

func strPtr(s string) *string { return &s }

func TestTodoManager_CRUDNoticeConvertAndPersistence(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "hub-todos.json")
	mgr, err := NewTodoManager(storePath, nil)
	if err != nil {
		t.Fatalf("初始化 TodoManager 失败: %v", err)
	}

	// 1. 创建待办与未读通知
	td, sum, err := mgr.Create(TodoInput{
		Kind:     strPtr("todo"),
		Title:    strPtr("跟进 910B 压测报告交付"),
		Detail:   strPtr("核对 S4 吞吐数据并整理发邮件"),
		Priority: strPtr("high"),
		DueAt:    strPtr("2026-12-12 18:00"),
		Tags:     []string{"压测", "910B"},
		Source:   strPtr("AI 对话"),
	})
	if err != nil {
		t.Fatalf("创建待办失败: %v", err)
	}
	if sum.OpenTodos != 1 || sum.TotalBadge != 1 {
		t.Fatalf("待办汇总不正确: %+v", sum)
	}

	nt, sum, err := mgr.Create(TodoInput{
		Kind:      strPtr("notice"),
		Title:     strPtr("自动化巡检发现磁盘告警"),
		Detail:    strPtr("节点磁盘剩余 8%，请及时清理"),
		Priority:  strPtr("urgent"),
		Source:    strPtr("自动化: 每日巡检"),
		SessionID: strPtr("sess_demo_1"),
	})
	if err != nil {
		t.Fatalf("创建通知失败: %v", err)
	}
	if nt.Read {
		t.Fatalf("新建通知默认应为未读")
	}
	if sum.UnreadNotices != 1 || sum.UrgentActive != 1 || sum.TotalBadge != 2 {
		t.Fatalf("通知汇总不正确: %+v", sum)
	}

	// 2. 通知一键转待办（原通知自动标已读）
	conv, sum, err := mgr.ConvertNoticeToTodo(nt.ID)
	if err != nil {
		t.Fatalf("通知转待办失败: %v", err)
	}
	if conv.Kind != "todo" || conv.Priority != "urgent" || conv.SessionID != "sess_demo_1" {
		t.Fatalf("转换后的待办字段不符: %+v", conv)
	}
	if sum.UnreadNotices != 0 || sum.OpenTodos != 2 {
		t.Fatalf("转换后汇总不正确: %+v", sum)
	}

	// 3. 更新状态为处理中 -> 已完成
	_, sum, err = mgr.Update(td.ID, TodoInput{Status: strPtr("in_progress")})
	if err != nil || sum.InProgressTodos != 1 {
		t.Fatalf("更新处理中失败: err=%v sum=%+v", err, sum)
	}
	doneItem, sum, err := mgr.Update(td.ID, TodoInput{Status: strPtr("done"), Note: strPtr("已邮件发送")})
	if err != nil || doneItem.CompletedAt == 0 || sum.DoneTodos != 1 {
		t.Fatalf("标完成失败: err=%v item=%+v sum=%+v", err, doneItem, sum)
	}

	// 4. 持久化重载校验
	reloaded, err := NewTodoManager(storePath, nil)
	if err != nil {
		t.Fatalf("重载失败: %v", err)
	}
	all, rSum := reloaded.List("all", "all", false)
	if len(all) != 3 || rSum.DoneTodos != 1 || rSum.OpenTodos != 1 || rSum.TotalNotices != 1 {
		t.Fatalf("重载后数据不符: len=%d sum=%+v", len(all), rSum)
	}

	// 5. 删除校验
	if _, err := reloaded.Delete(conv.ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := reloaded.Delete("td_not_exist"); err == nil {
		t.Fatalf("删除不存在事项应返回错误")
	}
}

func TestTodoManager_OriginSessionInheritance(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "hub-todos.json")
	mgr, err := NewTodoManager(storePath, nil)
	if err != nil {
		t.Fatalf("NewTodoManager failed: %v", err)
	}
	nt, _, err := mgr.Create(TodoInput{
		Kind:            strPtr("notice"),
		Title:           strPtr("巡检告警"),
		SessionID:       strPtr("agy_auto_run_1"),
		OriginSessionID: strPtr("agy_main_hq"),
	})
	if err != nil {
		t.Fatalf("Create notice failed: %v", err)
	}
	if nt.SessionID != "agy_auto_run_1" || nt.OriginSessionID != "agy_main_hq" {
		t.Fatalf("会话关联字段未保存: %+v", nt)
	}
	conv, _, err := mgr.ConvertNoticeToTodo(nt.ID)
	if err != nil {
		t.Fatalf("ConvertNoticeToTodo failed: %v", err)
	}
	if conv.SessionID != "agy_auto_run_1" || conv.OriginSessionID != "agy_main_hq" {
		t.Fatalf("通知转待办未继承会话关联: %+v", conv)
	}
}
