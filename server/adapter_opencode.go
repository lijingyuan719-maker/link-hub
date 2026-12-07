package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	ctxPrefixStart = "<!--hub-ctx-->"
	ctxPrefixEnd   = "<!--/hub-ctx-->"
)

// OpenCodeAdapter 对接腾讯云常驻 OpenCode v2.4.5 HTTP/SSE 服务（不另存历史副本）
type OpenCodeAdapter struct {
	baseURL string
	authHdr string
	nodes   *NodeManager
	httpCli *http.Client
}

// NewOpenCodeAdapter 创建 OpenCode 适配器
func NewOpenCodeAdapter(baseURL, username, password string, nodes *NodeManager) *OpenCodeAdapter {
	raw := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
	return &OpenCodeAdapter{
		baseURL: strings.TrimRight(baseURL, "/"),
		authHdr: "Basic " + raw,
		nodes:   nodes,
		httpCli: &http.Client{Timeout: 30 * time.Second},
	}
}

func (a *OpenCodeAdapter) Name() string {
	return "opencode"
}

func (a *OpenCodeAdapter) doJSON(ctx context.Context, method, path string, body any, out any) error {
	var bodyReader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.baseURL+path, bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", a.authHdr)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := a.httpCli.Do(req)
	if err != nil {
		return fmt.Errorf("连接 OpenCode 失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("OpenCode 返回 %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("解析 OpenCode 响应失败: %w", err)
		}
	}
	return nil
}

type ocSession struct {
	ID       string         `json:"id"`
	Title    string         `json:"title"`
	Outcome  string         `json:"outcome"`
	Metadata map[string]any `json:"metadata"`
	Time     struct {
		Created int64 `json:"created"`
		Updated int64 `json:"updated"`
		Busy    int64 `json:"busy"`
		Idle    int64 `json:"idle"`
	} `json:"time"`
}

func extractHubBinding(meta map[string]any) (string, string, *ModelRef) {
	nodeID := "mac"
	projectDir := ""
	var model *ModelRef
	if meta == nil {
		return nodeID, projectDir, nil
	}
	hubRaw, ok := meta["hub"].(map[string]any)
	if !ok {
		return nodeID, projectDir, nil
	}
	if v, ok := hubRaw["nodeId"].(string); ok && v != "" {
		nodeID = v
	}
	if v, ok := hubRaw["projectDir"].(string); ok {
		projectDir = v
	}
	if mRaw, ok := hubRaw["model"].(map[string]any); ok {
		pid, _ := mRaw["providerID"].(string)
		mid, _ := mRaw["id"].(string)
		if pid != "" && mid != "" {
			model = &ModelRef{ProviderID: pid, ID: mid}
		}
	}
	return nodeID, projectDir, model
}

func toHubSession(s ocSession) HubSession {
	nodeID, projectDir, model := extractHubBinding(s.Metadata)
	title := strings.TrimSpace(s.Title)
	if title == "" {
		title = "新对话"
	}
	var archived bool
	var archivedAt int64
	if hubRaw, ok := s.Metadata["hub"].(map[string]any); ok {
		if v, ok := hubRaw["archived"].(bool); ok {
			archived = v
		}
		if v, ok := hubRaw["archivedAt"].(float64); ok {
			archivedAt = int64(v)
		}
	}
	return HubSession{
		ID:         s.ID,
		Title:      title,
		CreatedAt:  s.Time.Created,
		UpdatedAt:  s.Time.Updated,
		Busy:       s.Time.Busy > s.Time.Idle,
		Archived:   archived,
		ArchivedAt: archivedAt,
		Outcome:    s.Outcome,
		NodeID:     nodeID,
		ProjectDir: projectDir,
		Model:      model,
		Metadata:   s.Metadata,
	}
}

func (a *OpenCodeAdapter) ListSessions(ctx context.Context) ([]HubSession, error) {
	var resp struct {
		Data []ocSession `json:"data"`
	}
	if err := a.doJSON(ctx, http.MethodGet, "/api/session?limit=100", nil, &resp); err != nil {
		return nil, err
	}
	out := make([]HubSession, 0, len(resp.Data))
	for _, s := range resp.Data {
		out = append(out, toHubSession(s))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt > out[j].UpdatedAt
	})
	return out, nil
}

