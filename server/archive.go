package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ChatArchive 将云端单一数据源（OpenCode）的对话记录按 <电脑>/<项目>/<sessionID>.md 镜像归档到磁盘
type ChatArchive struct {
	rootDir string
	mu      sync.Mutex
	paths   map[string]string // sessionID -> 当前归档文件绝对路径
}

// NewChatArchive 初始化目录归档器并扫描已有索引
func NewChatArchive(rootDir string) (*ChatArchive, error) {
	if err := os.MkdirAll(rootDir, 0700); err != nil {
		return nil, err
	}
	a := &ChatArchive{
		rootDir: filepath.Clean(rootDir),
		paths:   make(map[string]string),
	}
	_ = filepath.WalkDir(a.rootDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".md") {
			sid := strings.TrimSuffix(d.Name(), ".md")
			if sid != "" {
				a.paths[sid] = p
			}
		}
		return nil
	})
	return a, nil
}

// sanitizeSegment 清理路径片段中的非法文件名字符，防止目录穿越
func sanitizeSegment(s, fallback string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return fallback
	}
	repl := strings.NewReplacer(
		"/", "_",
		"\\", "_",
		":", "_",
		"*", "_",
		"?", "_",
		"\"", "_",
		"<", "_",
		">", "_",
		"|", "_",
		"\r", "",
		"\n", "",
		"\t", " ",
	)
	out := strings.Trim(repl.Replace(s), " .")
	if out == "" || out == "." || out == ".." {
		return fallback
	}
	return out
}

// projectFolderName 从 Mac/Linux/Windows 项目路径中提取可读的目录名
func projectFolderName(projectDir string) string {
	trimmed := strings.TrimSpace(projectDir)
	if trimmed == "" {
		return "_general"
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	norm = strings.TrimRight(norm, "/")
	if norm == "" {
		return "_root"
	}
	parts := strings.Split(norm, "/")
	last := parts[len(parts)-1]
	return sanitizeSegment(last, "_general")
}

// archivePath 生成归档路径：<rootDir>/<电脑>/<项目>/<sessionID>.md
func (a *ChatArchive) archivePath(nodeID, projectDir, sessionID string) string {
	nodeFolder := sanitizeSegment(strings.ToLower(nodeID), "mac")
	switch nodeFolder {
	case "mac", "win", "cloud":
	default:
		// 保留其他自定义节点名
	}
	projFolder := projectFolderName(projectDir)
	fileName := sanitizeSegment(sessionID, "session") + ".md"
	return filepath.Join(a.rootDir, nodeFolder, projFolder, fileName)
}

// pruneEmptyDirs 向上清理项目与电脑空目录，不越过 rootDir
func (a *ChatArchive) pruneEmptyDirs(dir string) {
	cur := filepath.Clean(dir)
	for cur != a.rootDir && strings.HasPrefix(cur, a.rootDir+string(filepath.Separator)) {
		entries, err := os.ReadDir(cur)
		if err != nil || len(entries) > 0 {
			break
		}
		if err := os.Remove(cur); err != nil {
			break
		}
		cur = filepath.Dir(cur)
	}
}

func formatUnixMillis(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).In(time.Local).Format("2006-01-02 15:04:05")
}

func formatSessionMarkdown(sess *HubSession, msgs []HubMessage) []byte {
	var b strings.Builder
	b.WriteString("---\n")
	b.WriteString(fmt.Sprintf("session_id: %s\n", sess.ID))
	b.WriteString(fmt.Sprintf("title: %q\n", sess.Title))
	b.WriteString(fmt.Sprintf("node: %s\n", sess.NodeID))
	b.WriteString(fmt.Sprintf("project_dir: %q\n", sess.ProjectDir))
	b.WriteString(fmt.Sprintf("created_at: %q\n", formatUnixMillis(sess.CreatedAt)))
	b.WriteString(fmt.Sprintf("updated_at: %q\n", formatUnixMillis(sess.UpdatedAt)))
	b.WriteString("---\n\n")
	b.WriteString("# ")
	b.WriteString(sess.Title)
	b.WriteString("\n\n")

	if len(msgs) == 0 {
		b.WriteString("_暂无消息_\n")
		return []byte(b.String())
	}

	for _, m := range msgs {
		ts := formatUnixMillis(m.CreatedAt)
		switch m.Role {
		case "user":
			if ts != "" {
				b.WriteString(fmt.Sprintf("## 用户（%s）\n\n", ts))
			} else {
				b.WriteString("## 用户\n\n")
			}
			b.WriteString(strings.TrimSpace(m.Text))
			b.WriteString("\n\n")
		case "error":
			if ts != "" {
				b.WriteString(fmt.Sprintf("## 错误（%s）\n\n", ts))
			} else {
				b.WriteString("## 错误\n\n")
			}
			b.WriteString(strings.TrimSpace(m.Text))
			b.WriteString("\n\n")
		default:
			if ts != "" {
				b.WriteString(fmt.Sprintf("## 助手（%s）\n\n", ts))
			} else {
				b.WriteString("## 助手\n\n")
			}
			for _, p := range m.Parts {
				switch p.Type {
				case "reasoning":
					if strings.TrimSpace(p.Text) != "" {
						b.WriteString("<details><summary>思考过程</summary>\n\n")
						b.WriteString(strings.TrimSpace(p.Text))
						b.WriteString("\n\n</details>\n\n")
					}
				case "tool":
					label := p.ToolName
					if len(p.SubTools) > 0 {
						label = strings.Join(p.SubTools, ", ")
					}
					if label == "" {
						label = "工具调用"
					}
					b.WriteString(fmt.Sprintf("<details><summary>工具: %s（%s）</summary>\n\n", label, p.Status))
					if p.Input != nil {
						if inBytes, err := json.MarshalIndent(p.Input, "", "  "); err == nil {
							b.WriteString("```json\n")
							b.Write(inBytes)
							b.WriteString("\n```\n\n")
						}
					}
					if strings.TrimSpace(p.Output) != "" {
						b.WriteString("```text\n")
						b.WriteString(strings.TrimSpace(p.Output))
						b.WriteString("\n```\n\n")
					}
					b.WriteString("</details>\n\n")
				case "text":
					if strings.TrimSpace(p.Text) != "" {
						b.WriteString(strings.TrimSpace(p.Text))
						b.WriteString("\n\n")
					}
				}
			}
		}
	}
	return []byte(b.String())
}

