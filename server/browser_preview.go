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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// BrowserPreviewProxy 通过已接入的各节点 chrome-devtools MCP（CDP），为前端提供零扩展、共享桌面 Chrome 真实登录态的悬浮调试窗 API
type BrowserPreviewProxy struct {
	nodes   *NodeManager
	httpCli *http.Client
}

type browserPageItem struct {
	ID       int    `json:"id"`
	Title    string `json:"title"`
	URL      string `json:"url"`
	Selected bool   `json:"selected"`
}

type mcpContentItem struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
}

func NewBrowserPreviewProxy(nodes *NodeManager) *BrowserPreviewProxy {
	return &BrowserPreviewProxy{
		nodes: nodes,
		httpCli: &http.Client{
			Timeout: 20 * time.Second,
		},
	}
}

func (b *BrowserPreviewProxy) resolveNode(nodeID string) (NodeConfig, error) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		// 默认优先选择第一个接入了本地 MCP 的远端设备
		for _, n := range b.nodes.ListNodes() {
			if n.HasLocalMCP && strings.TrimSpace(n.BaseURL) != "" {
				return n, nil
			}
		}
		nodeID = b.nodes.DefaultNodeID()
	}
	cfg, ok := b.nodes.ResolveNode(nodeID)
	if !ok {
		return NodeConfig{}, fmt.Errorf("未找到目标设备: %s", nodeID)
	}
	if !cfg.HasLocalMCP || strings.TrimSpace(cfg.BaseURL) == "" {
		return NodeConfig{}, fmt.Errorf("设备 %s 未接入桌面 Chrome 调试服务", cfg.Name)
	}
	return cfg, nil
}