func (a *OpenCodeAdapter) CreateSession(ctx context.Context, title, nodeID, projectDir string, model *ModelRef) (*HubSession, error) {
	if nodeID == "" {
		nodeID = "mac"
	}
	if strings.TrimSpace(title) == "" {
		title = "新对话"
	}
	var resp struct {
		Data ocSession `json:"data"`
	}
	if err := a.doJSON(ctx, http.MethodPost, "/api/session", map[string]any{"title": title}, &resp); err != nil {
		return nil, err
	}
	sid := resp.Data.ID
	if err := a.applyBinding(ctx, sid, &title, &nodeID, &projectDir, model, nil); err != nil {
		return nil, err
	}
	return a.GetSession(ctx, sid)
}

func (a *OpenCodeAdapter) GetSession(ctx context.Context, id string) (*HubSession, error) {
	var resp struct {
		Data ocSession `json:"data"`
	}
	if err := a.doJSON(ctx, http.MethodGet, "/api/session/"+id, nil, &resp); err != nil {
		return nil, err
	}
	hs := toHubSession(resp.Data)
	return &hs, nil
}

func (a *OpenCodeAdapter) applyBinding(ctx context.Context, id string, title *string, nodeID, projectDir *string, model *ModelRef, existingMeta map[string]any) error {
	meta := map[string]any{}
	for k, v := range existingMeta {
		meta[k] = v
	}
	hub := map[string]any{}
	if prev, ok := meta["hub"].(map[string]any); ok {
		for k, v := range prev {
			hub[k] = v
		}
	}
	if nodeID != nil {
		hub["nodeId"] = *nodeID
	}
	if projectDir != nil {
		hub["projectDir"] = *projectDir
	}
	if model != nil && model.ProviderID != "" && model.ID != "" {
		hub["model"] = map[string]string{
			"providerID": model.ProviderID,
			"id":         model.ID,
		}
	}
	meta["hub"] = hub

	patch := map[string]any{"metadata": meta}
	if title != nil && strings.TrimSpace(*title) != "" {
		patch["title"] = strings.TrimSpace(*title)
	}
	if err := a.doJSON(ctx, http.MethodPatch, "/api/session/"+id, patch, nil); err != nil {
		return err
	}

	// 绑定底层 agent：cloud 用 cloud，个人终端节点统一使用可跨机协同的 all
	if nodeID != nil {
		targetAgent := "all"
		if *nodeID == "cloud" {
			targetAgent = "cloud"
		}
		_ = a.doJSON(ctx, http.MethodPost, "/api/session/"+id+"/agent", map[string]string{"agent": targetAgent}, nil)
	}
	if model != nil && model.ProviderID != "" && model.ID != "" {
		if err := a.doJSON(ctx, http.MethodPost, "/api/session/"+id+"/model", map[string]any{
			"model": map[string]string{
				"providerID": model.ProviderID,
				"id":         model.ID,
			},
		}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (a *OpenCodeAdapter) UpdateSession(ctx context.Context, id string, title *string, nodeID, projectDir *string, model *ModelRef) error {
	cur, err := a.GetSession(ctx, id)
	if err != nil {
		return err
	}
	return a.applyBinding(ctx, id, title, nodeID, projectDir, model, cur.Metadata)
}

func (a *OpenCodeAdapter) SetSessionArchived(ctx context.Context, id string, archived bool) error {
	cur, err := a.GetSession(ctx, id)
	if err != nil {
		return err
	}
	meta := map[string]any{}
	for k, v := range cur.Metadata {
		meta[k] = v
	}
	hub := map[string]any{}
	if prev, ok := meta["hub"].(map[string]any); ok {
		for k, v := range prev {
			hub[k] = v
		}
	}
	hub["archived"] = archived
	if archived {
		hub["archivedAt"] = time.Now().UnixMilli()
	} else {
		delete(hub, "archivedAt")
	}
	meta["hub"] = hub
	return a.doJSON(ctx, http.MethodPatch, "/api/session/"+id, map[string]any{"metadata": meta}, nil)
}

func (a *OpenCodeAdapter) DeleteSession(ctx context.Context, id string) error {
	return a.doJSON(ctx, http.MethodDelete, "/api/session/"+id, nil, nil)
}

func stripHubContextPrefix(text string) string {
	idxStart := strings.Index(text, ctxPrefixStart)
	idxEnd := strings.Index(text, ctxPrefixEnd)
	if idxStart == 0 && idxEnd > idxStart {
		rest := text[idxEnd+len(ctxPrefixEnd):]
		return strings.TrimLeft(rest, "\r\n ")
	}
	return text
}

func (a *OpenCodeAdapter) GetMessages(ctx context.Context, id string) ([]HubMessage, error) {
	var resp struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := a.doJSON(ctx, http.MethodGet, "/api/session/"+id+"/message", nil, &resp); err != nil {
		return nil, err
	}
	msgs := make([]HubMessage, 0, len(resp.Data))
	for _, raw := range resp.Data {
		var head struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			Time struct {
				Created int64 `json:"created"`
			} `json:"time"`
			Text    string `json:"text"`
			Payload *struct {
				Text string `json:"text"`
			} `json:"payload"`
			Model *ModelRef `json:"model"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Content []json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			continue
		}
		switch head.Type {
		case "idle":
			continue
		case "user", "":
			txt := head.Text
			if txt == "" && head.Payload != nil {
				txt = head.Payload.Text
			}
			txt = stripHubContextPrefix(txt)
			if strings.TrimSpace(txt) == "" {
				continue
			}
			msgs = append(msgs, HubMessage{
				ID:        head.ID,
				Role:      "user",
				CreatedAt: head.Time.Created,
				Text:      txt,
			})
		case "error":
			errTxt := "执行出错"
			if head.Error != nil && head.Error.Message != "" {
				errTxt = head.Error.Message
			}
			msgs = append(msgs, HubMessage{
				ID:        head.ID,
				Role:      "error",
				CreatedAt: head.Time.Created,
				Text:      errTxt,
			})
		case "assistant":
			parts := make([]HubPart, 0, len(head.Content))
			for _, pRaw := range head.Content {
				var p struct {
					Type  string `json:"type"`
					Text  string `json:"text"`
					ID    string `json:"id"`
					Name  string `json:"name"`
					State *struct {
						Status  string `json:"status"`
						Input   any    `json:"input"`
						Content []struct {
							Type string `json:"type"`
							Text string `json:"text"`
						} `json:"content"`
						Metadata *struct {
							ToolCalls []struct {
								Tool   string `json:"tool"`
								Status string `json:"status"`
							} `json:"toolCalls"`
						} `json:"metadata"`
					} `json:"state"`
				}
				if err := json.Unmarshal(pRaw, &p); err != nil {
					continue
				}
				switch p.Type {
				case "text":
					if p.Text != "" {
						parts = append(parts, HubPart{Type: "text", Text: p.Text})
					}
				case "reasoning":
					if strings.TrimSpace(p.Text) != "" {
						parts = append(parts, HubPart{Type: "reasoning", Text: p.Text})
					}
				case "tool":
					hp := HubPart{
						Type:     "tool",
						ToolID:   p.ID,
						ToolName: p.Name,
					}
					if p.State != nil {
						hp.Status = p.State.Status
						hp.Input = p.State.Input
						var outBuf strings.Builder
						for _, sc := range p.State.Content {
							if sc.Type == "text" && sc.Text != "" {
								outBuf.WriteString(sc.Text)
							}
						}
						hp.Output = outBuf.String()
						if p.State.Metadata != nil {
							for _, tc := range p.State.Metadata.ToolCalls {
								if tc.Tool != "" {
									hp.SubTools = append(hp.SubTools, tc.Tool)
								}
							}
						}
					}
					parts = append(parts, hp)
				}
			}
			msgs = append(msgs, HubMessage{
				ID:        head.ID,
				Role:      "assistant",
				CreatedAt: head.Time.Created,
				Model:     head.Model,
				Parts:     parts,
			})
		}
	}
	sort.SliceStable(msgs, func(i, j int) bool {
		return msgs[i].CreatedAt < msgs[j].CreatedAt
	})
	return msgs, nil
}

func (a *OpenCodeAdapter) SendPrompt(ctx context.Context, id, text string, model *ModelRef) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("消息内容不能为空")
	}
	sess, err := a.GetSession(ctx, id)
	if err != nil {
		return err
	}
	if model != nil && model.ProviderID != "" && model.ID != "" {
		if err := a.applyBinding(ctx, id, nil, nil, nil, model, sess.Metadata); err != nil {
			return err
		}
	}
	targetAgent := "all"
	if sess.NodeID == "cloud" {
		targetAgent = "cloud"
	}
	_ = a.doJSON(ctx, http.MethodPost, "/api/session/"+id+"/agent", map[string]string{"agent": targetAgent}, nil)

	// 探测当前所有终端实时在线状态，注入干净上下文头（历史读取时自动剥离）
	statuses := a.nodes.ProbeAll(ctx)
	var targetStatus *NodeStatus
	var onlineOthers []string
	for i := range statuses {
		s := &statuses[i]
		if s.ID == sess.NodeID {
			targetStatus = s
		} else if s.Online && s.HasLocalMCP {
			onlineOthers = append(onlineOthers, fmt.Sprintf("%s(%s)", s.Name, s.ID))
		}
	}

	var ctxLines []string
	if targetStatus != nil {
		if targetStatus.Online {
			ctxLines = append(ctxLines, fmt.Sprintf("主目标设备: %s [%s] (当前在线)", targetStatus.Name, targetStatus.ID))
		} else {
			ctxLines = append(ctxLines, fmt.Sprintf("主目标设备: %s [%s] (当前离线/已关机: %s；严禁伪装执行，若任务依赖该设备必须明确停下告知用户设备离线)", targetStatus.Name, targetStatus.ID, targetStatus.StatusText))
		}
	}
	if sess.ProjectDir != "" {
		ctxLines = append(ctxLines, fmt.Sprintf("默认工作项目目录: %s", sess.ProjectDir))
	}
	if len(onlineOthers) > 0 {
		ctxLines = append(ctxLines, fmt.Sprintf("其他当前在线设备: %s（仅在需要或用户要求跨机协同时调用）", strings.Join(onlineOthers, ", ")))
	}
	ctxLines = append(ctxLines, "硬性规则: 禁止扫描 OneDrive/iCloud/CloudStorage 云盘占位目录；禁止静默兜底。")

	// 自动探测并注入目标项目目录下的 AGENTS.md / Agent.md 与可用 Skill 渐进式索引
	if targetStatus == nil || targetStatus.Online {
		if strings.TrimSpace(sess.ProjectDir) != "" {
			rctx, rcancel := context.WithTimeout(ctx, 3500*time.Millisecond)
			rule := a.nodes.ReadProjectAgentMD(rctx, sess.NodeID, sess.ProjectDir)
			rcancel()
			if rule.Found {
				ctxLines = append(ctxLines, fmt.Sprintf("目录级 Agent 规则（已自动从 %s 注入，请严格遵守）:\n<PROJECT_AGENT_RULES path=%q>\n%s\n</PROJECT_AGENT_RULES>", rule.FilePath, rule.FilePath, rule.Content))
			}
		}
		sctx, scancel := context.WithTimeout(ctx, 4000*time.Millisecond)
		sidx := a.nodes.ReadProjectSkills(sctx, sess.NodeID, sess.ProjectDir, false)
		scancel()
		if len(sidx.Skills) > 0 {
			var sb strings.Builder
			sb.WriteString(fmt.Sprintf("可用远程 Skill 索引（按需通过目标电脑读取 SKILL.md 并在目标电脑执行）:\n<REMOTE_SKILLS node=%q count=\"%d\">\n", sess.NodeID, len(sidx.Skills)))
			for _, sk := range sidx.Skills {
				tag := "全局"
				if sk.Scope == "project" {
					tag = "项目"
				}
				sb.WriteString(fmt.Sprintf("- [%s] %s: %s (路径: %s)\n", tag, sk.Name, sk.Description, sk.SkillPath))
			}
			sb.WriteString("</REMOTE_SKILLS>")
			ctxLines = append(ctxLines, sb.String())
		}
	}

	payloadText := fmt.Sprintf("%s[工作上下文]\n%s%s\n%s", ctxPrefixStart, strings.Join(ctxLines, "\n"), ctxPrefixEnd, text)
	return a.doJSON(ctx, http.MethodPost, "/api/session/"+id+"/prompt", map[string]any{
		"text": payloadText,
	}, nil)
}

func (a *OpenCodeAdapter) Interrupt(ctx context.Context, id string) error {
	return a.doJSON(ctx, http.MethodPost, "/api/session/"+id+"/interrupt", map[string]any{}, nil)
}

func (a *OpenCodeAdapter) ListModels(ctx context.Context) ([]HubModel, error) {
	var resp struct {
		Data []struct {
			ID           string `json:"id"`
			ProviderID   string `json:"providerID"`
			Type         string `json:"type"`
			Name         string `json:"name"`
			Enabled      bool   `json:"enabled"`
			Capabilities struct {
				Tools bool `json:"tools"`
			} `json:"capabilities"`
		} `json:"data"`
	}
	if err := a.doJSON(ctx, http.MethodGet, "/api/model", nil, &resp); err != nil {
		return nil, err
	}
	preferred := map[string]int{
		"opencode/deepseek-v4.1-flash-free": 1,
		"opencode/mimo-v2.6-flash-free":     2,
		"opencode/big-pickle":               3,
		"opencode/hy4-flash-free":           4,
		"opencode/flint-40b-free":           5,
	}
	out := make([]HubModel, 0, 64)
	for _, m := range resp.Data {
		if !m.Enabled || m.Type != "chat" || !m.Capabilities.Tools {
			continue
		}
		// 隐藏需特殊订阅且当前未激活失败的 opencode-go 避免误选报错，保留 opencode 与 openrouter
		if m.ProviderID == "opencode-go" {
			continue
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		out = append(out, HubModel{
			ProviderID: m.ProviderID,
			ID:         m.ID,
			Name:       name,
			Free:       strings.HasSuffix(m.ID, "-free") || strings.Contains(m.ID, ":free") || m.ID == "big-pickle",
		})
	}
	sort.Slice(out, func(i, j int) bool {
		ki := out[i].ProviderID + "/" + out[i].ID
		kj := out[j].ProviderID + "/" + out[j].ID
		pi, oki := preferred[ki]
		pj, okj := preferred[kj]
		if oki != okj {
			return oki
		}
		if oki && okj {
			return pi < pj
		}
		if out[i].Free != out[j].Free {
			return out[i].Free
		}
		return ki < kj
	})
	return out, nil
}

func (a *OpenCodeAdapter) StreamEvents(ctx context.Context, w io.Writer, flusher func()) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/api/event", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", a.authHdr)
	req.Header.Set("Accept", "text/event-stream")
	// SSE 长连接不设短超时
	streamCli := &http.Client{}
	resp, err := streamCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("OpenCode SSE 返回 %d", resp.StatusCode)
	}

	lineCh := make(chan string, 64)
	errCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for sc.Scan() {
			lineCh <- sc.Text()
		}
		if err := sc.Err(); err != nil {
			errCh <- err
		} else {
			errCh <- io.EOF
		}
	}()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errCh:
			return err
		case <-ticker.C:
			if _, werr := io.WriteString(w, ": heartbeat\n\n"); werr != nil {
				return werr
			}
			flusher()
		case ln := <-lineCh:
			if _, werr := io.WriteString(w, ln+"\n"); werr != nil {
				return werr
			}
			if ln == "" {
				flusher()
			}
		}
	}
}
