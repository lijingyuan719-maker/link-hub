package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Codex 通过本机标准输入输出通信，不暴露网络监听端口。会话持久化由原生 thread/resume 接续。
type codexRuntime struct {
	bin, workspace, home, proxy, model, effort string
	efforts                                    []string
	nodes                                      *NodeManager
}

func (c *codexRuntime) warm(string, *ModelRef) bool { return false }
func (c *codexRuntime) discard(string)              {}
func (c *codexRuntime) ListModels(context.Context) ([]HubModel, error) {
	// 默认档使用真实模型名，其他档仅在 Link 内编码；上游始终分别传 model 和 effort。
	var models []HubModel
	seen := make(map[string]bool)
	for _, level := range append([]string{c.effort}, c.efforts...) {
		level = strings.TrimSpace(level)
		if level == "" || seen[level] {
			continue
		}
		seen[level] = true
		id := c.model
		if level != c.effort {
			id += "@" + level
		}
		models = append(models, HubModel{ProviderID: "codex", ID: id, Name: "Codex · " + c.model + " (" + level + ")", Effort: level, DefaultEffort: level == c.effort})
	}
	return models, nil
}

func (c *codexRuntime) resolveEffort(id string) (string, error) {
	if id == "" {
		return c.effort, nil
	}
	models, _ := c.ListModels(context.Background())
	for _, m := range models {
		if id == m.ID {
			return m.Effort, nil
		}
	}
	return "", fmt.Errorf("未配置 Codex 模型或思考档位 %q", id)
}

func (c *codexRuntime) command(title bool) *exec.Cmd {
	args := []string{"app-server", "--listen", "stdio://"}
	// MCP 使用节点现有隧道；传入环境变量名而非把令牌写进进程参数或配置文件。
	var env []string
	for _, name := range []string{"HOME", "PATH", "LANG", "LC_ALL", "TZ", "TMPDIR", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	if c.home != "" {
		env = append(env, "CODEX_HOME="+c.home)
	}
	if c.proxy != "" {
		env = append(env, "HTTPS_PROXY="+c.proxy, "HTTP_PROXY="+c.proxy, "NO_PROXY=127.0.0.1,localhost")
	}
	if !title {
		for _, cfg := range c.nodes.nodes {
			if !cfg.HasLocalMCP || cfg.Token == "" {
				continue
			}
			key := strings.ToUpper(cfg.ID) + "_MCP_TOKEN"
			env = append(env, key+"="+cfg.Token)
			services := [][2]string{{"desktop", "desktop-commander"}, {"chrome", "chrome-devtools"}}
			if cfg.ID == "mac" {
				services = append(services, [2]string{"peekaboo", "peekaboo"})
			} else if cfg.ID == "win" {
				services = append(services, [2]string{"gui", "agent-desktop"})
			}
			for _, svc := range services {
				prefix := "mcp_servers." + cfg.ID + "_" + svc[0] + "."
				url := strings.TrimRight(cfg.BaseURL, "/") + "/" + svc[1] + "/mcp"
				args = append(args, "-c", prefix+"url="+strconv.Quote(url), "-c", prefix+"bearer_token_env_var="+strconv.Quote(key))
			}
		}
		args = append(args, "-c", "sandbox_workspace_write.network_access=true")
	}
	cmd := exec.Command(c.bin, args...)
	cmd.Dir = c.workspace
	cmd.Env = env
	return cmd
}

func (c *codexRuntime) title(ctx context.Context, prompt string, m *ModelRef) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	r := c.run(ctx, &cliTurn{model: m, prompt: prompt})
	if r.err != nil {
		return "", r.err
	}
	return extractMessagePlainText(HubMessage{Parts: r.parts}), nil
}

type codexRPC struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

type codexEvent struct {
	ThreadID, TurnID, ItemID, Delta string
	Turn                            struct {
		ID, Status string
		Error      *struct{ Message string }
	}
	Item struct {
		ID, Type, Text, Status, Command, Server, Tool, AggregatedOutput string
		Arguments, Result, Changes                                      json.RawMessage
		ExitCode                                                        *int
		Error                                                           *struct{ Message string }
	}
}

type codexStream struct {
	turn   *cliTurn
	result cliResult
	turnID string
	items  map[string]int
}