// callChromeTool 调用目标机 mcp-proxy 暴露的 /chrome-devtools/mcp 工具，兼容 JSON 与大体积 SSE 图像响应
func (b *BrowserPreviewProxy) callChromeTool(ctx context.Context, cfg NodeConfig, toolName string, arguments map[string]any) ([]mcpContentItem, error) {
	endpoint := strings.TrimRight(cfg.BaseURL, "/") + "/chrome-devtools/mcp"
	var sessionID string

	callRPC := func(payload any) ([]byte, error) {
		rawReq, _ := json.Marshal(payload)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(rawReq))
		if err != nil {
			return nil, err
		}
		if cfg.Token != "" {
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}

		resp, err := b.httpCli.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s Chrome 调试通道离线或不可达: %w", cfg.Name, err)
		}
		defer resp.Body.Close()
		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			sessionID = sid
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
		if err != nil {
			return nil, fmt.Errorf("读取 %s Chrome 响应失败: %w", cfg.Name, err)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s Chrome 调试服务返回 HTTP %d: %s", cfg.Name, resp.StatusCode, truncateRunes(string(body), 180))
		}
		ct := resp.Header.Get("Content-Type")
		if strings.Contains(ct, "text/event-stream") || bytes.HasPrefix(bytes.TrimSpace(body), []byte("event:")) || bytes.HasPrefix(bytes.TrimSpace(body), []byte("data:")) {
			sc := bufio.NewScanner(bytes.NewReader(body))
			sc.Buffer(make([]byte, 64*1024), 10*1024*1024)
			var lastData string
			for sc.Scan() {
				ln := sc.Text()
				if strings.HasPrefix(ln, "data:") {
					lastData = strings.TrimSpace(strings.TrimPrefix(ln, "data:"))
				}
			}
			if lastData != "" {
				return []byte(lastData), nil
			}
		}
		return body, nil
	}

	if _, err := callRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "link-browser-dock", "version": "1.0"},
		},
	}); err != nil {
		return nil, err
	}

	raw, err := callRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": arguments,
		},
	})
	if err != nil {
		return nil, err
	}
	var rpcResp struct {
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
		Result struct {
			IsError bool             `json:"isError"`
			Content []mcpContentItem `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &rpcResp); err != nil {
		return nil, fmt.Errorf("解析 Chrome MCP 返回失败: %w", err)
	}
	if rpcResp.Error != nil {
		return nil, errors.New(rpcResp.Error.Message)
	}
	if rpcResp.Result.IsError {
		var sb strings.Builder
		for _, c := range rpcResp.Result.Content {
			if c.Type == "text" {
				sb.WriteString(c.Text)
			}
		}
		msg := strings.TrimSpace(sb.String())
		if msg == "" {
			msg = "Chrome DevTools 工具执行失败"
		}
		return nil, errors.New(msg)
	}
	return rpcResp.Result.Content, nil
}

func joinMCPText(items []mcpContentItem) string {
	var sb strings.Builder
	for _, it := range items {
		if it.Type == "text" && it.Text != "" {
			if sb.Len() > 0 {
				sb.WriteString("\n")
			}
			sb.WriteString(it.Text)
		}
	}
	return strings.TrimSpace(sb.String())
}

var chromePageLineRe = regexp.MustCompile(`^(\d+):\s+(.*?)\s+\(([^()]*)\)(\s+\[selected\])?\s*$`)

// parseChromePagesList 解析 chrome-devtools-mcp list_pages 返回的纯文本标签页列表
func parseChromePagesList(raw string) []browserPageItem {
	var pages []browserPageItem
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		m := chromePageLineRe.FindStringSubmatch(line)
		if len(m) < 4 {
			// 兼容标题为空或括号嵌套的 URL 行：兜底按首冒号与最后一个 (...) 拆分
			colonIdx := strings.Index(line, ":")
			if colonIdx <= 0 {
				continue
			}
			id, err := strconv.Atoi(strings.TrimSpace(line[:colonIdx]))
			if err != nil {
				continue
			}
			rest := strings.TrimSpace(line[colonIdx+1:])
			selected := false
			if strings.HasSuffix(rest, "[selected]") {
				selected = true
				rest = strings.TrimSpace(strings.TrimSuffix(rest, "[selected]"))
			}
			lp := strings.LastIndex(rest, "(")
			rp := strings.LastIndex(rest, ")")
			if lp >= 0 && rp > lp {
				title := strings.TrimSpace(rest[:lp])
				u := strings.TrimSpace(rest[lp+1 : rp])
				if title == "" {
					title = u
				}
				pages = append(pages, browserPageItem{ID: id, Title: title, URL: u, Selected: selected})
			}
			continue
		}
		id, err := strconv.Atoi(m[1])
		if err != nil {
			continue
		}
		title := strings.TrimSpace(m[2])
		u := strings.TrimSpace(m[3])
		if title == "" {
			title = u
		}
		pages = append(pages, browserPageItem{
			ID:       id,
			Title:    title,
			URL:      u,
			Selected: strings.TrimSpace(m[4]) != "",
		})
	}
	return pages
}

func (b *BrowserPreviewProxy) HandleListPages(w http.ResponseWriter, r *http.Request) {
	cfg, err := b.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	items, err := b.callChromeTool(ctx, cfg, "list_pages", map[string]any{})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	pages := parseChromePagesList(joinMCPText(items))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"nodeId":   cfg.ID,
		"nodeName": cfg.Name,
		"pages":    pages,
	})
}

func (b *BrowserPreviewProxy) HandleNewPage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Node string `json:"node"`
		URL  string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	cfg, err := b.resolveNode(req.Node)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	targetURL := strings.TrimSpace(req.URL)
	if targetURL == "" {
		targetURL = "about:blank"
	} else if !strings.Contains(targetURL, "://") && targetURL != "about:blank" {
		targetURL = "https://" + targetURL
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	items, err := b.callChromeTool(ctx, cfg, "new_page", map[string]any{
		"url":        targetURL,
		"background": true,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	pages := parseChromePagesList(joinMCPText(items))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pages": pages})
}

func (b *BrowserPreviewProxy) HandleNavigate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Node   string `json:"node"`
		PageID int    `json:"pageId"`
		Type   string `json:"type"` // url | back | forward | reload
		URL    string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	cfg, err := b.resolveNode(req.Node)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.PageID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少有效 pageId"})
		return
	}
	navType := strings.TrimSpace(req.Type)
	if navType == "" {
		navType = "url"
	}
	args := map[string]any{
		"pageId": req.PageID,
		"type":   navType,
	}
	if navType == "url" {
		u := strings.TrimSpace(req.URL)
		if u == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少目标网址"})
			return
		}
		if !strings.Contains(u, "://") && !strings.HasPrefix(u, "about:") {
			u = "https://" + u
		}
		args["url"] = u
	}
	ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
	defer cancel()
	if _, err := b.callChromeTool(ctx, cfg, "navigate_page", args); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (b *BrowserPreviewProxy) HandleScreenshot(w http.ResponseWriter, r *http.Request) {
	cfg, err := b.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	pageID, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("pageId")))
	if err != nil || pageID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少有效 pageId"})
		return
	}
	q := 68
	if qv, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("q"))); err == nil && qv >= 20 && qv <= 95 {
		q = qv
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	items, err := b.callChromeTool(ctx, cfg, "take_screenshot", map[string]any{
		"pageId":  pageID,
		"format":  "jpeg",
		"quality": q,
	})
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	for _, it := range items {
		if it.Type == "image" && it.Data != "" {
			imgBytes, derr := base64.StdEncoding.DecodeString(it.Data)
			if derr != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": "解码截图数据失败"})
				return
			}
			mt := it.MimeType
			if mt == "" {
				mt = "image/jpeg"
			}
			w.Header().Set("Content-Type", mt)
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Length", strconv.Itoa(len(imgBytes)))
			_, _ = w.Write(imgBytes)
			return
		}
	}
	writeJSON(w, http.StatusBadGateway, map[string]any{"error": "Chrome 未返回图像帧（可能为空白系统页或受限内部页）"})
}

func (b *BrowserPreviewProxy) HandleInteract(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Node      string  `json:"node"`
		PageID    int     `json:"pageId"`
		Action    string  `json:"action"` // click | scroll | type | key
		NX        float64 `json:"nx"`
		NY        float64 `json:"ny"`
		DeltaY    float64 `json:"deltaY"`
		Text      string  `json:"text"`
		Key       string  `json:"key"`
		SubmitKey string  `json:"submitKey"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	cfg, err := b.resolveNode(req.Node)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	if req.PageID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少有效 pageId"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	switch req.Action {
	case "click":
		// 在真实 Chrome 视口对应归一化坐标处触发原生指针与点击事件，并聚焦可输入控件
		fn := fmt.Sprintf(`() => {
			const x = Math.round(Math.max(0, Math.min(1, %.5f)) * window.innerWidth);
			const y = Math.round(Math.max(0, Math.min(1, %.5f)) * window.innerHeight);
			const el = document.elementFromPoint(x, y);
			if (!el) return { ok: false, x, y };
			const opts = { bubbles: true, cancelable: true, view: window, clientX: x, clientY: y, button: 0, buttons: 1 };
			try { el.dispatchEvent(new PointerEvent("pointerdown", opts)); } catch {}
			try { el.dispatchEvent(new MouseEvent("mousedown", opts)); } catch {}
			if (typeof el.focus === "function") { try { el.focus(); } catch {} }
			try { el.dispatchEvent(new PointerEvent("pointerup", { ...opts, buttons: 0 })); } catch {}
			try { el.dispatchEvent(new MouseEvent("mouseup", { ...opts, buttons: 0 })); } catch {}
			try { el.click(); } catch {}
			const tag = (el.tagName || "").toLowerCase();
			const isInput = tag === "input" || tag === "textarea" || el.isContentEditable;
			return { ok: true, x, y, tag, isInput };
		}`, req.NX, req.NY)
		items, err := b.callChromeTool(ctx, cfg, "evaluate_script", map[string]any{
			"pageId":           req.PageID,
			"function":         fn,
			"waitForStableDom": false,
		})
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": joinMCPText(items)})
	case "scroll":
		fn := fmt.Sprintf(`() => {
			const x = Math.round(Math.max(0, Math.min(1, %.5f)) * window.innerWidth);
			const y = Math.round(Math.max(0, Math.min(1, %.5f)) * window.innerHeight);
			const dy = %.1f;
			let el = document.elementFromPoint(x, y);
			while (el && el !== document.body && el !== document.documentElement) {
				const st = getComputedStyle(el);
				if ((st.overflowY === "auto" || st.overflowY === "scroll") && el.scrollHeight > el.clientHeight + 4) {
					el.scrollTop += dy;
					return { ok: true, target: el.tagName };
				}
				el = el.parentElement;
			}
			window.scrollBy({ top: dy, behavior: "instant" });
			return { ok: true, target: "window" };
		}`, req.NX, req.NY, req.DeltaY)
		if _, err := b.callChromeTool(ctx, cfg, "evaluate_script", map[string]any{
			"pageId":           req.PageID,
			"function":         fn,
			"waitForStableDom": false,
		}); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "type":
		args := map[string]any{
			"pageId": req.PageID,
			"text":   req.Text,
		}
		if strings.TrimSpace(req.SubmitKey) != "" {
			args["submitKey"] = req.SubmitKey
		}
		if _, err := b.callChromeTool(ctx, cfg, "type_text", args); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	case "key":
		if strings.TrimSpace(req.Key) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少按键名称"})
			return
		}
		if _, err := b.callChromeTool(ctx, cfg, "press_key", map[string]any{
			"pageId": req.PageID,
			"key":    req.Key,
		}); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "不支持的交互动作"})
	}
}

func (b *BrowserPreviewProxy) HandleDevTools(w http.ResponseWriter, r *http.Request) {
	cfg, err := b.resolveNode(r.URL.Query().Get("node"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	pageID, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("pageId")))
	if err != nil || pageID <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少有效 pageId"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	var consoleText, networkText string
	var consoleErr, networkErr error

	wg.Add(2)
	go func() {
		defer wg.Done()
		items, e := b.callChromeTool(ctx, cfg, "list_console_messages", map[string]any{
			"pageId":   pageID,
			"pageSize": 35,
		})
		if e != nil {
			consoleErr = e
			return
		}
		consoleText = joinMCPText(items)
	}()
	go func() {
		defer wg.Done()
		items, e := b.callChromeTool(ctx, cfg, "list_network_requests", map[string]any{
			"pageId":   pageID,
			"pageSize": 35,
		})
		if e != nil {
			networkErr = e
			return
		}
		networkText = joinMCPText(items)
	}()
	wg.Wait()

	if consoleErr != nil && networkErr != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": consoleErr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"consoleText": consoleText,
		"networkText": networkText,
	})
}
