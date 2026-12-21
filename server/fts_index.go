package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	defaultFTSBinPath      = "/usr/local/bin/link-fts"
	defaultFTSDBPath       = "/opt/remote-agent-hub/data/search_index.sqlite3"
	defaultFTSDebounce     = 1500 * time.Millisecond
	defaultFTSSyncTimeout  = 15 * time.Second
	defaultFTSSearchTimout = 5 * time.Second
)

// ErrFTSUnavailable 表示云端尚未安装 link-fts 索引脚本。
var ErrFTSUnavailable = errors.New("link-fts 索引工具未安装或不可执行")

// FTSIndexer 管理云端双 FTS5（unicode61 + trigram）外部索引脚本的防抖增量同步与毫秒级检索。
type FTSIndexer struct {
	binPath             string
	dbPath              string
	chatsDir            string
	assistantsDir       string
	assistantsStorePath string
	debounce            time.Duration

	mu            sync.Mutex
	pending       map[string]string // filePath -> "session" | "doc"
	timer         *time.Timer
	syncMu        sync.Mutex
	missingLogged sync.Once
	fullSyncOnce  sync.Once
}

// NewFTSIndexer 创建轻量双 FTS5 索引适配器；若 binPath 为空则默认定位 /usr/local/bin/link-fts。
func NewFTSIndexer(binPath, dbPath, chatsDir, assistantsDir, assistantsStorePath string) *FTSIndexer {
	bin := strings.TrimSpace(binPath)
	if bin == "" {
		bin = defaultFTSBinPath
	}
	db := strings.TrimSpace(dbPath)
	if db == "" {
		db = defaultFTSDBPath
	}
	return &FTSIndexer{
		binPath:             bin,
		dbPath:              db,
		chatsDir:            strings.TrimSpace(chatsDir),
		assistantsDir:       strings.TrimSpace(assistantsDir),
		assistantsStorePath: strings.TrimSpace(assistantsStorePath),
		debounce:            defaultFTSDebounce,
		pending:             make(map[string]string),
	}
}

// Available 检查 link-fts 脚本是否存在且具备可执行权限。
func (f *FTSIndexer) Available() bool {
	if f == nil || f.binPath == "" {
		return false
	}
	st, err := os.Stat(f.binPath)
	if err != nil || st.IsDir() {
		return false
	}
	return st.Mode()&0111 != 0
}

func (f *FTSIndexer) logMissingOnce() {
	f.missingLogged.Do(func() {
		log.Printf("[fts] 未检测到可执行索引工具 %s，已跳过 FTS5 增量同步并保留原生检索", f.binPath)
	})
}

// NotifySessionSaved 在会话 JSON 落盘或删除后异步防抖触发单文件增量同步，绝不阻塞主请求链路。
func (f *FTSIndexer) NotifySessionSaved(filePath string) {
	f.enqueue(filePath, "session")
}

// NotifyDocSaved 在助理 memory.md / worklog.md 更新后异步防抖触发单文件增量同步。
func (f *FTSIndexer) NotifyDocSaved(filePath string) {
	f.enqueue(filePath, "doc")
}

func (f *FTSIndexer) enqueue(filePath, kind string) {
	if f == nil {
		return
	}
	fp := strings.TrimSpace(filePath)
	if fp == "" {
		return
	}
	if !f.Available() {
		f.logMissingOnce()
		return
	}
	f.mu.Lock()
	f.pending[fp] = kind
	delay := f.debounce
	if delay <= 0 {
		delay = defaultFTSDebounce
	}
	if f.timer != nil {
		f.timer.Reset(delay)
	} else {
		f.timer = time.AfterFunc(delay, func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			f.FlushPending(ctx)
		})
	}
	f.mu.Unlock()
}

// TriggerFullSync 在服务启动或首次发现索引缺失时异步执行一次全量增量扫描，确保磁盘历史记录被索引。
func (f *FTSIndexer) TriggerFullSync() {
	if f == nil {
		return
	}
	if !f.Available() {
		f.logMissingOnce()
		return
	}
	go func() {
		f.syncMu.Lock()
		defer f.syncMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		args := f.baseSyncArgs()
		args = append(args, "--json")
		if out, err := f.runCmd(ctx, args); err != nil {
			log.Printf("[fts] 启动全量同步失败: %v (%s)", err, strings.TrimSpace(out))
		} else {
			log.Printf("[fts] 启动增量索引同步完成: %s", strings.TrimSpace(out))
		}
	}()
}