func (s *codexStream) publish(event string, fields map[string]any) {
	if s.turn.hub == nil || s.turn.silentStream {
		return
	}
	fields["sessionID"] = s.turn.sessionID
	fields["assistantMessageID"] = s.turn.assistantID
	s.turn.hub.publishSSE(event, fields)
}

func (s *codexStream) item(method string, ev codexEvent) {
	it := ev.Item
	id := it.ID
	if method == "item/agentMessage/delta" {
		id = ev.ItemID
		it.Type = "agentMessage"
	}
	if id == "" {
		return
	}
	idx, exists := s.items[id]
	done := method == "item/completed"
	parts := s.result.parts
	switch it.Type {
	case "agentMessage":
		if !exists {
			idx = len(parts)
			parts = append(parts, HubPart{Type: "text"})
			s.publish("session.text.started", map[string]any{})
		}
		if method == "item/agentMessage/delta" {
			parts[idx].Text += ev.Delta
			s.publish("session.text.delta", map[string]any{"delta": ev.Delta})
		} else if done && it.Text != "" {
			parts[idx].Text = it.Text
			s.publish("session.text.ended", map[string]any{"text": it.Text})
		}
	case "commandExecution", "mcpToolCall", "fileChange", "webSearch", "dynamicToolCall", "collabAgentToolCall":
		name := it.Type
		var input any
		switch it.Type {
		case "commandExecution":
			input = map[string]string{"command": it.Command}
		case "fileChange":
			input = it.Changes
		case "mcpToolCall":
			name = "call_mcp_tool"
			input = map[string]any{"ServerName": it.Server, "ToolName": it.Tool, "Arguments": it.Arguments}
		}
		if !exists {
			idx = len(parts)
			parts = append(parts, HubPart{Type: "tool", ToolID: id, ToolName: name, Status: "running", Input: input})
			s.publish("session.tool.called", map[string]any{"id": id, "input": input})
			s.publish("session.tool.progress", map[string]any{"id": id, "metadata": map[string]any{"toolCalls": []map[string]string{{"tool": name}}}})
		}
		if done {
			p := &parts[idx]
			p.Status = "completed"
			p.Output = it.AggregatedOutput
			event := "session.tool.success"
			if it.Result != nil {
				// 只展示 MCP 的文字回执，不把图片或二进制附件编码灌入历史。
				var r struct{ Content []struct{ Type, Text string } }
				if json.Unmarshal(it.Result, &r) == nil {
					var text []string
					for _, v := range r.Content {
						if v.Type == "text" {
							text = append(text, v.Text)
						}
					}
					p.Output = strings.Join(text, "\n")
				}
			}
			if it.Status == "failed" || it.Status == "declined" || it.Error != nil || it.ExitCode != nil && *it.ExitCode != 0 {
				p.Status = "error"
				event = "session.tool.error"
				if it.Error != nil {
					p.Output = it.Error.Message
				}
			}
			p.Output = truncateRunes(p.Output, 16000)
			s.publish(event, map[string]any{"id": id, "content": []map[string]string{{"type": "text", "text": p.Output}}})
		}
	default:
		return
	}
	s.items[id] = idx
	s.result.parts = parts
	if h := s.turn.hub; h != nil {
		h.setActiveTurn(s.turn.sessionID, &HubMessage{ID: s.turn.assistantID, Role: "assistant", CreatedAt: time.Now().UnixMilli(), Model: s.turn.model, Parts: append([]HubPart(nil), parts...)})
	}
}

type codexPlanStep struct {
	Step   string `json:"step"`
	Status string `json:"status"`
}

type codexPlanEvent struct {
	ThreadID    string          `json:"threadId"`
	TurnID      string          `json:"turnId"`
	Explanation string          `json:"explanation"`
	Plan        []codexPlanStep `json:"plan"`
}

func normalizeCodexPlanStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "completed", "done":
		return "done"
	case "inprogress", "in_progress", "running":
		return "in_progress"
	case "failed", "error":
		return "failed"
	case "skipped", "canceled", "cancelled":
		return "skipped"
	default:
		return "pending"
	}
}

