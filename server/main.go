package main

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed web/*
var webFS embed.FS

// computeWebVersion 计算内嵌前端资源摘要作为热更新版本标识
func computeWebVersion(fsys fs.FS) string {
	sub, err := fs.Sub(fsys, "web")
	if err != nil {
		return "unknown"
	}
	var names []string
	_ = fs.WalkDir(sub, ".", func(p string, d fs.DirEntry, werr error) error {
		if werr == nil && !d.IsDir() {
			names = append(names, p)
		}
		return nil
	})
	sort.Strings(names)
	h := sha256.New()
	for _, name := range names {
		_, _ = h.Write([]byte(name))
		if b, rerr := fs.ReadFile(sub, name); rerr == nil {
			_, _ = h.Write(b)
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gw          *gzip.Writer
	wroteHeader bool
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	g.Header().Del("Content-Length")
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	return g.gw.Write(p)
}

// gzipMiddleware 对普通 JSON 与静态资源启用 gzip 压缩；严格跳过 WebSocket 与 SSE 长连接
func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/hub/api/ws" || p == "/hub/api/rdp/ws" || p == "/hub/api/events" ||
			p == "/hub/api/rdp/files/download" || p == "/hub/api/rdp/files/upload" ||
			strings.HasPrefix(p, "/hub/api/media/") ||
			strings.HasPrefix(p, "/hub/api/updates/download/") ||
			strings.HasSuffix(p, ".woff2") ||
			!strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Add("Vary", "Accept-Encoding")
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length")
		gw, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		defer gw.Close()
		next.ServeHTTP(&gzipResponseWriter{ResponseWriter: w, gw: gw}, r)
	})
}

func truncateStr(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

func compactStepsSlice(raw any) []map[string]any {
	var items []map[string]any
	switch arr := raw.(type) {
	case []any:
		items = make([]map[string]any, 0, len(arr))
		for _, it := range arr {
			if m, ok := it.(map[string]any); ok {
				items = append(items, m)
			}
		}
	case []map[string]any:
		items = arr
	default:
		return nil
	}
	if len(items) == 0 {
		return nil
	}
	limit := len(items)
	if limit > 24 {
		limit = 24
	}
	res := make([]map[string]any, 0, limit)
	for _, m := range items[:limit] {
		entry := make(map[string]any, 2)
		if title, ok := m["title"].(string); ok && strings.TrimSpace(title) != "" {
			entry["title"] = truncateStr(strings.TrimSpace(title), 140)
		} else if step, ok := m["step"].(string); ok && strings.TrimSpace(step) != "" {
			entry["title"] = truncateStr(strings.TrimSpace(step), 140)
		}
		if status, ok := m["status"].(string); ok && strings.TrimSpace(status) != "" {
			entry["status"] = strings.TrimSpace(status)
		}
		if len(entry) > 0 {
			res = append(res, entry)
		}
	}
	if len(res) == 0 {
		return nil
	}
	return res
}

func compactToolInput(raw any) any {
	if raw == nil {
		return nil
	}
	var obj map[string]any
	switch v := raw.(type) {
	case map[string]any:
		obj = v
	case string:
		var parsed map[string]any
		if json.Unmarshal([]byte(v), &parsed) != nil {
			return truncateStr(v, 140)
		}
		obj = parsed
	default:
		return nil
	}
	out := make(map[string]any, 6)
	for _, k := range []string{"ServerName", "ToolName", "Path", "AbsolutePath", "TargetFile", "file_path", "path", "CommandLine", "DirectoryPath", "SearchDirectory", "Query", "Pattern"} {
		if val, ok := obj[k]; ok && val != nil {
			if sv, ok2 := val.(string); ok2 {
				out[k] = truncateStr(sv, 120)
			} else {
				out[k] = val
			}
		}
	}
	// 保留步骤清单与执行方案摘要，确保历史会话刷新与 WS 同步后仍可直接渲染节点进度卡与方案卡
	if steps := compactStepsSlice(obj["steps"]); len(steps) > 0 {
		out["steps"] = steps
	}
	if expl, ok := obj["explanation"].(string); ok && strings.TrimSpace(expl) != "" {
		out["explanation"] = truncateStr(strings.TrimSpace(expl), 240)
	}
	if planRaw, ok := obj["plan"]; ok && planRaw != nil {
		switch pv := planRaw.(type) {
		case string:
			if strings.TrimSpace(pv) != "" {
				out["plan"] = truncateStr(pv, 4000)
			}
		case []any, []map[string]any:
			if steps := compactStepsSlice(pv); len(steps) > 0 {
				out["plan"] = steps
			}
		}
	}
	if args, ok := obj["Arguments"].(map[string]any); ok {
		compactArgs := make(map[string]any, 2)
		for _, k := range []string{"path", "Path", "CommandLine", "command", "url", "app", "window_id", "query"} {
			if val, ok2 := args[k]; ok2 && val != nil {
				if sv, ok3 := val.(string); ok3 {
					compactArgs[k] = truncateStr(sv, 100)
				} else {
					compactArgs[k] = val
				}
				break
			}
		}
		if len(compactArgs) > 0 {
			out["Arguments"] = compactArgs
		}
	}
	return out
}

// compactMessagesForLite 生成轻量消息副本：裁剪工具大段参数/输出，正文和思考文本保持完整
func compactMessagesForLite(msgs []HubMessage) []HubMessage {
	out := make([]HubMessage, len(msgs))
	for i, m := range msgs {
		cp := m
		if len(m.Parts) > 0 {
			cp.Parts = make([]HubPart, len(m.Parts))
			for j, p := range m.Parts {
				if p.Type == "tool" {
					p.Input = compactToolInput(p.Input)
					p.Output = ""
					p.DetailOmitted = true
				}
				if len(p.SubTools) > 0 {
					p.SubTools = append([]string(nil), p.SubTools...)
				}
				cp.Parts[j] = p
			}
		}
		out[i] = cp
	}
	return out
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// stagedBinaryPath 返回预发布新版本二进制文件路径（优先环境变量，默认当前可执行文件加 .new 后缀）
func stagedBinaryPath() string {
	if v := strings.TrimSpace(os.Getenv("AGENTHUB_STAGED_BINARY")); v != "" {
		return v
	}
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return ""
	}
	return exe + ".new"
}

// hasStagedUpdate 检查是否存在待切换的非空预发布新版本文件
func hasStagedUpdate(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular() && info.Size() > 0
}

// buildHealthzPayload 构造健康检查响应（不含敏感会话内容，可供防打断热更新脚本轮询活跃会话数）
func buildHealthzPayload(brain AgentAdapter, frontendVersion, stagedBin string) map[string]any {
	busySupported := false
	busyCount := 0
	if bp, ok := brain.(BusyStatusProvider); ok {
		busySupported = true
		busyCount = len(bp.BusySessions())
	}
	return map[string]any{
		"status":          "ok",
		"adapter":         brain.Name(),
		"frontendVersion": frontendVersion,
		"busySupported":   busySupported,
		"busyCount":       busyCount,
		"pendingUpdate":   hasStagedUpdate(stagedBin),
	}
}

// 以首条已显示消息为锚点向前翻页，期间追加新消息也不会改变分页边界。
func messageWindow(msgs []HubMessage, before string, limit int) ([]HubMessage, bool, bool) {
	end := len(msgs)
	if before != "" {
		for end > 0 && msgs[end-1].ID != before {
			end--
		}
		if end == 0 {
			return nil, false, false
		}
		end--
	}
	if limit > 0 && end > limit {
		return msgs[end-limit : end], true, true
	}
	return msgs[:end], false, true
}

func main() {
	listenAddr := envOr("AGENTHUB_LISTEN", "127.0.0.1:4100")
	opencodeURL := envOr("OPENCODE_URL", "http://127.0.0.1:4096")
	opencodeUser := envOr("OPENCODE_SERVER_USERNAME", "opencode")
	opencodePass := envOr("OPENCODE_SERVER_PASSWORD", "")
	if opencodePass == "" {
		log.Fatal("缺少环境变量 OPENCODE_SERVER_PASSWORD，拒绝启动")
	}
	macToken := strings.TrimSpace(os.Getenv("MAC_MCP_TOKEN"))
	winToken := strings.TrimSpace(os.Getenv("WIN_MCP_TOKEN"))
	favPath := envOr("AGENTHUB_FAVORITES_PATH", "/opt/remote-agent-hub/hub-favorites.json")
	autoPath := envOr("AGENTHUB_AUTOMATIONS_PATH", filepath.Join(filepath.Dir(favPath), "hub-automations.json"))
	todoPath := envOr("AGENTHUB_TODOS_PATH", filepath.Join(filepath.Dir(favPath), "hub-todos.json"))
	assistantsPath := envOr("AGENTHUB_ASSISTANTS_PATH", filepath.Join(filepath.Dir(favPath), "hub-assistants.json"))
	mediaDir := envOr("AGENTHUB_MEDIA_DIR", filepath.Join(filepath.Dir(favPath), "media"))
	updatesDir := envOr("AGENTHUB_UPDATES_DIR", filepath.Join(filepath.Dir(favPath), "updates"))
	chatsDir := envOr("AGENTHUB_CHATS_DIR", "/opt/remote-agent-hub/chats")
	workspace := envOr("AGY_WORKSPACE", "/opt/remote-agent-hub/workspace")
	assistantsDir := envOr("AGENTHUB_ASSISTANTS_DIR", filepath.Join(workspace, "assistants"))
	adapterName := strings.ToLower(envOr("AGENTHUB_ADAPTER", "opencode"))
	if err := os.MkdirAll(filepath.Dir(favPath), 0700); err != nil {
		log.Fatalf("创建数据目录失败: %v", err)
	}

	auth := NewAuthManager(opencodePass)
	nodesPath := envOr("AGENTHUB_NODES_PATH", filepath.Join(filepath.Dir(favPath), "hub-nodes.json"))
	agyMCPPath := strings.TrimSpace(os.Getenv("AGY_MCP_CONFIG_PATH"))
	if agyMCPPath == "" && adapterName == "agy" {
		if _, err := os.Stat("/root/.gemini/config/mcp_config.json"); err == nil {
			agyMCPPath = "/root/.gemini/config/mcp_config.json"
		}
	}
	nodes := NewNodeManager(macToken, winToken, favPath)
	if err := nodes.ConfigurePersistence(nodesPath, agyMCPPath); err != nil {
		log.Printf("初始化设备配置存储失败（回退默认配置）: %v", err)
	}
	rdp := NewRDPProxy(nodes)
	browserPreview := NewBrowserPreviewProxy(nodes)
	uploads := NewTempUploadStore("/tmp/agenthub-uploads")
	go uploads.StartCleaner(context.Background())

	mediaMaxBytes := int64(defaultMediaMaxBytes)
	if v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("AGENTHUB_MEDIA_MAX_BYTES")), 10, 64); err == nil && v > 0 {
		mediaMaxBytes = v
	}
	mediaRateBytes := int64(defaultMediaRateBytesPerSec)
	if v, err := strconv.ParseInt(strings.TrimSpace(os.Getenv("AGENTHUB_MEDIA_RATE_KBPS")), 10, 64); err == nil && v > 0 {
		mediaRateBytes = v * 1024
	}
	mediaStore := NewMediaStore(mediaDir, mediaMaxBytes, defaultMediaMaxTotalBytes, mediaRateBytes)
	go mediaStore.StartCleaner(context.Background())
	clientUpdates := NewClientUpdateStore(updatesDir)

	var brain AgentAdapter
	switch adapterName {
	case "agy", "codex":
		var hub *CLIHub
		if adapterName == "agy" {
			hub = NewAGYAdapter(envOr("AGY_BIN", "/root/.local/bin/agy"), workspace,
				envOr("AGY_PROXY_URL", "http://127.0.0.1:17890"), chatsDir, nodes)
		}
		model := strings.TrimSpace(os.Getenv("LINK_CODEX_MODEL"))
		if adapterName == "codex" && model == "" {
			log.Fatal("Codex 引擎需要指定 LINK_CODEX_MODEL")
		}
		if model != "" {
			codex := &codexRuntime{
				bin: envOr("LINK_CODEX_BIN", "codex"), workspace: workspace, nodes: nodes,
				home: os.Getenv("LINK_CODEX_HOME"), proxy: os.Getenv("LINK_CODEX_PROXY_URL"),
				model: model, effort: envOr("LINK_CODEX_EFFORT", "medium"),
				efforts: strings.Split(os.Getenv("LINK_CODEX_EFFORTS"), ","),
			}
			if hub == nil {
				hub = newCLIHub("codex", codex, workspace, chatsDir, nodes)
			} else {
				hub.engines["codex"] = codex
			}
		}
		hub.SetUploadStore(uploads)
		brain = hub
	case "opencode":
		brain = NewOpenCodeAdapter(opencodeURL, opencodeUser, opencodePass, nodes)
	default:
		log.Fatalf("未识别的 AGENTHUB_ADAPTER: %s", adapterName)
	}
	archive, err := NewChatArchive(chatsDir)
	if err != nil {
		log.Fatalf("初始化对话归档目录失败: %v", err)
	}
	automations, err := NewAutomationManager(autoPath, brain, nodes, archive)
	if err != nil {
		log.Fatalf("初始化云端自动化调度器失败: %v", err)
	}
	notepadPath := envOr("AGENTHUB_AUTOMATION_NOTEPAD_PATH", filepath.Join(filepath.Dir(favPath), "data", "automation-notepad.json"))
	if err := automations.SetNotepadPath(notepadPath); err != nil {
		log.Fatalf("初始化自动化游标存储失败: %v", err)
	}
	todos, err := NewTodoManager(todoPath, brain)
	if err != nil {
		log.Fatalf("初始化待办与通知管理器失败: %v", err)
	}
	automations.SetTodos(todos)
	assistants, err := NewAssistantManager(assistantsPath, assistantsDir, brain)
	if err != nil {
		log.Fatalf("初始化专属 AI 助理管理器失败: %v", err)
	}
	assistants.SetWorkspaceDeps(todos, automations)
	assistants.SetNodes(nodes)
	ftsBin := envOr("LINK_FTS_BIN", defaultFTSBinPath)
	ftsDB := envOr("LINK_FTS_DB", filepath.Join(filepath.Dir(favPath), "data", "search_index.sqlite3"))
	ftsIndexer := NewFTSIndexer(ftsBin, ftsDB, chatsDir, assistantsDir, assistantsPath)
	assistants.SetFTSIndexer(ftsIndexer)
	if _, cerr := assistants.EnsureChiefAssistant(); cerr != nil {
		log.Printf("[assistants] 初始化终极随身总管失败: %v", cerr)
	}
	var voiceHub *VoiceHub
	if hub, ok := brain.(*CLIHub); ok {
		hub.SetAssistants(assistants)
		hub.SetFTSIndexer(ftsIndexer)
		hub.SetArchive(archive)
		hub.SetPruneProtector(func() map[string]struct{} {
			protected := make(map[string]struct{})
			for _, sid := range assistants.ProtectedSessionIDs() {
				protected[sid] = struct{}{}
			}
			for _, au := range automations.List() {
				if au == nil {
					continue
				}
				if sid := strings.TrimSpace(au.SessionID); sid != "" {
					protected[sid] = struct{}{}
				}
				if sid := strings.TrimSpace(au.OriginSessionID); sid != "" {
					protected[sid] = struct{}{}
				}
				if au.Enabled {
					if sid := strings.TrimSpace(au.LastSessionID); sid != "" {
						protected[sid] = struct{}{}
					}
				}
			}
			return protected
		})
		vh, verr := NewVoiceHub(
			filepath.Join(filepath.Dir(favPath), "hub-voice.json"),
			filepath.Join(filepath.Dir(favPath), "hub-voice-log.json"),
			hub, assistants, todos, nodes,
		)
		if verr != nil {
			log.Printf("[voice] 初始化随身语音中枢失败: %v", verr)
		} else {
			voiceHub = vh
			hub.SetVoiceObserver(voiceHub)
		}
	}
	mailer := NewNoticeMailerFromEnv()
	todos.SetMailer(mailer)
	if mailer.Enabled() {
		log.Printf("[mailer] 已启用云端通知自动发邮件，默认收件人: %s", mailer.Status().To)
	}
	autoCtx, autoCancel := context.WithCancel(context.Background())
	defer autoCancel()
	if hub, ok := brain.(*CLIHub); ok {
		hub.PruneHiddenSessions(time.Now())
		go hub.StartHiddenSessionCleaner(autoCtx)
	}
	ftsIndexer.TriggerFullSync()
	go automations.Start(autoCtx)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		archive.SyncAll(ctx, brain)
	}()
	// 启动时异步预热模型列表与账户额度，避免客户端首屏等待或超时
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()
		if _, err := brain.ListModels(ctx); err != nil {
			log.Printf("预热模型列表失败: %v", err)
		}
		if qp, ok := brain.(QuotaProvider); ok {
			if _, err := qp.GetQuota(ctx, true); err != nil {
				log.Printf("预热额度查询失败: %v", err)
			}
		}
	}()
	go archive.StartEventWatcher(context.Background(), brain)

	frontendVersion := computeWebVersion(webFS)
	stagedBin := stagedBinaryPath()
	mux := http.NewServeMux()
	work, err := openWorkStore(filepath.Join(filepath.Dir(favPath), "hub-continuity.json"))
	if err != nil {
		log.Fatalf("读取工作进度失败: %v", err)
	}
	work.register(mux, auth, nodes, brain)
	assistants.RegisterRoutes(mux, auth, archive)
	if voiceHub != nil {
		voiceHub.RegisterRoutes(mux, auth)
	}

	// 健康检查（不含敏感数据；公开活跃会话数与预发布版本状态供防打断热更新脚本轮询）
	mux.HandleFunc("GET /hub/healthz", func(w http.ResponseWriter, r *http.Request) {
		health := buildHealthzPayload(brain, frontendVersion, stagedBin)
		health["activeRdp"] = rdp.active.Load()
		writeJSON(w, http.StatusOK, health)
	})

	// 系统运行态与防打断安全热更新接口
	mux.HandleFunc("GET /hub/api/system/status", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		busySupported := false
		busySessions := make([]BusySessionInfo, 0)
		if bp, ok := brain.(BusyStatusProvider); ok {
			busySupported = true
			if list := bp.BusySessions(); list != nil {
				busySessions = list
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"adapter":         brain.Name(),
			"frontendVersion": frontendVersion,
			"busySupported":   busySupported,
			"busyCount":       len(busySessions),
			"activeRdp":       rdp.active.Load(),
			"busySessions":    busySessions,
			"pendingUpdate":   hasStagedUpdate(stagedBin),
			"serverTime":      time.Now().UnixMilli(),
		})
	}))
	mux.HandleFunc("POST /hub/api/system/apply-update", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if !hasStagedUpdate(stagedBin) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前没有待生效的预发布新版本文件"})
			return
		}
		reloadScript := envOr("AGENTHUB_RELOAD_SCRIPT", "/usr/local/bin/link-safe-reload")
		if info, err := os.Stat(reloadScript); err != nil || info.IsDir() {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "未找到安全热更新脚本: " + reloadScript})
			return
		}
		systemdRun, err := exec.LookPath("systemd-run")
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "当前环境缺少 systemd-run，无法脱离服务 cgroup 安全触发热更新"})
			return
		}
		unitName := fmt.Sprintf("link-hub-safe-reload-%d", time.Now().Unix())
		cmd := exec.Command(systemdRun, "--unit="+unitName, "--collect", "--no-block", reloadScript)
		out, err := cmd.CombinedOutput()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{
				"error": fmt.Sprintf("启动安全热更新任务失败: %v (%s)", err, strings.TrimSpace(string(out))),
			})
			return
		}
		busyCount := 0
		if bp, ok := brain.(BusyStatusProvider); ok {
			busyCount = len(bp.BusySessions())
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"unit":      unitName,
			"busyCount": busyCount,
			"message":   "已提交防打断安全更新任务，将在所有活跃会话完全空闲后自动切换并重启",
		})
	}))

	// 登录状态、登录与退出
	mux.HandleFunc("GET /hub/api/auth/me", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"authenticated": auth.IsAuthenticated(r)})
	})
	mux.HandleFunc("POST /hub/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		if !auth.CheckPassword(req.Password) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "访问密码不正确"})
			return
		}
		auth.IssueCookie(w, r)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("POST /hub/api/auth/logout", func(w http.ResponseWriter, r *http.Request) {
		auth.ClearCookie(w)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// 终端节点探测、动态设备管理与目录浏览
	mux.HandleFunc("GET /hub/api/nodes", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes.ProbeAll(r.Context())})
	}))
	mux.HandleFunc("POST /hub/api/nodes", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req NodeCreateInput
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		cfg, setup, err := nodes.CreateNode(req)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{
			"node":  cfg,
			"setup": setup,
			"nodes": nodes.ProbeAll(r.Context()),
		})
	}))
	mux.HandleFunc("PATCH /hub/api/nodes/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		nodeID := r.PathValue("id")
		var req NodeUpdateInput
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		cfg, setup, err := nodes.UpdateNode(nodeID, req)
		if err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "未找到设备") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"node":  cfg,
			"setup": setup,
			"nodes": nodes.ProbeAll(r.Context()),
		})
	}))
	mux.HandleFunc("DELETE /hub/api/nodes/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		nodeID := r.PathValue("id")
		if err := nodes.DeleteNode(nodeID); err != nil {
			status := http.StatusBadRequest
			if strings.Contains(err.Error(), "未找到设备") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"nodes": nodes.ProbeAll(r.Context()),
		})
	}))
	mux.HandleFunc("GET /hub/api/nodes/{id}/setup", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		nodeID := r.PathValue("id")
		setup, err := nodes.GetNodeSetup(nodeID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"setup": setup})
	}))
	mux.HandleFunc("POST /hub/api/nodes/{id}/recover", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		nodeID := r.PathValue("id")
		res, err := nodes.RecoverNode(r.Context(), nodeID)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))
	mux.HandleFunc("GET /hub/api/nodes/{id}/dirs", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		nodeID := r.PathValue("id")
		reqPath := r.URL.Query().Get("path")
		cur, parent, dirs, err := nodes.ListDirs(r.Context(), nodeID, reqPath)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"nodeId": nodeID,
			"path":   cur,
			"parent": parent,
			"dirs":   dirs,
		})
	}))
	mux.HandleFunc("GET /hub/api/nodes/{id}/agent-md", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		nodeID := r.PathValue("id")
		reqDir := strings.TrimSpace(r.URL.Query().Get("dir"))
		if reqDir == "" {
			if cfg, ok := nodes.FindNode(nodeID); ok {
				reqDir = cfg.DefaultDir
			}
		}
		rule := nodes.ReadProjectAgentMD(r.Context(), nodeID, reqDir)
		writeJSON(w, http.StatusOK, rule)
	}))
	mux.HandleFunc("GET /hub/api/nodes/{id}/skills", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		nodeID := r.PathValue("id")
		reqDir := strings.TrimSpace(r.URL.Query().Get("dir"))
		if reqDir == "" {
			if cfg, ok := nodes.FindNode(nodeID); ok {
				reqDir = cfg.DefaultDir
			}
		}
		refresh := r.URL.Query().Get("refresh") == "1" || strings.EqualFold(r.URL.Query().Get("refresh"), "true")
		idx := nodes.ReadProjectSkills(r.Context(), nodeID, reqDir, refresh)
		writeJSON(w, http.StatusOK, idx)
	}))

	// 常用项目收藏
	mux.HandleFunc("GET /hub/api/favorites", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		list, err := nodes.ListFavorites()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"favorites": list})
	}))
	mux.HandleFunc("POST /hub/api/favorites", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			NodeID     string `json:"nodeId"`
			ProjectDir string `json:"projectDir"`
			Label      string `json:"label"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		list, err := nodes.AddFavorite(req.NodeID, req.ProjectDir, req.Label)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"favorites": list})
	}))
	mux.HandleFunc("DELETE /hub/api/favorites", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		list, err := nodes.RemoveFavorite(id)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"favorites": list})
	}))

	// 云端定时自动化任务管理（24/7 云端调度与手动触发）
	mux.HandleFunc("GET /hub/api/automations", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"automations": automations.List(),
			"serverTime":  time.Now().UnixMilli(),
			"timezone":    automations.loc.String(),
		})
	}))
	mux.HandleFunc("POST /hub/api/automations", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var in AutomationInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		task, err := automations.Create(in)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "automation": task})
	}))
	mux.HandleFunc("PATCH /hub/api/automations/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取请求体失败"})
			return
		}
		var in AutomationInput
		if err := json.Unmarshal(rawBody, &in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		var rawMap map[string]json.RawMessage
		if json.Unmarshal(rawBody, &rawMap) == nil {
			if _, has := rawMap["weekdays"]; has {
				in.HasWeekdays = true
			}
		}
		task, err := automations.Update(id, in)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "automation": task})
	}))
	mux.HandleFunc("DELETE /hub/api/automations/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := automations.Delete(id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	mux.HandleFunc("POST /hub/api/automations/{id}/run", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		sessionID, task, err := automations.RunNow(r.Context(), id, "manual")
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "automation": task})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sessionId": sessionID, "automation": task})
	}))

	// 云端自动化任务轻量游标 KV（Notepad）：供纯脚本巡检/探针持久化记录上次检查到的 ID 或时间戳
	mux.HandleFunc("GET /hub/api/automations/{id}/notepad", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		entries, err := automations.Notepad().List(id)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"jobId": id, "entries": entries})
	}))
	mux.HandleFunc("GET /hub/api/automations/{id}/notepad/{key}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		key := r.PathValue("key")
		entry, found, err := automations.Notepad().Get(id, key)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"jobId":     id,
			"key":       key,
			"found":     found,
			"value":     entry.Value,
			"updatedAt": entry.UpdatedAt,
		})
	}))
	mux.HandleFunc("PUT /hub/api/automations/{id}/notepad/{key}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		key := r.PathValue("key")
		var req struct {
			Value string `json:"value"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		entry, err := automations.Notepad().Set(id, key, req.Value)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"jobId": id,
			"key":   key,
			"entry": entry,
		})
	}))
	mux.HandleFunc("DELETE /hub/api/automations/{id}/notepad/{key}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		key := r.PathValue("key")
		deleted, err := automations.Notepad().Delete(id, key)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "jobId": id, "key": key, "deleted": deleted})
	}))

	// 个人待办事项与重要通知管理（云端持久化，支持前端交互与 AI/自动化 CLI 写入）
	mux.HandleFunc("GET /hub/api/todos", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		unreadOnly := q.Get("unread") == "1" || strings.EqualFold(q.Get("unread"), "true")
		items, summary := todos.List(q.Get("kind"), q.Get("status"), unreadOnly)
		// 对由后台自动化子会话产出的条目，若尚未显式记录派发主会话，动态反查并补齐 OriginSessionID
		if automations != nil {
			for i := range items {
				if items[i].OriginSessionID == "" && items[i].SessionID != "" {
					if origin := automations.ResolveOriginSessionID(items[i].SessionID); origin != "" {
						items[i].OriginSessionID = origin
					}
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items":   items,
			"summary": summary,
			"mail":    mailer.Status(),
		})
	}))
	mux.HandleFunc("POST /hub/api/todos", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var in TodoInput
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		// 若后台子会话写入待办/通知时未显式传 originSessionId，服务端自动反查其所属自动化的派发主会话
		if automations != nil && (in.OriginSessionID == nil || strings.TrimSpace(*in.OriginSessionID) == "") &&
			in.SessionID != nil && strings.TrimSpace(*in.SessionID) != "" {
			if origin := automations.ResolveOriginSessionID(*in.SessionID); origin != "" {
				in.OriginSessionID = &origin
			}
		}
		item, summary, err := todos.Create(in)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"item": item, "summary": summary})
	}))
	mux.HandleFunc("PATCH /hub/api/todos/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		rawBody, err := io.ReadAll(io.LimitReader(r.Body, 256*1024))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取请求体失败"})
			return
		}
		var in TodoInput
		if err := json.Unmarshal(rawBody, &in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		var rawMap map[string]json.RawMessage
		if json.Unmarshal(rawBody, &rawMap) == nil {
			_, in.HasTags = rawMap["tags"]
		}
		item, summary, err := todos.Update(id, in)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"item": item, "summary": summary})
	}))
	mux.HandleFunc("POST /hub/api/todos/{id}/convert", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		item, summary, err := todos.ConvertNoticeToTodo(id)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"item": item, "summary": summary})
	}))
	mux.HandleFunc("POST /hub/api/todos/mark-all-read", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		changed, summary, err := todos.MarkAllNoticesRead()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed, "summary": summary})
	}))
	mux.HandleFunc("POST /hub/api/todos/mail/test", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		if err := mailer.SendTest(r.Context()); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "mail": mailer.Status()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mail": mailer.Status()})
	}))
	mux.HandleFunc("POST /hub/api/todos/{id}/resend-mail", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		item, err := todos.ResendNoticeMail(id)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
	}))
	mux.HandleFunc("DELETE /hub/api/todos/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		summary, err := todos.Delete(id)
		if err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "summary": summary})
	}))

	// 轻量云端临时对象存储（带单文件限额、过期时间与独立下载限速，供对话内嵌图片预览和手机端文档下载）
	serveMediaItem := auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		it, f, expired, err := mediaStore.GetOpen(id)
		if err != nil {
			if expired {
				writeJSON(w, http.StatusGone, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "临时文件不存在或已清理"})
			return
		}
		defer f.Close()

		forceDownload := r.URL.Query().Get("download") == "1" || strings.EqualFold(r.URL.Query().Get("download"), "true")
		wantPreview := r.URL.Query().Get("preview") == "1" || strings.EqualFold(r.URL.Query().Get("preview"), "true")
		disposition := "attachment"
		if (it.IsImage || wantPreview) && !forceDownload {
			disposition = "inline"
		}
		safeASCII := strings.Map(func(r rune) rune {
			if r >= 0x20 && r <= 0x7e && r != '"' && r != '\\' && r != ';' {
				return r
			}
			return '_'
		}, it.Name)
		if strings.TrimSpace(safeASCII) == "" {
			safeASCII = it.ID + it.Ext
		}

		w.Header().Set("Content-Type", resolveMediaContentType(it.MimeType, it.Ext))
		w.Header().Set("Content-Length", strconv.FormatInt(it.Size, 10))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, disposition, safeASCII, url.PathEscape(it.Name)))
		w.WriteHeader(http.StatusOK)
		_, _ = copyWithRateLimit(r.Context(), w, f, mediaStore.rateBytesSec, mediaRateBurstBytes)
	})
	mux.HandleFunc("GET /hub/api/media/{id}", serveMediaItem)
	mux.HandleFunc("GET /hub/api/media/{id}/{filename}", serveMediaItem)
	// 将云端临时对象直接保存到指定在线设备的下载目录（供桌面端 WKWebView 等无法触发原生下载栏的环境一键落盘）
	mux.HandleFunc("POST /hub/api/media/{id}/save", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var reqBody struct {
			NodeID string `json:"nodeId"`
			Dir    string `json:"dir"`
		}
		if r.Body != nil {
			_ = json.NewDecoder(io.LimitReader(r.Body, 16*1024)).Decode(&reqBody)
		}
		targetNode := strings.TrimSpace(reqBody.NodeID)
		if targetNode == "" {
			targetNode = "mac"
		}
		cfg, ok := nodes.ResolveNode(targetNode)
		if !ok || !cfg.SupportsRDP || cfg.RDPURL == "" || cfg.Token == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "目标设备未接入远程文件通道，无法直接保存到本机"})
			return
		}
		it, f, expired, err := mediaStore.GetOpen(id)
		if err != nil {
			if expired {
				writeJSON(w, http.StatusGone, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "临时文件不存在或已清理"})
			return
		}
		defer f.Close()

		u := fmt.Sprintf("%s/rdp/files/upload?dir=%s&name=%s", cfg.RDPURL, url.QueryEscape(strings.TrimSpace(reqBody.Dir)), url.QueryEscape(it.Name))
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		upReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, f)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "构造上传请求失败: " + err.Error()})
			return
		}
		upReq.Header.Set("Authorization", "Bearer "+cfg.Token)
		upReq.Header.Set("Content-Type", "application/octet-stream")
		upReq.ContentLength = it.Size

		upResp, err := rdp.client.Do(upReq)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("连接 %s 文件服务失败（请确认该设备在线）", cfg.Name)})
			return
		}
		defer upResp.Body.Close()
		respBytes, _ := io.ReadAll(io.LimitReader(upResp.Body, 65536))
		if upResp.StatusCode != http.StatusOK {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(upResp.StatusCode)
			_, _ = w.Write(respBytes)
			return
		}
		var out map[string]any
		if json.Unmarshal(respBytes, &out) != nil {
			out = map[string]any{"ok": true}
		}
		out["ok"] = true
		out["nodeId"] = cfg.ID
		out["nodeName"] = cfg.Name
		out["name"] = it.Name
		writeJSON(w, http.StatusOK, out)
	}))
	mux.HandleFunc("GET /hub/api/media", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		items, total := mediaStore.List()
		writeJSON(w, http.StatusOK, map[string]any{
			"items":         items,
			"totalBytes":    total,
			"maxFileBytes":  mediaStore.maxFileBytes,
			"maxTotalBytes": mediaStore.maxTotalBytes,
			"rateKBps":      mediaStore.rateBytesSec / 1024,
		})
	}))
	mux.HandleFunc("POST /hub/api/media", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, mediaStore.maxFileBytes+1024*1024)
		if err := r.ParseMultipartForm(mediaStore.maxFileBytes); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("解析文件失败或超过单文件上限 (%s)", formatMediaBytes(mediaStore.maxFileBytes))})
			return
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 file 字段"})
			return
		}
		defer f.Close()
		ttl, err := ParseMediaTTL(r.FormValue("ttl"))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		data, rerr := io.ReadAll(io.LimitReader(f, mediaStore.maxFileBytes+1))
		if rerr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取文件流失败"})
			return
		}
		if int64(len(data)) > mediaStore.maxFileBytes {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("单文件不能超过 %s", formatMediaBytes(mediaStore.maxFileBytes))})
			return
		}
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			name = hdr.Filename
		}
		item, err := mediaStore.Save(name, hdr.Header.Get("Content-Type"), data, ttl)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"item": item})
	}))
	mux.HandleFunc("DELETE /hub/api/media/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := mediaStore.Delete(id); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// 三端客户端（macOS / Windows / Android）版本检测与一键自更新安装包分发
	mux.HandleFunc("GET /hub/api/updates/check", auth.RequireAuth(clientUpdates.HandleCheck))
	mux.HandleFunc("GET /hub/api/updates/download/{platform}", auth.RequireAuth(clientUpdates.HandleDownload))

	// 模型列表与账户额度
	mux.HandleFunc("GET /hub/api/models", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		models, err := brain.ListModels(r.Context())
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"models": models})
	}))
	mux.HandleFunc("GET /hub/api/quota", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		qp, ok := brain.(QuotaProvider)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{"supported": false, "groups": []any{}})
			return
		}
		force := r.URL.Query().Get("refresh") == "1"
		q, err := qp.GetQuota(r.Context(), force)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, q)
	}))

	// 会话增删改查与对话（单一历史源直连 OpenCode）
	mux.HandleFunc("GET /hub/api/sessions", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		list, err := brain.ListSessions(r.Context())
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		// 默认隐藏自动化/后台内部子会话，仅在显式传 include_hidden=1 时返回
		if r.URL.Query().Get("include_hidden") != "1" {
			visible := make([]HubSession, 0, len(list))
			for _, s := range list {
				if !s.Hidden {
					visible = append(visible, s)
				}
			}
			list = visible
		}
		work.attach(list)
		writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
	}))
	mux.HandleFunc("POST /hub/api/sessions", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Title      string    `json:"title"`
			NodeID     string    `json:"nodeId"`
			ProjectDir string    `json:"projectDir"`
			Model      *ModelRef `json:"model"`
			Hidden     bool      `json:"hidden"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		var s *HubSession
		var err error
		if req.Hidden {
			ha, ok := brain.(HiddenSessionAdapter)
			if !ok {
				writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "当前大脑适配器不支持创建后台隐藏会话"})
				return
			}
			s, err = ha.CreateHiddenSession(r.Context(), req.Title, req.NodeID, req.ProjectDir, req.Model)
		} else {
			s, err = brain.CreateSession(r.Context(), req.Title, req.NodeID, req.ProjectDir, req.Model)
		}
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		go func(sid string) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = archive.SyncSession(ctx, brain, sid)
		}(s.ID)
		writeJSON(w, http.StatusOK, map[string]any{"session": s})
	}))
	mux.HandleFunc("PATCH /hub/api/sessions/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var req struct {
			Title      *string   `json:"title"`
			NodeID     *string   `json:"nodeId"`
			ProjectDir *string   `json:"projectDir"`
			Model      *ModelRef `json:"model"`
			Archived   *bool     `json:"archived"`
			Hidden     *bool     `json:"hidden"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		if req.Hidden != nil {
			ha, ok := brain.(HiddenSessionAdapter)
			if !ok {
				writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "当前大脑适配器不支持隐藏会话设置"})
				return
			}
			if err := ha.SetSessionHidden(r.Context(), id, *req.Hidden); err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
		}
		if req.Archived != nil {
			if err := brain.SetSessionArchived(r.Context(), id, *req.Archived); err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
		}
		if req.Title != nil || req.NodeID != nil || req.ProjectDir != nil || req.Model != nil {
			if err := brain.UpdateSession(r.Context(), id, req.Title, req.NodeID, req.ProjectDir, req.Model); err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
		}
		go func(sid string) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = archive.SyncSession(ctx, brain, sid)
		}(id)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	mux.HandleFunc("DELETE /hub/api/sessions/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := brain.DeleteSession(r.Context(), id); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		archive.RemoveSession(id)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	mux.HandleFunc("POST /hub/api/sessions/{id}/auto-title", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		org, ok := brain.(SessionOrganizer)
		if !ok {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "当前大脑适配器不支持智能命名"})
			return
		}
		id := r.PathValue("id")
		title, err := org.AutoTitleSession(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		go func(sid string) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = archive.SyncSession(ctx, brain, sid)
		}(id)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "title": title})
	}))
	mux.HandleFunc("POST /hub/api/sessions/{id}/fork", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		org, ok := brain.(SessionOrganizer)
		if !ok {
			writeJSON(w, http.StatusNotImplemented, map[string]any{"error": "当前大脑适配器不支持会话分叉"})
			return
		}
		id := r.PathValue("id")
		var req struct {
			UpToMessageID string `json:"upToMessageId"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		forked, err := org.ForkSession(r.Context(), id, req.UpToMessageID)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		go func(sid string) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = archive.SyncSession(ctx, brain, sid)
		}(forked.ID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "session": forked})
	}))
	mux.HandleFunc("POST /hub/api/sessions/batch-archive", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			IDs           []string `json:"ids"`
			OlderThanDays int      `json:"olderThanDays"`
			NodeID        string   `json:"nodeId"`
			ProjectDir    *string  `json:"projectDir"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		targetIDs := make([]string, 0, len(req.IDs))
		seen := make(map[string]struct{})
		for _, id := range req.IDs {
			id = strings.TrimSpace(id)
			if id != "" {
				if _, dup := seen[id]; !dup {
					seen[id] = struct{}{}
					targetIDs = append(targetIDs, id)
				}
			}
		}
		if req.OlderThanDays > 0 || req.ProjectDir != nil {
			list, err := brain.ListSessions(r.Context())
			if err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
			cutoff := time.Now().Add(-time.Duration(req.OlderThanDays) * 24 * time.Hour).UnixMilli()
			for _, s := range list {
				if s.Archived || s.Busy || s.Hidden {
					continue
				}
				match := false
				if req.ProjectDir != nil {
					homeNode := s.HomeNodeID
					homeDir := s.HomeProjectDir
					if homeNode == "" {
						homeNode = s.NodeID
						homeDir = s.ProjectDir
					}
					match = (req.NodeID == "" || homeNode == req.NodeID) && homeDir == *req.ProjectDir
				} else if req.OlderThanDays > 0 {
					match = s.UpdatedAt > 0 && s.UpdatedAt < cutoff
				}
				if match {
					if _, dup := seen[s.ID]; !dup {
						seen[s.ID] = struct{}{}
						targetIDs = append(targetIDs, s.ID)
					}
				}
			}
		}
		archivedIDs := make([]string, 0, len(targetIDs))
		for _, sid := range targetIDs {
			if err := brain.SetSessionArchived(r.Context(), sid, true); err == nil {
				archivedIDs = append(archivedIDs, sid)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "archivedIds": archivedIDs, "count": len(archivedIDs)})
	}))
	mux.HandleFunc("GET /hub/api/sessions/{id}/messages", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		msgs, err := brain.GetMessages(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		total := len(msgs)
		limit, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
		outMsgs, hasMore, found := messageWindow(msgs, r.URL.Query().Get("before"), limit)
		if !found {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "历史消息已变化，请重新打开对话"})
			return
		}
		if r.URL.Query().Get("lite") == "1" {
			outMsgs = compactMessagesForLite(outMsgs)
		}
		sess, _ := brain.GetSession(r.Context(), id)
		busy := sess != nil && sess.Busy
		var busyStartedAt int64
		if sess != nil && busy {
			busyStartedAt = sess.BusyStartedAt
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"messages":      outMsgs,
			"total":         total,
			"hasMore":       hasMore,
			"busy":          busy,
			"busyStartedAt": busyStartedAt,
			"session":       sess,
		})
	}))
	mux.HandleFunc("GET /hub/api/sessions/{id}/tools/{toolId}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		toolID := r.PathValue("toolId")
		msgs, err := brain.GetMessages(r.Context(), id)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		for _, m := range msgs {
			for _, p := range m.Parts {
				if p.Type == "tool" && p.ToolID == toolID {
					writeJSON(w, http.StatusOK, map[string]any{
						"toolId": toolID,
						"input":  p.Input,
						"output": p.Output,
					})
					return
				}
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "未找到对应工具记录"})
	}))
	mux.HandleFunc("POST /hub/api/uploads", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		ct := strings.ToLower(r.Header.Get("Content-Type"))
		if strings.HasPrefix(ct, "multipart/form-data") {
			r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes+512*1024)
			if err := r.ParseMultipartForm(maxUploadBytes); err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "附件解析失败或超过 25 MB"})
				return
			}
			f, hdr, err := r.FormFile("file")
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少 file 字段"})
				return
			}
			defer f.Close()
			data, rerr := io.ReadAll(io.LimitReader(f, maxUploadBytes+1))
			if rerr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取附件流失败"})
				return
			}
			if len(data) > maxUploadBytes {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": "单个附件不能超过 25 MB"})
				return
			}
			item, err := uploads.SaveBytes(hdr.Filename, hdr.Header.Get("Content-Type"), data)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, item)
			return
		}

		r.Body = http.MaxBytesReader(w, r.Body, 36<<20)
		var req struct {
			Name       string `json:"name"`
			MimeType   string `json:"mimeType"`
			DataBase64 string `json:"dataBase64"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "附件请求格式错误"})
			return
		}
		item, err := uploads.SaveBase64(req.Name, req.MimeType, req.DataBase64)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, item)
	}))

	mux.HandleFunc("POST /hub/api/sessions/{id}/prompt", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		var req struct {
			Text         string        `json:"text"`
			Images       []PromptImage `json:"images"`
			Model        *ModelRef     `json:"model"`
			Interrupt    bool          `json:"interrupt"`
			DispatchMode string        `json:"dispatchMode"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		validImages := make([]PromptImage, 0, len(req.Images))
		for _, img := range req.Images {
			cleanPath, verr := uploads.ValidatePath(img.Path)
			if verr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]any{"error": verr.Error()})
				return
			}
			kind := strings.TrimSpace(img.Kind)
			if kind != "file" {
				kind = "image"
			}
			validImages = append(validImages, PromptImage{Name: img.Name, Path: cleanPath, Kind: kind})
		}
		resp := map[string]any{"ok": true}
		if starter, ok := brain.(turnStarter); ok {
			receipt, err := starter.startTurn(r.Context(), id, turnRequest{
				text:         req.Text,
				images:       validImages,
				model:        req.Model,
				interrupt:    req.Interrupt,
				dispatchMode: req.DispatchMode,
			})
			if err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
			resp["userMessageId"] = receipt.userMessageID
			resp["mode"] = receipt.mode
			if receipt.taskID != "" {
				resp["taskId"] = receipt.taskID
			}
			if receipt.queueID != "" {
				resp["queueId"] = receipt.queueID
			}
		} else {
			if req.Interrupt {
				if err := brain.Interrupt(r.Context(), id); err != nil {
					writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
					return
				}
			}
			if len(validImages) > 0 {
				if ia, ok := brain.(ImagePromptAdapter); ok {
					if err := ia.SendPromptWithImages(r.Context(), id, req.Text, validImages, req.Model); err != nil {
						writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
						return
					}
				} else {
					writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前大脑适配器暂不支持附件输入"})
					return
				}
			} else if err := brain.SendPrompt(r.Context(), id, req.Text, req.Model); err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
		}
		go func(sid string) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = archive.SyncSession(ctx, brain, sid)
		}(id)
		writeJSON(w, http.StatusOK, resp)
	}))
	mux.HandleFunc("POST /hub/api/sessions/{id}/tasks/{taskId}/cancel", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		taskID := r.PathValue("taskId")
		if hub, ok := brain.(*CLIHub); ok {
			if err := hub.CancelTask(r.Context(), id, taskID); err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
		if err := brain.Interrupt(r.Context(), id); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	mux.HandleFunc("POST /hub/api/sessions/{id}/tasks/{taskId}/send", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		taskID := r.PathValue("taskId")
		hub, ok := brain.(*CLIHub)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前大脑适配器不支持向后台任务追加消息"})
			return
		}
		var req struct {
			Message string `json:"message"`
			Prompt  string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
			return
		}
		msg := firstNonEmptyString(req.Message, req.Prompt)
		res, _, err := hub.SendToBackgroundTask(r.Context(), id, taskID, msg)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrBackgroundTaskNotFound) || strings.Contains(err.Error(), "会话不存在") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"sessionId": res.SessionID,
			"taskId":    res.TaskID,
			"mode":      res.Mode,
			"task":      res.Task,
		})
	}))
	mux.HandleFunc("GET /hub/api/sessions/{id}/tasks/{taskId}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		taskID := r.PathValue("taskId")
		hub, ok := brain.(*CLIHub)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前大脑适配器不支持后台任务查看"})
			return
		}
		detail, err := hub.GetBackgroundTaskDetail(id, taskID)
		if err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, ErrBackgroundTaskNotFound) || strings.Contains(err.Error(), "会话不存在") {
				status = http.StatusNotFound
			}
			writeJSON(w, status, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, detail)
	}))
	mux.HandleFunc("DELETE /hub/api/sessions/{id}/queue/{queueId}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		queueID := r.PathValue("queueId")
		hub, ok := brain.(*CLIHub)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前大脑适配器不支持排队队列"})
			return
		}
		if err := hub.CancelQueuedPrompt(id, queueID); err != nil {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	mux.HandleFunc("POST /hub/api/sessions/{id}/steer", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		hub, ok := brain.(*CLIHub)
		if !ok {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "当前大脑适配器不支持立即插话"})
			return
		}
		if err := hub.SteerQueued(r.Context(), id); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))
	mux.HandleFunc("POST /hub/api/sessions/{id}/interrupt", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if err := brain.Interrupt(r.Context(), id); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	}))

	// 实时 WebSocket 长连接、远程桌面通道与 SSE 事件流
	mux.HandleFunc("GET /hub/api/ws", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		handleWebSocket(w, r, brain, frontendVersion)
	}))
	mux.HandleFunc("GET /hub/api/rdp/info", auth.RequireAuth(rdp.HandleInfo))
	mux.HandleFunc("GET /hub/api/rdp/clipboard", auth.RequireAuth(rdp.HandleClipboard))
	mux.HandleFunc("POST /hub/api/rdp/clipboard", auth.RequireAuth(rdp.HandleClipboard))
	mux.HandleFunc("GET /hub/api/rdp/files/list", auth.RequireAuth(rdp.HandleFilesList))
	mux.HandleFunc("GET /hub/api/rdp/files/download", auth.RequireAuth(rdp.HandleFilesDownload))
	mux.HandleFunc("POST /hub/api/rdp/files/upload", auth.RequireAuth(rdp.HandleFilesUpload))
	mux.HandleFunc("POST /hub/api/rdp/files/transfer", auth.RequireAuth(rdp.HandleFilesTransfer))
	mux.HandleFunc("POST /hub/api/rdp/p2p/offer", auth.RequireAuth(rdp.HandleP2POffer))
	mux.HandleFunc("GET /hub/api/rdp/ws", auth.RequireAuth(rdp.HandleWebSocket))
	// 桌面 Chrome 实时调试悬浮窗通道（复用现有 CDP，共享真实登录态与 Cookie）
	mux.HandleFunc("GET /hub/api/browser/pages", auth.RequireAuth(browserPreview.HandleListPages))
	mux.HandleFunc("POST /hub/api/browser/new-page", auth.RequireAuth(browserPreview.HandleNewPage))
	mux.HandleFunc("POST /hub/api/browser/navigate", auth.RequireAuth(browserPreview.HandleNavigate))
	mux.HandleFunc("GET /hub/api/browser/screenshot", auth.RequireAuth(browserPreview.HandleScreenshot))
	mux.HandleFunc("POST /hub/api/browser/interact", auth.RequireAuth(browserPreview.HandleInteract))
	mux.HandleFunc("GET /hub/api/browser/devtools", auth.RequireAuth(browserPreview.HandleDevTools))
	mux.HandleFunc("GET /hub/api/events", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "不支持流式输出", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()
		if err := brain.StreamEvents(r.Context(), w, flusher.Flush); err != nil && r.Context().Err() == nil {
			log.Printf("SSE 流结束: %v", err)
		}
	}))

	// 静态前端资源（全站兜底返回 index.html 支持前端路由）
	subWeb, err := fs.Sub(webFS, "web")
	if err != nil {
		log.Fatalf("加载内嵌前端资源失败: %v", err)
	}
	fileSrv := http.FileServer(http.FS(subWeb))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if p != "" {
			if f, err := subWeb.Open(p); err == nil {
				_ = f.Close()
				// 静态第三方库（mermaid.min.js / katex/*）允许本地强缓存一周；其余自研 JS/CSS 禁止缓存确保热更新立即可见
				if p == "mermaid.min.js" || strings.HasPrefix(p, "katex/") {
					w.Header().Set("Cache-Control", "public, max-age=604800")
				} else {
					w.Header().Set("Cache-Control", "no-store")
				}
				fileSrv.ServeHTTP(w, r)
				return
			}
		}
		indexBytes, err := fs.ReadFile(subWeb, "index.html")
		if err != nil {
			http.Error(w, "前端首页缺失", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(indexBytes)
	})

	srv := &http.Server{
		Addr:    listenAddr,
		Handler: gzipMiddleware(mux),
	}
	log.Printf("Link 中枢启动在 %s (默认引擎: %s)", listenAddr, brain.Name())

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("服务启动失败: %v", err)
		}
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	<-sigCtx.Done()

	log.Printf("收到退出信号，正在将进行中的会话记录落盘并优雅关闭服务...")
	if hub, ok := brain.(interface{ FlushActiveTurnsOnShutdown() }); ok {
		hub.FlushActiveTurnsOnShutdown()
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}