// FlushPending 串行刷出所有防抖队列中的待同步文件（供定时器与检索前即时刷新使用）。
func (f *FTSIndexer) FlushPending(ctx context.Context) {
	if f == nil || !f.Available() {
		return
	}
	f.mu.Lock()
	if f.timer != nil {
		f.timer.Stop()
		f.timer = nil
	}
	if len(f.pending) == 0 {
		f.mu.Unlock()
		return
	}
	batch := f.pending
	f.pending = make(map[string]string)
	f.mu.Unlock()

	f.syncMu.Lock()
	defer f.syncMu.Unlock()
	for fp, kind := range batch {
		if ctx.Err() != nil {
			// 上下文已超时，将未及同步的条目放回队列等待后台重试
			f.enqueue(fp, kind)
			continue
		}
		args := f.baseSyncArgs()
		if kind == "doc" {
			args = append(args, "--doc-file", fp)
		} else {
			args = append(args, "--session-file", fp)
		}
		args = append(args, "--json")
		sctx, cancel := context.WithTimeout(ctx, defaultFTSSyncTimeout)
		out, err := f.runCmd(sctx, args)
		cancel()
		if err != nil {
			log.Printf("[fts] 单文件增量同步失败 (%s): %v (%s)", fp, err, strings.TrimSpace(out))
		}
	}
}

func (f *FTSIndexer) hasPending() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	n := len(f.pending)
	f.mu.Unlock()
	return n > 0
}

func (f *FTSIndexer) baseSyncArgs() []string {
	args := []string{"sync", "--db", f.dbPath}
	if f.chatsDir != "" {
		args = append(args, "--chats-dir", f.chatsDir)
	}
	if f.assistantsDir != "" {
		args = append(args, "--assistants-dir", f.assistantsDir)
	}
	if f.assistantsStorePath != "" {
		args = append(args, "--assistants-store", f.assistantsStorePath)
	}
	return args
}

// Search 调用 link-fts search --json 执行毫秒级中英文双 FTS5 检索。
func (f *FTSIndexer) Search(ctx context.Context, assistantID string, extraSessionIDs []string, query, source string, limit int) ([]AssistantSearchHit, error) {
	if f == nil || !f.Available() {
		return nil, ErrFTSUnavailable
	}
	if f.hasPending() {
		flushCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		f.FlushPending(flushCtx)
		cancel()
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	args := []string{
		"search",
		"--db", f.dbPath,
		"--query", query,
		"--limit", fmt.Sprintf("%d", limit),
		"--json",
	}
	if strings.TrimSpace(source) != "" {
		args = append(args, "--source", strings.TrimSpace(source))
	}
	if strings.TrimSpace(assistantID) != "" {
		args = append(args, "--assistant", strings.TrimSpace(assistantID))
	}
	if len(extraSessionIDs) > 0 {
		cleaned := make([]string, 0, len(extraSessionIDs))
		for _, sid := range extraSessionIDs {
			if s := strings.TrimSpace(sid); s != "" {
				cleaned = append(cleaned, s)
			}
		}
		if len(cleaned) > 0 {
			args = append(args, "--session-ids", strings.Join(cleaned, ","))
		}
	}

	qctx, cancel := context.WithTimeout(ctx, defaultFTSSearchTimout)
	defer cancel()
	out, err := f.runCmd(qctx, args)
	if err != nil {
		// 若索引库尚未初始化，顺手触发一次后台全量同步，同时把错误明确返回给调用方记录日志并回退扫描
		if strings.Contains(out, "不存在") || strings.Contains(err.Error(), "不存在") {
			f.fullSyncOnce.Do(func() { f.TriggerFullSync() })
		}
		return nil, fmt.Errorf("执行 link-fts search 失败: %w (%s)", err, strings.TrimSpace(out))
	}
	var payload struct {
		Hits []AssistantSearchHit `json:"hits"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		return nil, fmt.Errorf("解析 link-fts JSON 结果失败: %w", err)
	}
	return payload.Hits, nil
}

func (f *FTSIndexer) runCmd(ctx context.Context, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, f.binPath, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return detail, err
	}
	return stdout.String(), nil
}