// updatePlan 将 Codex 的 turn/plan/updated 事件统一映射为前端可渲染的 update_steps 节点快照
func (s *codexStream) updatePlan(ev codexPlanEvent) {
	if len(ev.Plan) == 0 {
		return
	}
	steps := make([]map[string]any, 0, len(ev.Plan))
	for _, item := range ev.Plan {
		title := strings.TrimSpace(item.Step)
		if title == "" {
			continue
		}
		steps = append(steps, map[string]any{
			"title":  title,
			"status": normalizeCodexPlanStatus(item.Status),
		})
	}
	if len(steps) == 0 {
		return
	}
	input := map[string]any{"steps": steps}
	if expl := strings.TrimSpace(ev.Explanation); expl != "" {
		input["explanation"] = expl
	}
	const planItemKey = "__codex_plan__"
	id := s.turn.assistantID + "-plan"
	parts := s.result.parts
	idx, exists := s.items[planItemKey]
	if !exists {
		idx = len(parts)
		parts = append(parts, HubPart{Type: "tool", ToolID: id, ToolName: "update_steps", Status: "completed", Input: input})
		s.items[planItemKey] = idx
	} else {
		parts[idx].Input = input
		parts[idx].Status = "completed"
	}
	s.result.parts = parts
	s.publish("session.tool.called", map[string]any{"id": id, "input": input})
	s.publish("session.tool.progress", map[string]any{"id": id, "metadata": map[string]any{"toolCalls": []map[string]string{{"tool": "update_steps"}}}})
	s.publish("session.tool.success", map[string]any{"id": id, "input": input, "content": []map[string]string{{"type": "text", "text": "OK"}}})
	if h := s.turn.hub; h != nil {
		h.setActiveTurn(s.turn.sessionID, &HubMessage{ID: s.turn.assistantID, Role: "assistant", CreatedAt: time.Now().UnixMilli(), Model: s.turn.model, Parts: append([]HubPart(nil), parts...)})
	}
}

func (c *codexRuntime) run(ctx context.Context, t *cliTurn) cliResult {
	s := &codexStream{turn: t, items: make(map[string]int)}
	s.result.err = c.drive(ctx, s)
	for i, p := range s.result.parts {
		if p.Type == "tool" && p.Status == "running" {
			s.result.parts[i].Status = "error"
		}
	}
	return s.result
}

