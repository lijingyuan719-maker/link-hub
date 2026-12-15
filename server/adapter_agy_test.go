package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAGYAutonomousPromptWithAndWithoutSkills(t *testing.T) {
	root := t.TempDir()
	nodes := NewNodeManager("", "", "")
	nodes.nodes = []NodeConfig{{ID: "cloud", OS: "linux", DefaultDir: root}}
	a := &CLIHub{workspaceDir: root, nodes: nodes}
	ctx := context.Background()
	check := func(prompt, marker string) {
		t.Helper()
		if strings.Count(prompt, "[个人助手]") != 1 || !strings.Contains(prompt, "自主选择") || !strings.Contains(prompt, marker) {
			t.Fatalf("未得到预期的个人助手提示或索引分支 %q", marker)
		}
		for _, old := range []string{"禁止绕过已有 Skill", "勿绕过 Skill 手点网页登录", "优先读取对应 SKILL.md 执行"} {
			if strings.Contains(prompt, old) {
				t.Errorf("提示词仍含旧的工具优先级：%s", old)
			}
		}
	}
	// 在临时目录下隔离项目及全局索引，覆盖没有 Skill 的普通会话。
	t.Setenv("HOME", root)
	empty, _ := a.buildPromptPrefix(ctx, "", "", "cloud", root, "", promptInjectState{}, false)
	check(empty, "[用户请求]")
	if strings.Contains(empty, "<REMOTE_SKILLS") {
		t.Fatal("空项目不应包含完整索引")
	}
	project := filepath.Join(root, "project")
	skill := filepath.Join(project, ".agents", "skills", "kt-oa")
	if err := os.MkdirAll(skill, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("---\nname: kt-oa\ndescription: 办理 OA 审批\n---\n"), 0644); err != nil {
		t.Fatal(err)
	}
	full, next := a.buildPromptPrefix(ctx, "", "", "cloud", project, "OA", promptInjectState{}, false)
	check(full, "<REMOTE_SKILLS")
	brief, _ := a.buildPromptPrefix(ctx, "", "", "cloud", project, "OA", next, false)
	check(brief, "可用 Skill 速览")
	if !strings.Contains(brief, "<MATCHED_SKILLS") {
		t.Fatal("简略分支应保留相关能力建议")
	}
}

