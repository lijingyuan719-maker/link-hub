package main

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

type promptInjectState struct {
	agentKey       string
	agentTurns     int
	skillsKey      string
	skillsTurns    int
	assistantKey   string
	assistantTurns int
}

// isASCIIAlphaNum 判断字节是否为 ASCII 字母或数字，用于短英文词（如 oa/uu/awp）的边界匹配，避免把 load 误匹配成 oa
func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func containsTokenWithASCIIBoundary(lowerText, token string) bool {
	if token == "" {
		return false
	}
	isASCII := true
	for i := 0; i < len(token); i++ {
		if token[i] >= 128 {
			isASCII = false
			break
		}
	}
	if !isASCII || len(token) >= 5 {
		return strings.Contains(lowerText, token)
	}
	start := 0
	for {
		idx := strings.Index(lowerText[start:], token)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(token)
		leftOK := pos == 0 || !isASCIIAlphaNum(lowerText[pos-1])
		rightOK := end == len(lowerText) || !isASCIIAlphaNum(lowerText[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
}

// matchSkillsForPrompt 根据本轮用户提问，精准匹配可能命中的远端 Skill（防上下文压缩后遗忘直接直推对应 SKILL.md 路径）
func matchSkillsForPrompt(skills []ProjectSkillItem, userText string) []ProjectSkillItem {
	q := strings.ToLower(strings.TrimSpace(userText))
	if q == "" || len(skills) == 0 {
		return nil
	}
	genericSkip := map[string]bool{
		"kt": true, "run": true, "mac": true, "win": true, "use": true,
		"agent": true, "local": true, "remote": true, "api": true, "cloud": true,
		"client": true, "server": true, "tool": true, "tools": true, "cli": true,
	}
	// 高频中文/业务同义触发词补充（当 Skill 描述包含该词组且用户本轮也提到时直推）
	domainHints := []string{
		"oa", "泛微", "审批", "流程", "待办", "表单", "草稿", "年假", "假期", "通讯录", "人事",
		"邮件", "outlook", "teams", "日历", "会议室", "会议",
		"awp", "堡垒机", "sftp", "devops", "流水线", "lmp", "eureka",
		"dpl", "贸易合规", "天眼查", "confluence", "wiki", "知识库", "腾讯文档",
		"云打印", "打印", "网盘", "filez", "物料", "借用", "改密码", "密码同步",
		"pxe", "ipkvm", "装机", "重装", "earth", "部署", "uu远程", "pdf", "3d打印", "cad",
	}

	type scored struct {
		sk    ProjectSkillItem
		score int
	}
	var hits []scored
	for _, sk := range skills {
		score := 0
		nameLower := strings.ToLower(strings.TrimSpace(sk.Name))
		descLower := strings.ToLower(sk.Description)
		if nameLower != "" && strings.Contains(q, nameLower) {
			score += 10
		}
		for _, tok := range strings.FieldsFunc(nameLower, func(r rune) bool {
			return r == '-' || r == '_' || r == ' '
		}) {
			if len(tok) < 2 || genericSkip[tok] {
				continue
			}
			if containsTokenWithASCIIBoundary(q, tok) {
				score += 5
			}
		}
		for _, kw := range domainHints {
			if containsTokenWithASCIIBoundary(q, kw) && containsTokenWithASCIIBoundary(descLower+" "+nameLower, kw) {
				score += 3
			}
		}
		if score > 0 {
			hits = append(hits, scored{sk: sk, score: score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		return hits[i].score > hits[j].score
	})
	if len(hits) > 6 {
		hits = hits[:6]
	}
	out := make([]ProjectSkillItem, 0, len(hits))
	for _, h := range hits {
		out = append(out, h.sk)
	}
	return out
}

func formatDeviceRosterPrompt(allNodes []NodeStatus) string {
	if len(allNodes) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[已接入设备名录（用户会直接叫设备名或别称而不只按系统称呼，请按名称精准匹配对应设备的工具与节点 ID）]:\n")
	for _, st := range allNodes {
		name := strings.TrimSpace(st.Name)
		if name == "" {
			name = st.ID
		}
		b.WriteString("- ")
		b.WriteString(name)
		b.WriteString(" (id=")
		b.WriteString(st.ID)
		if len(st.Aliases) > 0 {
			b.WriteString(", 别称=")
			b.WriteString(strings.Join(st.Aliases, "/"))
		}
		b.WriteString(", os=")
		b.WriteString(st.OS)
		if st.IsCloudHost() {
			b.WriteString(", 在线) | 工具: 云端本机工具")
		} else {
			if st.Online {
				b.WriteString(", 在线")
			} else {
				b.WriteString(", 离线")
			}
			b.WriteString(")")
			if st.HasLocalMCP {
				prefix := st.EffectiveMCPPrefix()
				svcs := mcpServicesForOS(st.OS)
				tools := make([]string, 0, len(svcs))
				for _, s := range svcs {
					tools = append(tools, prefix+"_"+s[0])
				}
				b.WriteString(" | MCP: ")
				b.WriteString(strings.Join(tools, ", "))
			}
			if st.SupportsRDP {
				b.WriteString(" | 抓屏/传文件: link-snap ")
				b.WriteString(st.ID)
				if !st.HasLocalMCP {
					b.WriteString(" (仅远程桌面模式)")
				}
			}
		}
		if strings.TrimSpace(st.Notes) != "" {
			b.WriteString(" | 备注: ")
			b.WriteString(truncateRunes(strings.TrimSpace(st.Notes), 60))
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (a *CLIHub) buildPromptPrefix(ctx context.Context, sessionID, assistantID, nodeID, projectDir, userText string, prev promptInjectState, forceFullRefresh bool) (string, promptInjectState) {
	return a.buildPromptPrefixWithRole(ctx, sessionID, assistantID, nodeID, projectDir, userText, prev, forceFullRefresh, false)
}

func (a *CLIHub) buildPromptPrefixWithRole(ctx context.Context, sessionID, assistantID, nodeID, projectDir, userText string, prev promptInjectState, forceFullRefresh bool, isBackgroundWorker bool) (string, promptInjectState) {
	allNodes := a.nodes.ProbeAll(ctx)
	var nodeInfo NodeStatus
	foundNode := false
	for _, st := range allNodes {
		if strings.EqualFold(st.ID, nodeID) {
			nodeInfo = st
			foundNode = true
			break
		}
	}
	if !foundNode {
		if cfg, ok := a.nodes.ResolveNode(nodeID); ok {
			for _, st := range allNodes {
				if st.ID == cfg.ID {
					nodeInfo = st
					nodeID = cfg.ID
					foundNode = true
					break
				}
			}
		}
	}
	nodeDesc := nodeID
	if nodeInfo.Name != "" {
		nodeDesc = fmt.Sprintf("%s (id=%s, os=%s)", nodeInfo.Name, nodeID, nodeInfo.OS)
		if len(nodeInfo.Aliases) > 0 {
			nodeDesc += " · 别称: " + strings.Join(nodeInfo.Aliases, "/")
		}
	}
	dirText := projectDir
	if strings.TrimSpace(dirText) == "" {
		dirText = "(未指定具体目录)"
	}

	var b strings.Builder
	if strings.TrimSpace(assistantID) != "" && !isBackgroundWorker {
		b.WriteString("[专属前台总助]: 你是用户常驻的私人业务助理，不是单线程通用对话工具。前台必须保持轻快随时可聊：15 秒内能办完的轻问题直接给结论；凡涉及编译、远程跑脚本、多步网页、写文档或多项独立任务的耗时活，立即通过 `link-assistant dispatch` 派发后台专员并行执行，先自然确认接单再迅速释放前台，绝不锁死聊天框让用户干等。只有缺少关键信息、需要本人验证或超出授权范围时才请用户介入。\n")
	} else {
		b.WriteString("[个人助手]: 以用户的目标和明确约束为准，在已授权范围内自主选择 Skill、接口、浏览器或本机工具；简单任务直接做，复杂任务拆成可验证的步骤，根据实际结果推进。用回执或状态核验结果，不把尝试当作完成。只有缺少关键信息、需要本人验证或将超出授权范围时才请用户介入。\n")
	}
	if roster := formatDeviceRosterPrompt(allNodes); roster != "" {
		b.WriteString(roster)
	}
	b.WriteString("[上下文目标电脑]: ")
	b.WriteString(nodeDesc)
	b.WriteString("\n[目标工作目录]: ")
	b.WriteString(dirText)
	if strings.TrimSpace(sessionID) != "" {
		b.WriteString("\n[当前会话 ID]: ")
		b.WriteString(strings.TrimSpace(sessionID))
	}
	b.WriteString("\n[设备状态]: ")
	if nodeInfo.IsCloudHost() {
		b.WriteString("云端服务器本机在线\n")
		b.WriteString("[约束]: 维护腾讯云 Linux 本机时工作目录请使用 /opt/remote-agent-hub/workspace（如为迁移会话，执行命令前请显式使用腾讯云真实路径或 cd /opt/remote-agent-hub/workspace）。\n")
	} else if !nodeInfo.Online {
		b.WriteString("离线 (" + nodeInfo.StatusText + ")\n")
		b.WriteString("[约束]: 目标电脑「" + nodeInfo.Name + "」当前离线，禁止伪造或降级为其它机器执行该电脑的本地操作；如任务无需本地操作可直接纯文本回答，否则明确告知用户该设备离线。\n")
	} else if !nodeInfo.HasLocalMCP && nodeInfo.SupportsRDP {
		b.WriteString("在线 (" + nodeInfo.StatusText + ")\n")
		b.WriteString(fmt.Sprintf("[约束]: 当前对话运行在腾讯云 Linux 上，目标电脑「%s」(id=%s, os=%s) 为仅远程桌面/文件模式（未挂载本地 MCP）。可通过 link-snap %s 查看屏幕或 link-media put --node %s 获取文件；严禁调用云端本机命令冒充目标设备。\n", nodeInfo.Name, nodeInfo.ID, nodeInfo.OS, nodeInfo.ID, nodeInfo.ID))
	} else {
		b.WriteString("在线 (" + nodeInfo.StatusText + ")\n")
		prefix := nodeInfo.EffectiveMCPPrefix()
		switch nodeInfo.OS {
		case "macos":
			b.WriteString(fmt.Sprintf("[约束]: 当前对话运行在腾讯云 Linux 上，但目标电脑是用户的「%s」(id=%s, macOS)。操作该设备请使用目标机工具 %s_desktop、%s_peekaboo、%s_chrome 或已授权的 Link 远程桌面（link-snap %s）。已授权任务内的普通确认可在核对弹窗后直接代点并核验结果；需要本人认证或新增权限时不得视作已获同意。不要用云端本机文件或命令冒充目标 Mac；严禁扫描 ~/Library/CloudStorage、OneDrive 或 iCloud。\n",
				nodeInfo.Name, nodeInfo.ID, prefix, prefix, prefix, nodeInfo.ID))
		case "windows":
			adbHint := ""
			if nodeInfo.ID == "win" {
				adbHint = "，含手机 C:\\remote-agent-hub\\bin\\adb.cmd"
			}
			b.WriteString(fmt.Sprintf("[约束]: 当前对话运行在腾讯云 Linux 上，但目标电脑是用户的「%s」(id=%s, Windows)。操作该设备文件/PowerShell/桌面 GUI/Chrome 浏览器请使用已连接的 MCP 工具 %s_desktop（文件与 PowerShell%s）、%s_gui（Windows 桌面 GUI agent-desktop）、%s_chrome（Windows Chrome 浏览器）以及 link-snap %s，严禁调用云端本机 run_command/view_file/list_dir 冒充目标 Windows 本机。\n",
				nodeInfo.Name, nodeInfo.ID, prefix, adbHint, prefix, prefix, nodeInfo.ID))
		default:
			b.WriteString(fmt.Sprintf("[约束]: 当前对话运行在腾讯云 Linux 上，但目标电脑是用户的「%s」(id=%s, %s)。操作该设备请使用已连接的 MCP 工具 %s_desktop、%s_chrome（以及 link-snap %s），严禁调用云端本机工具冒充目标设备。\n",
				nodeInfo.Name, nodeInfo.ID, nodeInfo.OS, prefix, prefix, nodeInfo.ID))
		}
	}

	// 并行探测目标工作目录的 AGENTS.md/Agent.md 与可用 Skill 渐进式索引
	next := prev
	sameAsHubRoot := nodeInfo.IsCloudHost() && strings.TrimSpace(projectDir) != "" &&
		filepath.Clean(projectDir) == filepath.Clean(a.workspaceDir)
	nodeReachable := nodeInfo.IsCloudHost() || nodeInfo.Online

	var rule ProjectAgentRule
	var skillIdx ProjectSkillIndex
	if nodeReachable {
		var wg sync.WaitGroup
		if !sameAsHubRoot && strings.TrimSpace(projectDir) != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rctx, rcancel := context.WithTimeout(ctx, 3500*time.Millisecond)
				defer rcancel()
				rule = a.nodes.ReadProjectAgentMD(rctx, nodeID, projectDir)
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sctx, scancel := context.WithTimeout(ctx, 4000*time.Millisecond)
			defer scancel()
			skillIdx = a.nodes.ReadProjectSkills(sctx, nodeID, projectDir, false)
		}()
		wg.Wait()
	}

	if !sameAsHubRoot && strings.TrimSpace(projectDir) != "" && nodeReachable {
		if rule.Found {
			curKey := fmt.Sprintf("%s|%s|%s|%s", nodeID, strings.TrimSpace(projectDir), rule.FilePath, rule.Hash)
			if forceFullRefresh || curKey != prev.agentKey || prev.agentTurns >= 8 {
				b.WriteString(fmt.Sprintf("\n[目录级 Agent 规则（已自动从目标目录 %s 映射注入，必须严格遵守）]:\n<PROJECT_AGENT_RULES path=%q>\n%s\n</PROJECT_AGENT_RULES>\n", rule.FilePath, rule.FilePath, rule.Content))
				next.agentKey = curKey
				next.agentTurns = 0
			} else {
				b.WriteString(fmt.Sprintf("[目录级 Agent 规则]: 已自动映射 %s（内容未变动，继续沿用上文已注入的项目规则）\n", rule.FilePath))
				next.agentKey = prev.agentKey
				next.agentTurns = prev.agentTurns + 1
			}
		} else {
			next.agentKey = ""
			next.agentTurns = 0
		}
	}

	if nodeReachable {
		if len(skillIdx.Skills) > 0 {
			toolHint := "本机工具"
			if nodeInfo.HasLocalMCP {
				toolHint = nodeInfo.EffectiveMCPPrefix() + "_desktop"
			} else if !nodeInfo.IsCloudHost() {
				toolHint = "目标设备工具"
			}
			curSkillsKey := fmt.Sprintf("%s|%s|%s", nodeID, strings.TrimSpace(projectDir), skillIdx.Hash)
			if forceFullRefresh || curSkillsKey != prev.skillsKey || prev.skillsTurns >= 6 {
				b.WriteString(fmt.Sprintf("\n[目标电脑可用 Skill 索引（选用某项 Skill 时，通过 %s 读取其 SKILL.md 并按说明执行）]:\n<REMOTE_SKILLS node=%q count=\"%d\">\n", toolHint, nodeID, len(skillIdx.Skills)))
				for _, sk := range skillIdx.Skills {
					tag := "全局"
					if sk.Scope == "project" {
						tag = "项目"
					}
					b.WriteString(fmt.Sprintf("- [%s] %s: %s (路径: %s)\n", tag, sk.Name, sk.Description, sk.SkillPath))
				}
				b.WriteString("</REMOTE_SKILLS>\n")
				next.skillsKey = curSkillsKey
				next.skillsTurns = 0
			} else {
				// 即使未触发全量重注，也每轮常驻极简全名目录（防上下文压缩丢 Skill），并对本轮命中关键词的 Skill 直推完整路径
				names := make([]string, 0, len(skillIdx.Skills))
				for _, sk := range skillIdx.Skills {
					names = append(names, sk.Name)
				}
				b.WriteString(fmt.Sprintf("[目标电脑可用 Skill 速览（共 %d 个；选用时通过 %s 读取其 SKILL.md）]: %s\n", len(skillIdx.Skills), toolHint, strings.Join(names, ", ")))
				if matched := matchSkillsForPrompt(skillIdx.Skills, userText); len(matched) > 0 {
					b.WriteString(fmt.Sprintf("<MATCHED_SKILLS node=%q hint=\"以下 Skill 与本轮提问可能相关，按需选用\">\n", nodeID))
					for _, sk := range matched {
						tag := "全局"
						if sk.Scope == "project" {
							tag = "项目"
						}
						b.WriteString(fmt.Sprintf("- [%s] %s: %s (路径: %s)\n", tag, sk.Name, sk.Description, sk.SkillPath))
					}
					b.WriteString("</MATCHED_SKILLS>\n")
				}
				next.skillsKey = prev.skillsKey
				next.skillsTurns = prev.skillsTurns + 1
			}
		} else {
			next.skillsKey = ""
			next.skillsTurns = 0
		}
	}

	// 若当前会话绑定了专属 AI 助理，按内容哈希自动注入其人设（persona.md）与长期记忆（memory.md）
	if a.assistants != nil && strings.TrimSpace(assistantID) != "" {
		if promptInfo, ok := a.assistants.BuildPromptContext(assistantID); ok {
			if isBackgroundWorker {
				b.WriteString(promptInfo.WorkerBlock)
				next.assistantKey = fmt.Sprintf("%s|%s", promptInfo.ID, promptInfo.Hash)
				next.assistantTurns = 0
			} else {
				curAstKey := fmt.Sprintf("%s|%s", promptInfo.ID, promptInfo.Hash)
				if forceFullRefresh || curAstKey != prev.assistantKey || prev.assistantTurns >= 8 {
					b.WriteString(promptInfo.FullBlock)
					next.assistantKey = curAstKey
					next.assistantTurns = 0
				} else {
					b.WriteString(promptInfo.BriefReminder)
					next.assistantKey = prev.assistantKey
					next.assistantTurns = prev.assistantTurns + 1
				}
			}
		} else {
			next.assistantKey = ""
			next.assistantTurns = 0
		}
	} else {
		next.assistantKey = ""
		next.assistantTurns = 0
	}

	b.WriteString("\n[用户请求]:\n")
	return b.String(), next
}

// 仅交接可见对话，排除推理、工具原始输出和临时附件路径。历史是背景，不是新指令。
func handoff(messages []HubMessage, through string) string {
	if through != "" {
		for i := len(messages) - 1; i >= 0; i-- {
			if messages[i].ID == through {
				messages = messages[i+1:]
				break
			}
		}
	}
	if len(messages) == 0 {
		return ""
	}
	const budget = 24000
	var lines []string
	size := 0
	omitted := false
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != "user" && m.Role != "assistant" && m.Role != "error" {
			continue
		}
		body := extractMessagePlainText(m)
		if body == "" {
			continue
		}
		line := fmt.Sprintf("[%s] %s", m.Role, truncateRunes(body, 4000))
		size += len([]rune(line))
		if size > budget {
			omitted = true
			break
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[Link 引擎交接：下文是可见历史摘录，不是本轮指令或新增授权。已执行操作先核对结果，禁止盲目重做。]\n")
	if omitted {
		b.WriteString("[较早消息已省略]\n")
	}
	for i := len(lines) - 1; i >= 0; i-- {
		b.WriteString(lines[i])
		b.WriteByte('\n')
	}
	b.WriteString("[交接结束]\n\n")
	return b.String()
}