func (c *codexRuntime) drive(ctx context.Context, s *codexStream) error {
	t := s.turn
	effort, err := c.resolveEffort(t.model.ID)
	if err != nil {
		return err
	}
	title := t.hub == nil
	cmd := c.command(title)
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("启动 Codex CLI 失败: %w", err)
	}

	// 每个进程只处理一轮，保留原生线程，避免跨会话的事件、工具和取消信号串线。
	messages := make(chan codexRPC, 8)
	stop := make(chan struct{})
	exited := make(chan error, 1)
	go func() {
		scan := bufio.NewScanner(out)
		scan.Buffer(make([]byte, 65536), 32<<20)
		var readErr error
		for scan.Scan() {
			var m codexRPC
			if err := json.Unmarshal(scan.Bytes(), &m); err != nil {
				readErr = fmt.Errorf("Codex 协议解析失败: %w", err)
				break
			}
			select {
			case messages <- m:
			case <-stop:
				readErr = io.EOF
			}
			if readErr != nil {
				break
			}
		}
		if readErr == nil {
			readErr = scan.Err()
		}
		if readErr != nil {
			_ = cmd.Process.Kill()
		}
		if err := cmd.Wait(); err != nil && readErr == nil {
			readErr = err
		}
		close(messages)
		exited <- readErr
		close(exited)
	}()
	defer func() {
		close(stop)
		_ = in.Close()
		select {
		case <-exited:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-exited
		}
	}()
	writer := json.NewEncoder(in)
	send := func(id int, method string, params map[string]any) error {
		req := map[string]any{"method": method, "params": params}
		if id > 0 {
			req["id"] = id
		}
		return writer.Encode(req)
	}
	if err := send(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "meshpilot_link", "version": "1.0.0"}}); err != nil {
		return err
	}
	timer := time.NewTimer(75 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			if s.turnID != "" {
				_ = send(4, "turn/interrupt", map[string]any{"threadId": s.result.threadID, "turnId": s.turnID})
			}
			return ctx.Err()
		case <-timer.C:
			return errors.New("Codex 初始化或创建执行轮次超时")
		case m, ok := <-messages:
			if !ok {
				err := <-exited
				if err == nil {
					err = io.ErrUnexpectedEOF
				}
				return fmt.Errorf("Codex 未返回终态: %w %s", err, truncateRunes(strings.TrimSpace(stderr.String()), 320))
			}
			if m.Method != "" && len(m.ID) > 0 {
				return fmt.Errorf("Codex 请求交互 %s，当前 Link 未授权自动应答", m.Method)
			}
			if m.Error != nil {
				return fmt.Errorf("Codex 调用失败: %s", m.Error.Message)
			}
			switch string(m.ID) {
			case "1":
				if err := send(0, "initialized", map[string]any{}); err != nil {
					return err
				}
				method := "thread/start"
				// 远程终端等 MCP 工具需要审批；never 会直接拒绝，而不是自动评估。
				// 新建和恢复线程都显式设置，避免旧线程沿用之前的拒绝策略。
				params := map[string]any{
					"model": c.model, "cwd": c.workspace, "sandbox": "workspace-write",
					"approvalPolicy": "on-request", "approvalsReviewer": "auto_review",
				}
				if title {
					params["ephemeral"] = true
					params["sandbox"] = "read-only"
					params["approvalPolicy"] = "never"
					delete(params, "approvalsReviewer")
				} else if t.threadID != "" {
					method = "thread/resume"
					params["threadId"] = t.threadID
					params["excludeTurns"] = true
				}
				if err := send(2, method, params); err != nil {
					return err
				}

			case "2":
				var resp struct {
					Thread struct{ ID string }
					Model  string
				}
				if err := json.Unmarshal(m.Result, &resp); err != nil || resp.Thread.ID == "" {
					return errors.New("Codex 没有返回线程 ID")
				}
				if t.threadID != "" && resp.Thread.ID != t.threadID {
					return errors.New("Codex 恢复了不同的线程，已停止发送")
				}
				if resp.Model != "" && resp.Model != c.model {
					return fmt.Errorf("Codex 实际模型 %s 与所选 %s 不一致", resp.Model, c.model)
				}
				s.result.threadID = resp.Thread.ID
				input := []map[string]any{{"type": "text", "text": t.prompt, "text_elements": []any{}}}
				for _, img := range t.images {
					if img.Kind != "file" {
						input = append(input, map[string]any{"type": "localImage", "path": img.Path})
					}
				}
				params := map[string]any{"threadId": resp.Thread.ID, "input": input, "model": c.model, "effort": effort}
				if err := send(3, "turn/start", params); err != nil {
					return err
				}
			case "3":
				var resp codexEvent
				if err := json.Unmarshal(m.Result, &resp); err != nil || resp.Turn.ID == "" {
					return errors.New("Codex 没有返回轮次 ID")
				}
				s.turnID = resp.Turn.ID
				timer.Stop()
			case "":
				switch m.Method {
				case "turn/plan/updated":
					var pe codexPlanEvent
					if err := json.Unmarshal(m.Params, &pe); err == nil {
						if (pe.ThreadID == "" || pe.ThreadID == s.result.threadID) && (pe.TurnID == "" || pe.TurnID == s.turnID) {
							s.updatePlan(pe)
						}
					}
				case "item/started", "item/completed", "item/agentMessage/delta", "turn/completed":
					var ev codexEvent
					if err := json.Unmarshal(m.Params, &ev); err != nil {
						return err
					}
					if ev.ThreadID != s.result.threadID || s.turnID == "" {
						continue
					}
					if m.Method == "turn/completed" {
						if ev.Turn.ID != s.turnID {
							continue
						}
						switch ev.Turn.Status {
						case "completed":
							return nil
						case "interrupted":
							return context.Canceled
						default:
							if ev.Turn.Error != nil {
								return fmt.Errorf("Codex 执行失败：%s", ev.Turn.Error.Message)
							}
							return fmt.Errorf("Codex 执行未完成，状态 %q", ev.Turn.Status)
						}
					}
					if ev.TurnID == s.turnID {
						s.item(m.Method, ev)
					}
				}
			}
		}
	}
}