// SyncSession 同步单个会话到 <电脑>/<项目>/<sessionID>.md，路径变化时自动迁移
func (a *ChatArchive) SyncSession(ctx context.Context, brain AgentAdapter, sessionID string) error {
	if strings.TrimSpace(sessionID) == "" {
		return nil
	}
	sess, err := brain.GetSession(ctx, sessionID)
	if err != nil {
		return err
	}
	msgs, err := brain.GetMessages(ctx, sessionID)
	if err != nil {
		return err
	}
	content := formatSessionMarkdown(sess, msgs)
	archNode := sess.HomeNodeID
	archDir := sess.HomeProjectDir
	if archNode == "" {
		archNode = sess.NodeID
		archDir = sess.ProjectDir
	}
	target := a.archivePath(archNode, archDir, sess.ID)

	a.mu.Lock()
	defer a.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	tmpPath := target + ".tmp"
	if err := os.WriteFile(tmpPath, content, 0600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if prev, ok := a.paths[sess.ID]; ok && prev != target {
		_ = os.Remove(prev)
		a.pruneEmptyDirs(filepath.Dir(prev))
	}
	a.paths[sess.ID] = target
	return nil
}

// RemoveSession 删除会话对应的磁盘归档并清理空目录
func (a *ChatArchive) RemoveSession(sessionID string) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if prev, ok := a.paths[sessionID]; ok {
		_ = os.Remove(prev)
		a.pruneEmptyDirs(filepath.Dir(prev))
		delete(a.paths, sessionID)
	}
}

// SyncAll 启动时全量对齐现有会话，跳过磁盘上已与最新更新时间一致的归档，并清理已删除的残留归档
func (a *ChatArchive) SyncAll(ctx context.Context, brain AgentAdapter) {
	sessions, err := brain.ListSessions(ctx)
	if err != nil {
		log.Printf("归档全量同步读取会话失败: %v", err)
		return
	}
	active := make(map[string]struct{}, len(sessions))
	synced, skipped := 0, 0
	for _, s := range sessions {
		active[s.ID] = struct{}{}
		archNode := s.HomeNodeID
		archDir := s.HomeProjectDir
		if archNode == "" {
			archNode = s.NodeID
			archDir = s.ProjectDir
		}
		target := a.archivePath(archNode, archDir, s.ID)
		a.mu.Lock()
		prev := a.paths[s.ID]
		a.mu.Unlock()
		if prev == target {
			if info, statErr := os.Stat(target); statErr == nil && info.Size() > 0 && s.UpdatedAt > 0 && info.ModTime().UnixMilli() >= s.UpdatedAt {
				skipped++
				continue
			}
		}
		if err := a.SyncSession(ctx, brain, s.ID); err != nil {
			log.Printf("同步会话归档 %s 失败: %v", s.ID, err)
		} else {
			synced++
		}
	}

	a.mu.Lock()
	var stale []string
	for sid := range a.paths {
		if _, ok := active[sid]; !ok {
			stale = append(stale, sid)
		}
	}
	a.mu.Unlock()

	for _, sid := range stale {
		a.RemoveSession(sid)
	}
	log.Printf("对话目录归档同步完成，共 %d 个会话（更新 %d，跳过未变更 %d，清理残留 %d，目录: %s）", len(sessions), synced, skipped, len(stale), a.rootDir)
}

type sseWatchWriter struct {
	buf     bytes.Buffer
	onEvent func(evType, sessionID string)
}

func (w *sseWatchWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	for {
		line, err := w.buf.ReadBytes('\n')
		if err != nil {
			// 未遇到换行符时放回缓冲区继续等待下一批字节
			w.buf.Write(line)
			break
		}
		trimmed := strings.TrimSpace(string(line))
		if !strings.HasPrefix(trimmed, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
		if payload == "" {
			continue
		}
		var ev struct {
			Type string `json:"type"`
			Data struct {
				SessionID string `json:"sessionID"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(payload), &ev) == nil && ev.Type != "" && ev.Data.SessionID != "" {
			w.onEvent(ev.Type, ev.Data.SessionID)
		}
	}
	return len(p), nil
}

// StartEventWatcher 后台订阅执行完成事件，自动将回复结果写入对应电脑/项目目录
func (a *ChatArchive) StartEventWatcher(ctx context.Context, brain AgentAdapter) {
	for {
		if ctx.Err() != nil {
			return
		}
		w := &sseWatchWriter{
			onEvent: func(evType, sessionID string) {
				switch evType {
				case "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted":
					go func(sid string) {
						sctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
						defer cancel()
						if err := a.SyncSession(sctx, brain, sid); err != nil {
							log.Printf("事件触发同步会话归档 %s 失败: %v", sid, err)
						}
					}(sessionID)
				}
			},
		}
		if err := brain.StreamEvents(ctx, w, func() {}); err != nil && ctx.Err() == nil {
			log.Printf("归档 SSE 监听断开，3 秒后重连: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}