func TestCleanGeneratedTitle(t *testing.T) {
	cases := map[string]string{
		"「远程桌面首帧卡死修复」":               "远程桌面首帧卡死修复",
		"Fetching...\n1. 侧边栏样式与表格滚动优化。": "侧边栏样式与表格滚动优化",
		"\"Link 远程桌面与对话整理升级\"":         "Link 远程桌面与对话整理升级",
		"标题：AICP7   GLM-5.3-Flash 压测。": "AICP7 GLM-5.3-Flash 压测",
		"建议标题:「TokenHub 渠道单价」":         "TokenHub 渠道单价",
	}
	for in, want := range cases {
		if got := cleanGeneratedTitle(in); got != want {
			t.Fatalf("cleanGeneratedTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildAutoTitlePrompt_NounFocused(t *testing.T) {
	p1 := buildAutoTitlePrompt("新对话", "用户：查一下 AICP7 模型下载")
	if !strings.Contains(p1, "名词优先") || !strings.Contains(p1, "大幅降低非名词含量") {
		t.Fatalf("自动命名提示词缺少核心名词约束: %s", p1)
	}
	if strings.Contains(p1, "参考旧标题") {
		t.Fatalf("默认「新对话」不应作为参考旧标题注入提示词")
	}
	p2 := buildAutoTitlePrompt("旧草稿标题", "用户：整理 TokenHub 成本口径")
	if !strings.Contains(p2, "参考旧标题") || !strings.Contains(p2, "旧草稿标题") {
		t.Fatalf("有效旧标题应保留在参考行中")
	}
}

func TestAGYAdapter_ForkSession(t *testing.T) {
	dir := t.TempDir()
	a := NewAGYAdapter("/bin/false", dir, "", dir, NewNodeManager(dir+"/nodes.json", dir+"/favs.json", dir))

	sess, err := a.CreateSession(context.Background(), "原对话", "mac", "/tmp/demo", &ModelRef{ProviderID: "agy", ID: "gemini-4-neon-high"})
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	a.mu.Lock()
	rec := a.sessions[sess.ID]
	rec.Messages = []HubMessage{
		{ID: "m1", Role: "user", Text: "第一条问题"},
		{ID: "m2", Role: "assistant", Parts: []HubPart{{Type: "text", Text: "第一条回答"}}},
		{ID: "m3", Role: "user", Text: "第二条问题"},
		{ID: "m4", Role: "assistant", Parts: []HubPart{{Type: "text", Text: "第二条回答"}}},
	}
	a.mu.Unlock()

	forked, err := a.ForkSession(context.Background(), sess.ID, "m2")
	if err != nil {
		t.Fatalf("ForkSession failed: %v", err)
	}
	if forked.ID == sess.ID {
		t.Fatalf("分叉会话应生成新 ID")
	}
	if forked.ForkedFrom != sess.ID {
		t.Fatalf("ForkedFrom = %q, want %q", forked.ForkedFrom, sess.ID)
	}
	if !strings.HasPrefix(forked.Title, "⑂ ") {
		t.Fatalf("分叉标题应带 ⑂ 前缀: %q", forked.Title)
	}

	msgs, err := a.GetMessages(context.Background(), forked.ID)
	if err != nil {
		t.Fatalf("GetMessages failed: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("分叉到 m2 后应保留 2 条消息，实际 %d", len(msgs))
	}

	a.mu.Lock()
	forkRec := a.sessions[forked.ID]
	pending := forkRec.PendingForkContext
	a.mu.Unlock()
	if !strings.Contains(pending, "第一条问题") || !strings.Contains(pending, "第一条回答") || strings.Contains(pending, "第二条问题") {
		t.Fatalf("PendingForkContext 未准确截断在分叉点: %q", pending)
	}
}

func TestAGYAdapter_AutoTitleUsesAttachedPrintFlag(t *testing.T) {
	dir := t.TempDir()
	// 桩脚本校验 --print=xxx 紧贴传参，避免吞掉 --disable-slash-commands 等后续参数
	stub := filepath.Join(dir, "fake-agy.sh")
	script := `#!/bin/sh
has_attached_print=0
for arg in "$@"; do
  if [ "$arg" = "--print" ]; then
    echo "Error: bare --print flag will swallow next flag" >&2
    exit 2
  fi
  case "$arg" in
    --print=*) has_attached_print=1 ;;
  esac
done
if [ "$has_attached_print" -ne 1 ]; then
  echo "Error: missing --print=<prompt>" >&2
  exit 2
fi
echo "远程桌面独立双窗拖拽优化"
`
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatalf("write stub: %v", err)
	}

	a := NewAGYAdapter(stub, dir, "", dir, NewNodeManager(dir+"/nodes.json", dir+"/favs.json", dir))
	sess, err := a.CreateSession(context.Background(), "旧标题", "mac", "/tmp/demo", nil)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	a.mu.Lock()
	a.sessions[sess.ID].Messages = []HubMessage{
		{ID: "m1", Role: "user", Text: "帮我优化远程桌面双屏独立窗口之间的拖动"},
	}
	a.mu.Unlock()

	got, err := a.AutoTitleSession(context.Background(), sess.ID)
	if err != nil {
		t.Fatalf("AutoTitleSession failed: %v", err)
	}
	if got != "远程桌面独立双窗拖拽优化" {
		t.Fatalf("AutoTitleSession = %q, want %q", got, "远程桌面独立双窗拖拽优化")
	}
}

func TestMatchSkillsForPrompt_AvoidsFalsePositiveAndHitsOA(t *testing.T) {
	skills := []ProjectSkillItem{
		{Name: "kt-oa", Scope: "global", Description: "操作开天 OA（泛微 E-cology）流程、待办、表单与草稿", SkillPath: "/home/u/.agents/skills/kt-oa/SKILL.md"},
		{Name: "kt-m366", Scope: "global", Description: "通过 Microsoft Graph 查询 Outlook 邮件、Teams 会议与日历", SkillPath: "/home/u/.agents/skills/kt-m366/SKILL.md"},
		{Name: "awp-remote-access", Scope: "global", Description: "操作 xcloud AWP 服务器与文件中心", SkillPath: "/home/u/.agents/skills/awp-remote-access/SKILL.md"},
	}

	// 提到「OA」应精准命中 kt-oa
	hits := matchSkillsForPrompt(skills, "帮我查一下之前那单 OA 并保存草稿")
	if len(hits) == 0 || hits[0].Name != "kt-oa" {
		t.Fatalf("expected kt-oa as top match for OA prompt, got %+v", hits)
	}

	// 普通英文单词 load/board 不应因包含 oa 子串误命中 kt-oa
	falseHits := matchSkillsForPrompt(skills, "please reload the dashboard layout")
	for _, h := range falseHits {
		if h.Name == "kt-oa" {
			t.Fatalf("unexpected false-positive match for kt-oa on reload/dashboard: %+v", falseHits)
		}
	}
}

func TestAGYAdapter_BusySessionsAndHealthz(t *testing.T) {
	dir := t.TempDir()
	a := NewAGYAdapter("/bin/false", dir, "", dir, NewNodeManager(dir+"/nodes.json", dir+"/favs.json", dir))

	s1, err := a.CreateSession(context.Background(), "会话一", "mac", "/tmp/a", nil)
	if err != nil {
		t.Fatalf("CreateSession s1 failed: %v", err)
	}
	s2, err := a.CreateSession(context.Background(), "会话二", "win", "/tmp/b", nil)
	if err != nil {
		t.Fatalf("CreateSession s2 failed: %v", err)
	}

	staged := filepath.Join(dir, "agenthub-server.new")
	p0 := buildHealthzPayload(a, "abc123", staged)
	if p0["busySupported"] != true || p0["busyCount"] != 0 || p0["pendingUpdate"] != false {
		t.Fatalf("初始 healthz 异常: %+v", p0)
	}

	// 空文件不应视为有效预发布版本
	if err := os.WriteFile(staged, []byte{}, 0o755); err != nil {
		t.Fatalf("write empty staged: %v", err)
	}
	if hasStagedUpdate(staged) {
		t.Fatalf("空文件不应被判定为待更新版本")
	}

	// 写入非空预发布文件并模拟两个活跃会话
	if err := os.WriteFile(staged, []byte("binary-payload"), 0o755); err != nil {
		t.Fatalf("write staged: %v", err)
	}
	a.mu.Lock()
	a.sessions[s1.ID].Busy = true
	a.sessions[s1.ID].BusyStartedAt = 2000
	a.sessions[s2.ID].Busy = true
	a.sessions[s2.ID].BusyStartedAt = 1000
	a.activeTurns[s2.ID] = &HubMessage{ID: "m-live", Role: "assistant"}
	a.mu.Unlock()

	busy := a.BusySessions()
	if len(busy) != 2 {
		t.Fatalf("BusySessions 数量 = %d, want 2", len(busy))
	}
	if busy[0].ID != s2.ID || busy[1].ID != s1.ID {
		t.Fatalf("BusySessions 排序应按 BusyStartedAt 升序: %+v", busy)
	}

	p1 := buildHealthzPayload(a, "abc123", staged)
	if p1["busyCount"] != 2 || p1["pendingUpdate"] != true {
		t.Fatalf("忙碌态 healthz 异常: %+v", p1)
	}

	// 清理后归零
	a.mu.Lock()
	a.sessions[s1.ID].Busy = false
	a.sessions[s1.ID].BusyStartedAt = 0
	a.sessions[s2.ID].Busy = false
	a.sessions[s2.ID].BusyStartedAt = 0
	delete(a.activeTurns, s2.ID)
	a.mu.Unlock()

	if got := len(a.BusySessions()); got != 0 {
		t.Fatalf("空闲后 BusySessions 数量 = %d, want 0", got)
	}
}

func TestAGYAdapter_HiddenSessionPersistence(t *testing.T) {
	dir := t.TempDir()
	nm := NewNodeManager(dir+"/nodes.json", dir+"/favs.json", dir)
	a := NewAGYAdapter("/bin/false", dir, "", dir, nm)

	vis, err := a.CreateSession(context.Background(), "用户可见会话", "cloud", "/tmp/w", nil)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if vis.Hidden {
		t.Fatalf("普通会话不应默认隐藏")
	}

	hid, err := a.CreateHiddenSession(context.Background(), "后台观察会话", "cloud", "/tmp/w", nil)
	if err != nil {
		t.Fatalf("CreateHiddenSession failed: %v", err)
	}
	if !hid.Hidden {
		t.Fatalf("CreateHiddenSession 应设置 Hidden=true")
	}

	// 模拟重启重新加载磁盘数据，确认 Hidden 标记持久化保留
	a2 := NewAGYAdapter("/bin/false", dir, "", dir, nm)
	gotHid, err := a2.GetSession(context.Background(), hid.ID)
	if err != nil {
		t.Fatalf("重启后 GetSession 失败: %v", err)
	}
	if !gotHid.Hidden {
		t.Fatalf("重启后 Hidden 标记丢失")
	}

	// 支持切换回可见
	if err := a2.SetSessionHidden(context.Background(), hid.ID, false); err != nil {
		t.Fatalf("SetSessionHidden(false) failed: %v", err)
	}
	gotVis, _ := a2.GetSession(context.Background(), hid.ID)
	if gotVis.Hidden {
		t.Fatalf("SetSessionHidden(false) 未生效")
	}
}

func TestAGYAdapter_HomeLocationPinnedWhenSwitchingMachine(t *testing.T) {
	dir := t.TempDir()
	nm := NewNodeManager(dir+"/nodes.json", dir+"/favs.json", dir)
	a := NewAGYAdapter("/bin/false", dir, "", dir, nm)

	// 1. 新建会话自动锚定 HomeNodeID / HomeProjectDir
	s, err := a.CreateSession(context.Background(), "总控主会话", "cloud", "/opt/remote-agent-hub/workspace", nil)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	if s.HomeNodeID != "cloud" || s.HomeProjectDir != "/opt/remote-agent-hub/workspace" {
		t.Fatalf("新建会话未初始化 Home 归属: %+v", s)
	}

	// 2. 切换工作机器到 mac 及不同项目目录，左侧 Home 归属必须纹丝不动
	newNode := "mac"
	newDir := "/Users/lijingyuan/project/misc"
	if err := a.UpdateSession(context.Background(), s.ID, nil, &newNode, &newDir, nil); err != nil {
		t.Fatalf("UpdateSession failed: %v", err)
	}
	got, _ := a.GetSession(context.Background(), s.ID)
	if got.NodeID != "mac" || got.ProjectDir != newDir {
		t.Fatalf("当前工作上下文未更新: %+v", got)
	}
	if got.HomeNodeID != "cloud" || got.HomeProjectDir != "/opt/remote-agent-hub/workspace" {
		t.Fatalf("切换工作机器后 Home 归属被篡改: %+v", got)
	}

	// 3. 兼容老会话（磁盘上没有 HomeNodeID）：首次切换机器时应自动冻结原位置
	a.mu.Lock()
	a.sessions[s.ID].HomeNodeID = ""
	a.sessions[s.ID].HomeProjectDir = ""
	a.sessions[s.ID].NodeID = "cloud"
	a.sessions[s.ID].ProjectDir = "/opt/old"
	a.mu.Unlock()
	winNode := "win"
	winDir := `C:\work`
	if err := a.UpdateSession(context.Background(), s.ID, nil, &winNode, &winDir, nil); err != nil {
		t.Fatalf("UpdateSession legacy failed: %v", err)
	}
	got2, _ := a.GetSession(context.Background(), s.ID)
	if got2.HomeNodeID != "cloud" || got2.HomeProjectDir != "/opt/old" {
		t.Fatalf("老会话首次切换机器未冻结原 Home 归属: %+v", got2)
	}
}
