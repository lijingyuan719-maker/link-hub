package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSessionStorage_LazyLoadLRUAndLosslessReload(t *testing.T) {
	root := t.TempDir()
	chatsDir := filepath.Join(root, "chats")
	nodes := NewNodeManager("", "", filepath.Join(root, "fav.json"))
	ctx := context.Background()

	eng := recordEngine()
	hub := newCLIHub("agy", eng, root, chatsDir, nodes)

	// 创建 6 个带真实消息的会话并落盘
	ids := make([]string, 6)
	for i := 0; i < 6; i++ {
		s, err := hub.CreateSession(ctx, fmt.Sprintf("会话-%d", i), "cloud", root, nil)
		if err != nil {
			t.Fatalf("CreateSession(%d) 失败: %v", i, err)
		}
		ids[i] = s.ID
		if _, _, err := hub.RecordVoiceExchange(s.ID, fmt.Sprintf("问题-%d", i), fmt.Sprintf("回答-%d", i), "", ""); err != nil {
			t.Fatalf("RecordVoiceExchange(%d) 失败: %v", i, err)
		}
	}

	// 模拟重启加载：启动时仅常驻轻量元数据，热缓存应为 0
	reloaded := newCLIHub("agy", eng, root, chatsDir, nodes)
	reloaded.maxHotSessions = 3

	if got := reloaded.HotSessionCount(); got != 0 {
		t.Fatalf("启动冷加载后 HotSessionCount 应为 0，实际 %d", got)
	}
	list, err := reloaded.ListSessions(ctx)
	if err != nil || len(list) != 6 {
		t.Fatalf("ListSessions 应返回全部 6 条元数据: len=%d err=%v", len(list), err)
	}
	for _, s := range list {
		if s.Outcome != "succeeded" || s.ResultID == "" {
			t.Fatalf("冷加载元数据应保留末条结果摘要: %+v", s)
		}
	}
	if _, cnt, ok := reloaded.GetSessionInfo(ids[0]); !ok || cnt != 2 {
		t.Fatalf("GetSessionInfo 应从元数据返回准确消息数 2，实际 ok=%v cnt=%d", ok, cnt)
	}
	if got := reloaded.HotSessionCount(); got != 0 {
		t.Fatalf("ListSessions / GetSessionInfo 不应触发读盘加载正文，实际 HotSessionCount=%d", got)
	}

	// 依次访问 0、1、2 填满容量为 3 的热 LRU
	for _, idx := range []int{0, 1, 2} {
		msgs, err := reloaded.GetMessages(ctx, ids[idx])
		if err != nil || len(msgs) != 2 {
			t.Fatalf("按需加载会话 %d 失败: len=%d err=%v", idx, len(msgs), err)
		}
	}
	if got := reloaded.HotSessionCount(); got != 3 {
		t.Fatalf("加载 3 个会话后 HotSessionCount 应为 3，实际 %d", got)
	}

	// 再次访问会话 0（提升为最近活跃），随后访问会话 3 -> 最久未用的会话 1 应被逐出内存
	if _, err := reloaded.GetMessages(ctx, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := reloaded.GetMessages(ctx, ids[3]); err != nil {
		t.Fatal(err)
	}
	if got := reloaded.HotSessionCount(); got != 3 {
		t.Fatalf("超额逐出后 HotSessionCount 应维持 3，实际 %d", got)
	}
	reloaded.mu.Lock()
	evicted1 := reloaded.sessions[ids[1]].messagesEvicted
	nilMsgs1 := reloaded.sessions[ids[1]].Messages == nil
	evicted0 := reloaded.sessions[ids[0]].messagesEvicted
	reloaded.mu.Unlock()
	if !evicted1 || !nilMsgs1 {
		t.Fatalf("最久未访问的会话 1 应已释放正文内存: evicted=%v nilMsgs=%v", evicted1, nilMsgs1)
	}
	if evicted0 {
		t.Fatalf("刚刷新活跃度的会话 0 不应被逐出")
	}

	// 对已被逐出的冷会话 4 执行仅改标题与归档操作，验证磁盘正文零丢失
	newTitle := "冷会话新标题"
	if err := reloaded.UpdateSession(ctx, ids[4], &newTitle, nil, nil, nil); err != nil {
		t.Fatalf("冷会话改标题失败: %v", err)
	}
	if err := reloaded.SetSessionArchived(ctx, ids[5], true); err != nil {
		t.Fatalf("冷会话归档失败: %v", err)
	}

	// 逐出后再读会话 1、4、5，全部正文必须无损回载
	for _, idx := range []int{1, 4, 5} {
		msgs, err := reloaded.GetMessages(ctx, ids[idx])
		if err != nil || len(msgs) != 2 {
			t.Fatalf("逐出后再读会话 %d 丢失数据: len=%d err=%v", idx, len(msgs), err)
		}
		if msgs[0].Text != fmt.Sprintf("问题-%d", idx) || extractMessagePlainText(msgs[1]) != fmt.Sprintf("回答-%d", idx) {
			t.Fatalf("会话 %d 回载内容不匹配: %+v", idx, msgs)
		}
	}
}

func TestSessionStorage_ActiveSessionsNeverEvictedByLRU(t *testing.T) {
	root := t.TempDir()
	chatsDir := filepath.Join(root, "chats")
	ctx := context.Background()
	eng := newKeyedEngine()
	hub := newCLIHub("agy", eng, root, chatsDir, NewNodeManager("", "", filepath.Join(root, "fav.json")))
	hub.maxHotSessions = 2

	// 1. 会话 A：运行中的主线任务（Busy + activeTurns）
	sessA, err := hub.CreateSession(ctx, "运行中主线", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	receiptA, err := hub.startTurn(ctx, sessA.ID, turnRequest{text: "长耗时主线任务"})
	if err != nil {
		t.Fatal(err)
	}
	runA := <-eng.started

	// 2. 会话 B：运行中的后台子任务（activeSubTurn）
	sessB, err := hub.CreateSession(ctx, "运行中后台", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := hub.RecordVoiceExchange(sessB.ID, "历史提问B", "历史回答B", "", ""); err != nil {
		t.Fatal(err)
	}
	_, bgDoneB, err := hub.DispatchBackgroundTask(ctx, sessB.ID, "后台巡检", "执行巡检", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}
	runB := <-eng.started

	// 3. 会话 A 追加一条待合批队列消息（覆盖 queuedTurns 保护）
	if _, err := hub.startTurn(ctx, sessA.ID, turnRequest{text: "排队补充消息", dispatchMode: "queue"}); err != nil {
		t.Fatal(err)
	}

	// 4. 创建并访问 4 个空闲会话，超过 maxHotSessions=2
	idleIDs := make([]string, 4)
	for i := 0; i < 4; i++ {
		s, err := hub.CreateSession(ctx, fmt.Sprintf("空闲-%d", i), "cloud", root, nil)
		if err != nil {
			t.Fatal(err)
		}
		idleIDs[i] = s.ID
		if _, _, err := hub.RecordVoiceExchange(s.ID, "u", "a", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range idleIDs {
		if _, err := hub.GetMessages(ctx, id); err != nil {
			t.Fatal(err)
		}
	}

	// 验证正在运行中的 A 与 B 绝对没有被逐出，且较旧的空闲会话已被逐出
	hub.mu.Lock()
	evictedA := hub.sessions[sessA.ID].messagesEvicted
	evictedB := hub.sessions[sessB.ID].messagesEvicted
	evictedIdle0 := hub.sessions[idleIDs[0]].messagesEvicted
	hub.mu.Unlock()
	if evictedA || evictedB {
		t.Fatalf("运行中会话绝不可被 LRU 逐出: evictedA=%v evictedB=%v", evictedA, evictedB)
	}
	if !evictedIdle0 {
		t.Fatalf("超额后的最旧空闲会话应被逐出释放内存")
	}

	// 收尾释放运行中任务，验证后续空闲后可正常回归 LRU 上限
	runA.result <- cliResult{parts: []HubPart{{Type: "text", Text: "主线第1轮完成"}}}
	runA2 := <-eng.started
	runA2.result <- cliResult{parts: []HubPart{{Type: "text", Text: "队列补充完成"}}}
	if err := waitForTurn(t, receiptA); err != nil {
		t.Fatal(err)
	}
	runB.result <- cliResult{parts: []HubPart{{Type: "text", Text: "后台完成"}}}
	select {
	case err := <-bgDoneB:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("等待后台任务完成超时")
	}

	// 再访问两个空闲会话，触发清理回落至 maxHotSessions=2
	if _, err := hub.GetMessages(ctx, idleIDs[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := hub.GetMessages(ctx, idleIDs[3]); err != nil {
		t.Fatal(err)
	}
	if got := hub.HotSessionCount(); got > 2 {
		t.Fatalf("全部任务空闲后热缓存应回落至上限 2，实际 %d", got)
	}
}

func TestSessionStorage_SearchColdSessionsDoesNotPolluteLRU(t *testing.T) {
	root := t.TempDir()
	chatsDir := filepath.Join(root, "chats")
	ctx := context.Background()
	nodes := NewNodeManager("", "", filepath.Join(root, "fav.json"))
	hub := newCLIHub("agy", recordEngine(), root, chatsDir, nodes)

	var hotID string
	for i := 0; i < 4; i++ {
		s, err := hub.CreateAssistantSession(ctx, "ast_test", fmt.Sprintf("归档窗口-%d", i), "cloud", root, nil)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			hotID = s.ID
		}
		ans := fmt.Sprintf("普通记录-%d", i)
		if i == 3 {
			ans = "命中关键词 量子拓扑校验 通过"
		}
		if _, _, err := hub.RecordVoiceExchange(s.ID, "查询", ans, "", ""); err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if err := hub.SetSessionArchived(ctx, s.ID, true); err != nil {
				t.Fatal(err)
			}
		}
	}

	reloaded := newCLIHub("agy", recordEngine(), root, chatsDir, nodes)
	reloaded.maxHotSessions = 2
	if _, err := reloaded.GetMessages(ctx, hotID); err != nil {
		t.Fatal(err)
	}
	if reloaded.HotSessionCount() != 1 {
		t.Fatalf("期望 HotSessionCount=1，实际 %d", reloaded.HotSessionCount())
	}

	hits := reloaded.SearchAssistantMessages("ast_test", nil, "量子拓扑校验", 10)
	if len(hits) != 1 || !strings.Contains(hits[0].Snippet, "量子拓扑校验") {
		t.Fatalf("冷会话检索应精准命中，实际 %+v", hits)
	}
	if reloaded.HotSessionCount() != 1 {
		t.Fatalf("检索冷归档会话不应污染热会话 LRU，期望 1，实际 %d", reloaded.HotSessionCount())
	}
}

func TestSessionStorage_ToolOutputAndInputGuardrail(t *testing.T) {
	root := t.TempDir()
	chatsDir := filepath.Join(root, "chats")
	ctx := context.Background()
	nodes := NewNodeManager("", "", filepath.Join(root, "fav.json"))
	eng := recordEngine()
	hub := newCLIHub("agy", eng, root, chatsDir, nodes)

	sess, err := hub.CreateSession(ctx, "超大工具输出测试", "cloud", root, nil)
	if err != nil {
		t.Fatal(err)
	}

	bigOut := "HEAD_MARKER_中文开头\n" + strings.Repeat("日志行测试内容1234567890\n", 4000) + "\nTAIL_MARKER_中文结尾"
	bigContent := "INPUT_HEAD_开头\n" + strings.Repeat("写入的大段源码中文注释\n", 4000) + "\nINPUT_TAIL_结尾"

	r, err := hub.startTurn(ctx, sess.ID, turnRequest{text: "跑一条大日志命令"})
	if err != nil {
		t.Fatal(err)
	}
	<-eng.prompts
	eng.results <- cliResult{
		parts: []HubPart{
			{
				Type:     "tool",
				ToolID:   "t1",
				ToolName: "write_file",
				Status:   "completed",
				Input: map[string]any{
					"Path":    "/tmp/demo.go",
					"Content": bigContent,
				},
				Output: bigOut,
			},
			{Type: "text", Text: "执行完成"},
		},
	}
	if err := waitForTurn(t, r); err != nil {
		t.Fatal(err)
	}

	// 重载并校验落盘后的截断体积、UTF-8 合法性、头尾摘要及字节提示
	reloaded := newCLIHub("agy", eng, root, chatsDir, nodes)
	msgs, err := reloaded.GetMessages(ctx, sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	var toolPart *HubPart
	for i := range msgs {
		for j := range msgs[i].Parts {
			if msgs[i].Parts[j].Type == "tool" {
				toolPart = &msgs[i].Parts[j]
			}
		}
	}
	if toolPart == nil {
		t.Fatalf("未找到工具调用片段: %+v", msgs)
	}
	if len(toolPart.Output) > maxPersistToolOutputBytes {
		t.Fatalf("落盘 tool.output 超过上限: %d > %d", len(toolPart.Output), maxPersistToolOutputBytes)
	}
	if !utf8.ValidString(toolPart.Output) {
		t.Fatal("截断后的 tool.output 包含非法 UTF-8 字节")
	}
	if !strings.Contains(toolPart.Output, "HEAD_MARKER_中文开头") ||
		!strings.Contains(toolPart.Output, "TAIL_MARKER_中文结尾") ||
		!strings.Contains(toolPart.Output, "已截断") ||
		!strings.Contains(toolPart.Output, "字节") {
		t.Fatalf("tool.output 应保留头尾摘要与截断字节提示，实际前 120 字节=%q", toolPart.Output[:min(120, len(toolPart.Output))])
	}

	inBytes, err := json.Marshal(toolPart.Input)
	if err != nil {
		t.Fatal(err)
	}
	if len(inBytes) > maxPersistToolInputBytes {
		t.Fatalf("落盘 tool.input 超过上限: %d > %d", len(inBytes), maxPersistToolInputBytes)
	}
	inMap, ok := toolPart.Input.(map[string]any)
	if !ok || inMap["Path"] != "/tmp/demo.go" {
		t.Fatalf("tool.input 关键定位字段 Path 应保留，实际 %#v", toolPart.Input)
	}
	contentStr, _ := inMap["Content"].(string)
	if !utf8.ValidString(contentStr) || !strings.Contains(contentStr, "INPUT_HEAD_开头") || !strings.Contains(contentStr, "INPUT_TAIL_结尾") || !strings.Contains(contentStr, "已截断") {
		t.Fatalf("tool.input.Content 截断异常: len=%d", len(contentStr))
	}

	// 验证磁盘上已存在的历史超大 JSON 文件（未经过新护栏）依然可以无损读取
	legacyID := "legacy_huge_session"
	legacyRawOut := strings.Repeat("OLD_LOG_LINE_", 10000) // ~130KB
	legacyRec := cliSessionRecord{
		HubSession: HubSession{
			ID:        legacyID,
			Title:     "历史超大旧会话",
			NodeID:    "cloud",
			UpdatedAt: time.Now().UnixMilli(),
		},
		Messages: []HubMessage{
			{
				ID:   "m_old_1",
				Role: "assistant",
				Parts: []HubPart{
					{Type: "tool", ToolID: "old_t", ToolName: "run_command", Status: "completed", Output: legacyRawOut},
				},
			},
		},
	}
	rawBytes, _ := json.Marshal(&legacyRec)
	legacyPath := filepath.Join(chatsDir, "cloud", "_general", legacyID+".json")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, rawBytes, 0600); err != nil {
		t.Fatal(err)
	}

	reloaded2 := newCLIHub("agy", eng, root, chatsDir, nodes)
	legacyMsgs, err := reloaded2.GetMessages(ctx, legacyID)
	if err != nil || len(legacyMsgs) != 1 || legacyMsgs[0].Parts[0].Output != legacyRawOut {
		t.Fatalf("读取历史超大磁盘文件不应被破坏: err=%v len=%d", err, len(legacyMsgs))
	}
}

func TestSessionStorage_PruneHiddenSessions(t *testing.T) {
	root := t.TempDir()
	chatsDir := filepath.Join(root, "chats")
	ctx := context.Background()
	nodes := NewNodeManager("", "", filepath.Join(root, "fav.json"))
	hub := newCLIHub("agy", recordEngine(), root, chatsDir, nodes)
	archive, err := NewChatArchive(chatsDir)
	if err != nil {
		t.Fatal(err)
	}
	hub.SetArchive(archive)
	hub.hiddenMaxAge = 7 * 24 * time.Hour
	hub.hiddenMaxCount = 3

	now := time.Now()
	setUpdated := func(id string, at time.Time) {
		hub.mu.Lock()
		hub.sessions[id].UpdatedAt = at.UnixMilli()
		hub.sessions[id].CreatedAt = at.UnixMilli()
		_ = hub.saveLocked(hub.sessions[id])
		hub.mu.Unlock()
		_ = archive.SyncSession(ctx, hub, id)
		_ = writeFileAtomic(hub.checkpointPath(id), []byte(`[]`), 0600)
	}

	// 1. 普通可见老会话（30 天前）-> 绝不可删
	visOld, _ := hub.CreateSession(ctx, "可见老会话", "cloud", root, nil)
	setUpdated(visOld.ID, now.Add(-30*24*time.Hour))

	// 2. 助理关联会话（即便被设为 hidden 且 30 天前）-> 绝不可删
	astSess, _ := hub.CreateAssistantSession(ctx, "ast_office", "助理窗口", "cloud", root, nil)
	_ = hub.SetSessionHidden(ctx, astSess.ID, true)
	setUpdated(astSess.ID, now.Add(-30*24*time.Hour))

	// 3. 受保护清单中的隐藏会话（如 reuse_session 自动化）-> 绝不可删
	reuseHid, _ := hub.CreateHiddenSession(ctx, "复用自动化", "cloud", root, nil)
	setUpdated(reuseHid.ID, now.Add(-30*24*time.Hour))
	hub.SetPruneProtector(func() map[string]struct{} {
		return map[string]struct{}{reuseHid.ID: {}}
	})

	// 4. 运行中的隐藏会话（30 天前）-> 绝不可删
	busyHid, _ := hub.CreateHiddenSession(ctx, "运行中隐藏", "cloud", root, nil)
	setUpdated(busyHid.ID, now.Add(-30*24*time.Hour))
	hub.mu.Lock()
	hub.sessions[busyHid.ID].Busy = true
	hub.mu.Unlock()

	// 5. 5 条近 2 天内的空闲隐藏会话（超过 maxCount=3 -> 保留最新 3 条，清理最旧 2 条）
	recentHidden := make([]string, 5)
	for i := 0; i < 5; i++ {
		h, _ := hub.CreateHiddenSession(ctx, fmt.Sprintf("近期自动化-%d", i), "cloud", root, nil)
		recentHidden[i] = h.ID
		// i=0 最旧，i=4 最新
		setUpdated(h.ID, now.Add(-time.Duration(5-i)*time.Hour))
	}

	// 6. 2 条 10 天前的超期空闲隐藏会话 -> 全部清理
	expiredHidden := make([]string, 2)
	for i := 0; i < 2; i++ {
		h, _ := hub.CreateHiddenSession(ctx, fmt.Sprintf("过期自动化-%d", i), "cloud", root, nil)
		expiredHidden[i] = h.ID
		setUpdated(h.ID, now.Add(-time.Duration(10+i)*24*time.Hour))
	}

	// 记录将被删的文件路径，用于验证磁盘连同 .md 与 .state 彻底清理
	checkFiles := make(map[string]string)
	hub.mu.Lock()
	for _, id := range append(recentHidden[:2:2], expiredHidden...) {
		checkFiles[id] = hub.paths[id]
	}
	hub.mu.Unlock()

	pruned := hub.PruneHiddenSessions(now)
	if len(pruned) != 4 {
		t.Fatalf("应清理 4 条空闲隐藏会话（2 条超量 + 2 条超期），实际清理 %d 条: %v", len(pruned), pruned)
	}

	// 确认受保护会话全部完好
	for _, keepID := range []string{visOld.ID, astSess.ID, reuseHid.ID, busyHid.ID, recentHidden[2], recentHidden[3], recentHidden[4]} {
		if _, err := hub.GetSession(ctx, keepID); err != nil {
			t.Fatalf("受保护或配额内的会话 %s 被误删: %v", keepID, err)
		}
	}

	// 确认被清理会话在内存与磁盘（.json / .md / .state）均已删除
	for id, jsonPath := range checkFiles {
		if _, err := hub.GetSession(ctx, id); err == nil {
			t.Fatalf("应被清理的隐藏会话 %s 仍在内存中", id)
		}
		if _, err := os.Stat(jsonPath); !os.IsNotExist(err) {
			t.Fatalf("应被清理的会话 JSON 文件仍存在: %s", jsonPath)
		}
		mdPath := strings.TrimSuffix(jsonPath, ".json") + ".md"
		if _, err := os.Stat(mdPath); !os.IsNotExist(err) {
			t.Fatalf("应被清理的会话 MD 归档文件仍存在: %s", mdPath)
		}
		if _, err := os.Stat(hub.checkpointPath(id)); !os.IsNotExist(err) {
			t.Fatalf("应被清理的会话进度文件仍存在: %s", hub.checkpointPath(id))
		}
	}
}
