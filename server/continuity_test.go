package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLinkProgressOnlyMarksDisplayedReply(t *testing.T) {
	s, err := openWorkStore(filepath.Join(t.TempDir(), "test.json"))
	if err != nil {
		t.Fatal(err)
	}
	rec := &cliSessionRecord{HubSession: HubSession{ID: "s"}, Messages: []HubMessage{{ID: "new", Role: "assistant", CreatedAt: s.data.Since + 1}}}
	hub := &CLIHub{sessions: map[string]*cliSessionRecord{"s": rec}}
	mux := http.NewServeMux()
	s.register(mux, NewAuthManager("demo"), &NodeManager{}, hub)
	mark := func(result string, authenticated bool) int {
		req := httptest.NewRequest("PUT", "/hub/api/continuity/s", strings.NewReader(`{"device":"windows","resultId":"`+result+`"}`))
		if authenticated {
			req.Header.Set("Authorization", "Bearer demo")
		}
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		return res.Code
	}
	if mark("new", false) != 401 || mark("old", true) != 409 || mark("", true) != 200 {
		t.Fatal("进度请求状态不符合预期")
	}
	list, err := hub.ListSessions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s.attach(list)
	if !list[0].UnreadResult || list[0].OpenedFrom != "windows" {
		t.Fatal("仅打开会话不应标记新回复")
	}
	if mark("new", true) != 200 {
		t.Fatal("无法标记已展示的回复")
	}
	s.attach(list)
	if list[0].UnreadResult {
		t.Fatal("已读进度未生效")
	}
}

func TestLinkIdentityUnique(t *testing.T) {
	nodes := []NodeConfig{{ID: "mac", HasLocalMCP: true, Token: "example-a"}, {ID: "win", HasLocalMCP: true, Token: "example-b"}}
	h := hmac.New(sha256.New, []byte(nodes[1].Token))
	h.Write([]byte("link-node:v1:nonce"))
	proof := hex.EncodeToString(h.Sum(nil))
	if id, err := identifyClient(nodes, "nonce", proof); err != nil || id != "win" {
		t.Fatal("未识别正确设备", id, err)
	}
	if _, err := identifyClient(nodes, "other", proof); err == nil {
		t.Fatal("不匹配的签名不能标成本机")
	}
	nodes[0].Token = nodes[1].Token
	if _, err := identifyClient(nodes, "nonce", proof); err == nil {
		t.Fatal("共享凭据不得猜测设备")
	}
}

func TestWorkProgressAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "work.json")
	store, err := openWorkStore(path)
	if err != nil {
		t.Fatal(err)
	}
	rec := &cliSessionRecord{HubSession: HubSession{ID: "s"}, Messages: []HubMessage{{ID: "m", Role: "assistant", CreatedAt: store.data.Since - 1}}}
	list := []HubSession{sessionSummary(rec)}
	store.attach(list)
	if list[0].UnreadResult {
		t.Fatal("历史对话不能全变未读")
	}
	list[0].ResultAt = store.data.Since + 10
	store.attach(list)
	if !list[0].UnreadResult {
		t.Fatal("新结果未提示")
	}
	if err = store.visit("s", "android", "m"); err != nil {
		t.Fatal(err)
	}
	store, err = openWorkStore(path)
	if err != nil {
		t.Fatal(err)
	}
	store.attach(list)
	if list[0].UnreadResult || list[0].OpenedFrom != "android" {
		t.Fatal("跨端进度丢失")
	}
	list[0].ResultID = "m2"
	store.attach(list)
	if !list[0].UnreadResult {
		t.Fatal("已读状态覆盖了新结果")
	}
}

type reminderTestBrain struct {
	*fakeAutoBrain
	woken chan string
}

func (b *reminderTestBrain) PublishEvent(kind string, data map[string]any) {
	if kind == "todos.changed" && data["action"] == "remind" {
		b.woken <- data["id"].(string)
	}
}

func TestReminderWakesOnceAndRespectsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "todos.json")
	b := &reminderTestBrain{fakeAutoBrain: &fakeAutoBrain{}, woken: make(chan string, 4)}
	m, err := NewTodoManager(path, b)
	if err != nil {
		t.Fatal(err)
	}
	a, _, err := m.Create(TodoInput{Kind: strPtr("notice"), Title: strPtr("待查看")})
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := m.Create(TodoInput{Kind: strPtr("notice"), Title: strPtr("别处处理")})
	if err != nil {
		t.Fatal(err)
	}
	until := time.Now().Add(time.Hour).UnixMilli()
	for _, id := range []string{a.ID, other.ID} {
		if _, _, err = m.Update(id, TodoInput{SnoozeUntil: &until}); err != nil {
			t.Fatal(err)
		}
	}
	read := true
	if _, s, err := m.Update(other.ID, TodoInput{Read: &read}); err != nil || s.TotalBadge != 0 {
		t.Fatal(err, s)
	}
	m.mu.Lock()
	m.reminder.Stop()
	m.items[a.ID].SnoozeUntil = time.Now().Add(-time.Minute).UnixMilli()
	err = m.saveLocked()
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	m, err = NewTodoManager(path, b)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-b.woken:
		if id != a.ID {
			t.Fatal("已读事项不应再提醒")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("重启后未唤醒到期通知")
	}
	list, s := m.List("notice", "", true)
	if len(list) != 1 || list[0].RemindedAt == 0 || list[0].SnoozeUntil != 0 || s.UnreadNotices != 1 {
		t.Fatalf("提醒状态错误: %+v", list)
	}
	m.wakeReminders()
	if len(b.woken) != 0 {
		t.Fatal("不应重复唤醒")
	}
}
