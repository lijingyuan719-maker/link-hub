package main

import (
	"container/list"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// defaultMaxHotSessions 热会话正文 LRU 缓存上限；超出后仅释放空闲会话内存中的 Messages，磁盘文件完好无损
	defaultMaxHotSessions = 20

	// 新落盘单条工具输出与输入的体积护栏（32 KiB），防止超大日志撑爆会话 JSON 与内存
	maxPersistToolOutputBytes = 32 * 1024
	maxPersistToolInputBytes  = 32 * 1024

	// 空闲隐藏自动化会话自动清理策略：仅保留最近 7 天内且最多最近 60 条
	defaultHiddenRetentionAge    = 7 * 24 * time.Hour
	defaultHiddenMaxCount        = 60
	defaultHiddenCleanupInterval = 6 * time.Hour
)

// sliceUTF8PrefixBytes 按字节上限安全截取有效 UTF-8 前缀，绝不劈断多字节字符。
func sliceUTF8PrefixBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// sliceUTF8SuffixBytes 按字节上限安全截取有效 UTF-8 后缀，绝不劈断多字节字符。
func sliceUTF8SuffixBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || s == "" {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// truncateUTF8HeadTail 当字符串字节数超过 maxBytes 时，保留头尾摘要并插入「已截断 N 字节」提示。
// 保证返回值为合法 UTF-8，且已截断的结果再次传入时保持幂等。
func truncateUTF8HeadTail(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	const markerReserve = 96
	if maxBytes <= markerReserve+32 {
		head := sliceUTF8PrefixBytes(s, maxBytes)
		return head
	}
	budget := maxBytes - markerReserve
	headBudget := (budget * 2) / 3
	tailBudget := budget - headBudget
	head := sliceUTF8PrefixBytes(s, headBudget)
	tail := sliceUTF8SuffixBytes(s, tailBudget)
	omitted := len(s) - len(head) - len(tail)
	if omitted <= 0 {
		return s
	}
	return fmt.Sprintf("%s\n\n...[已截断 %d 字节，保留头尾摘要]...\n\n%s", head, omitted, tail)
}

// estimateAnyBytes 无分配快速估算任意 JSON 结构的序列化体积，用于快路径跳过无需截断的普通工具输入。
func estimateAnyBytes(v any, limit int) int {
	if v == nil || limit <= 0 {
		return 0
	}
	switch x := v.(type) {
	case string:
		return len(x) + 2
	case []byte:
		return len(x) + 2
	case map[string]any:
		total := 2
		for k, val := range x {
			total += len(k) + 4
			if total > limit {
				return total
			}
			total += estimateAnyBytes(val, limit-total)
			if total > limit {
				return total
			}
		}
		return total
	case []any:
		total := 2
		for _, item := range x {
			total += 1 + estimateAnyBytes(item, limit-total)
			if total > limit {
				return total
			}
		}
		return total
	case []map[string]any:
		total := 2
		for _, item := range x {
			total += 1 + estimateAnyBytes(item, limit-total)
			if total > limit {
				return total
			}
		}
		return total
	case []string:
		total := 2
		for _, item := range x {
			total += len(item) + 3
			if total > limit {
				return total
			}
		}
		return total
	default:
		return 16
	}
}

func truncateAnyStringsForPersist(v any, maxStrBytes, maxSliceLen, depth int) any {
	if v == nil {
		return nil
	}
	if depth > 6 {
		return "...[嵌套过深已截断]..."
	}
	switch x := v.(type) {
	case string:
		return truncateUTF8HeadTail(x, maxStrBytes)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = truncateAnyStringsForPersist(val, maxStrBytes, maxSliceLen, depth+1)
		}
		return out
	case []any:
		limit := len(x)
		truncated := false
		if maxSliceLen > 0 && limit > maxSliceLen {
			limit = maxSliceLen
			truncated = true
		}
		out := make([]any, 0, limit+1)
		for i := 0; i < limit; i++ {
			out = append(out, truncateAnyStringsForPersist(x[i], maxStrBytes, maxSliceLen, depth+1))
		}
		if truncated {
			out = append(out, fmt.Sprintf("...[数组已截断，原共 %d 项]...", len(x)))
		}
		return out
	case []map[string]any:
		limit := len(x)
		truncated := false
		if maxSliceLen > 0 && limit > maxSliceLen {
			limit = maxSliceLen
			truncated = true
		}
		out := make([]any, 0, limit+1)
		for i := 0; i < limit; i++ {
			out = append(out, truncateAnyStringsForPersist(x[i], maxStrBytes, maxSliceLen, depth+1))
		}
		if truncated {
			out = append(out, fmt.Sprintf("...[数组已截断，原共 %d 项]...", len(x)))
		}
		return out
	case []string:
		limit := len(x)
		truncated := false
		if maxSliceLen > 0 && limit > maxSliceLen {
			limit = maxSliceLen
			truncated = true
		}
		out := make([]string, 0, limit+1)
		for i := 0; i < limit; i++ {
			out = append(out, truncateUTF8HeadTail(x[i], maxStrBytes))
		}
		if truncated {
			out = append(out, fmt.Sprintf("...[数组已截断，原共 %d 项]...", len(x)))
		}
		return out
	default:
		return v
	}
}

// truncateToolInputForPersist 为新落盘的工具参数设置体积护栏（默认 32 KiB），保留关键定位字段并附带截断字节提示。
func truncateToolInputForPersist(raw any, maxBytes int) any {
	if raw == nil || maxBytes <= 0 {
		return raw
	}
	// 快路径：绝大多数工具参数远小于上限，零分配直接放行
	if estimateAnyBytes(raw, maxBytes/2) <= maxBytes/2 {
		return raw
	}
	rawJSON, err := json.Marshal(raw)
	if err != nil {
		return raw
	}
	if len(rawJSON) <= maxBytes {
		return raw
	}
	if s, ok := raw.(string); ok {
		return truncateUTF8HeadTail(s, maxBytes)
	}

	// 第一档：单字段字符串收紧至 maxBytes/2，尽量保持普通元字段完好
	pass1 := truncateAnyStringsForPersist(raw, maxBytes/2, 60, 0)
	if b1, err := json.Marshal(pass1); err == nil && len(b1) <= maxBytes {
		return pass1
	}

	// 第二档：进一步压缩字段和数组元素
	pass2 := truncateAnyStringsForPersist(raw, 2048, 24, 0)
	if b2, err := json.Marshal(pass2); err == nil && len(b2) <= maxBytes {
		return pass2
	}

	// 兜底摘要：保留常用定位字段 + 原始 JSON 头尾摘要，严格控体积且显式标注截断字节数
	summary := make(map[string]any, 8)
	if obj, ok := raw.(map[string]any); ok {
		for _, k := range []string{"ServerName", "ToolName", "Path", "AbsolutePath", "TargetFile", "file_path", "path", "CommandLine", "DirectoryPath", "Query", "Pattern"} {
			if val, exists := obj[k]; exists && val != nil {
				if sv, ok2 := val.(string); ok2 {
					summary[k] = truncateUTF8HeadTail(sv, 512)
				}
			}
		}
	}
	previewBudget := maxBytes - 1024
	if previewBudget < 512 {
		previewBudget = 512
	}
	summary["_truncated"] = true
	summary["_originalBytes"] = len(rawJSON)
	summary["_preview"] = truncateUTF8HeadTail(string(rawJSON), previewBudget)
	return summary
}

// capToolPartForPersist 对单条工具调用片段执行落盘体积护栏截断。
func capToolPartForPersist(p *HubPart) {
	if p == nil || p.Type != "tool" {
		return
	}
	if len(p.Output) > maxPersistToolOutputBytes {
		p.Output = truncateUTF8HeadTail(p.Output, maxPersistToolOutputBytes)
	}
	if p.Input != nil {
		p.Input = truncateToolInputForPersist(p.Input, maxPersistToolInputBytes)
	}
}

// capPartsForPersist 返回经过体积护栏保护的片段副本（或就地保护新切片），避免超大工具日志膨胀会话 JSON。
func capPartsForPersist(parts []HubPart) []HubPart {
	if len(parts) == 0 {
		return parts
	}
	out := make([]HubPart, len(parts))
	for i, p := range parts {
		cp := p
		if len(p.SubTools) > 0 {
			cp.SubTools = append([]string(nil), p.SubTools...)
		}
		capToolPartForPersist(&cp)
		out[i] = cp
	}
	return out
}

// capMessagesForPersist 在落盘前以零分配快路径检查消息列表中的所有工具片段，仅对超限项执行截断。
func capMessagesForPersist(msgs []HubMessage) {
	for i := range msgs {
		for j := range msgs[i].Parts {
			if msgs[i].Parts[j].Type == "tool" {
				capToolPartForPersist(&msgs[i].Parts[j])
			}
		}
	}
}

// syncRecordMetaLocked 从已加载的 rec.Messages 提取轻量元数据缓存，供正文释放后列表/摘要查询零读盘使用。
func syncRecordMetaLocked(rec *cliSessionRecord) {
	if rec == nil || rec.messagesEvicted {
		return
	}
	rec.metaMessageCount = len(rec.Messages)
	rec.metaOutcome = ""
	rec.metaResultID = ""
	rec.metaResultAt = 0
	rec.metaLastPreview = ""
	if n := len(rec.Messages); n > 0 {
		m := rec.Messages[n-1]
		rec.metaLastPreview = truncateRunes(strings.Join(strings.Fields(extractMessagePlainText(m)), " "), 120)
		switch m.Role {
		case "assistant":
			rec.metaOutcome = "succeeded"
			rec.metaResultID = m.ID
			rec.metaResultAt = m.CreatedAt
		case "error":
			rec.metaOutcome = "failed"
			if m.Text == "已中止生成" {
				rec.metaOutcome = "interrupted"
			}
			rec.metaResultID = m.ID
			rec.metaResultAt = m.CreatedAt
		}
	}
}

func (a *CLIHub) messageCountLocked(rec *cliSessionRecord) int {
	if rec == nil {
		return 0
	}
	if !rec.messagesEvicted {
		return len(rec.Messages)
	}
	return rec.metaMessageCount
}

// isSessionPinnedLocked 判断会话是否处于运行中/有后台任务/有待合批队列，此类活跃会话绝不允许被 LRU 逐出或自动清理。
func (a *CLIHub) isSessionPinnedLocked(id string, rec *cliSessionRecord) bool {
	if rec == nil {
		return false
	}
	if rec.Busy {
		return true
	}
	if a.activeTurns[id] != nil || a.turnDone[id] != nil || a.mainTurnMeta[id] != nil || a.cancels[id] != nil {
		return true
	}
	if len(a.subTurns[id]) > 0 {
		return true
	}
	if len(a.queuedTurns[id]) > 0 {
		return true
	}
	if a.steering[id] {
		return true
	}
	return false
}

func (a *CLIHub) hotSessionLimitLocked() int {
	if a.maxHotSessions > 0 {
		return a.maxHotSessions
	}
	return defaultMaxHotSessions
}

func (a *CLIHub) touchLRULocked(id string) {
	if id == "" {
		return
	}
	if a.msgLRU == nil {
		a.msgLRU = list.New()
	}
	if a.msgLRUElems == nil {
		a.msgLRUElems = make(map[string]*list.Element)
	}
	if el, ok := a.msgLRUElems[id]; ok {
		a.msgLRU.MoveToFront(el)
		return
	}
	a.msgLRUElems[id] = a.msgLRU.PushFront(id)
}

func (a *CLIHub) removeLRULocked(id string) {
	if a.msgLRU == nil || a.msgLRUElems == nil {
		return
	}
	if el, ok := a.msgLRUElems[id]; ok {
		a.msgLRU.Remove(el)
		delete(a.msgLRUElems, id)
	}
}

// evictColdSessionsLocked 当热会话正文数超过上限时，从最久未访问端释放空闲会话的 Messages 内存；
// 活跃会话（Busy / activeSubTurn / 待合批队列等）与当前访问会话 keepID 绝不被逐出。
func (a *CLIHub) evictColdSessionsLocked(keepID string) {
	limit := a.hotSessionLimitLocked()
	if a.msgLRU == nil || a.msgLRU.Len() <= limit {
		return
	}
	for el := a.msgLRU.Back(); el != nil && a.msgLRU.Len() > limit; {
		prev := el.Prev()
		sid, _ := el.Value.(string)
		if sid == keepID {
			el = prev
			continue
		}
		rec := a.sessions[sid]
		if rec == nil {
			a.msgLRU.Remove(el)
			delete(a.msgLRUElems, sid)
			el = prev
			continue
		}
		if a.isSessionPinnedLocked(sid, rec) {
			el = prev
			continue
		}
		// 仅在磁盘上已有对应持久化文件时才释放内存正文，防止未落盘数据丢失
		if a.paths[sid] == "" {
			el = prev
			continue
		}
		syncRecordMetaLocked(rec)
		rec.Messages = nil
		rec.messagesEvicted = true
		a.msgLRU.Remove(el)
		delete(a.msgLRUElems, sid)
		el = prev
	}
}

// ensureMessagesLoadedLocked 确保目标会话的完整 Messages 已加载进内存并刷新 LRU 活跃度。
// 调用方必须已持有 a.mu；若从磁盘按需回载失败，显式返回错误，绝不静默以空消息覆盖磁盘。
func (a *CLIHub) ensureMessagesLoadedLocked(rec *cliSessionRecord) error {
	if rec == nil {
		return nil
	}
	if !rec.messagesEvicted {
		a.touchLRULocked(rec.ID)
		return nil
	}
	p := a.paths[rec.ID]
	if p == "" {
		if rec.Messages == nil {
			rec.Messages = []HubMessage{}
		}
		rec.messagesEvicted = false
		syncRecordMetaLocked(rec)
		a.touchLRULocked(rec.ID)
		a.evictColdSessionsLocked(rec.ID)
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return fmt.Errorf("按需加载会话正文失败 (%s): %w", rec.ID, err)
	}
	var disk struct {
		Messages []HubMessage `json:"messages"`
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		return fmt.Errorf("解析会话正文失败 (%s): %w", rec.ID, err)
	}
	if disk.Messages == nil {
		disk.Messages = []HubMessage{}
	}
	rec.Messages = disk.Messages
	rec.messagesEvicted = false
	syncRecordMetaLocked(rec)
	a.touchLRULocked(rec.ID)
	a.evictColdSessionsLocked(rec.ID)
	return nil
}

// HotSessionCount 返回当前在内存中常驻完整 Messages 正文的会话数量。
func (a *CLIHub) HotSessionCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.msgLRU == nil {
		return 0
	}
	return a.msgLRU.Len()
}

// SetArchive 绑定 Markdown 归档管理器，供自动清理过期隐藏会话时同步清理 .md 归档文件。
func (a *CLIHub) SetArchive(archive *ChatArchive) {
	a.mu.Lock()
	a.archive = archive
	a.mu.Unlock()
}

// SetPruneProtector 注册受保护会话集合回调（如助理主/历史会话、复用型自动化绑定会话），清理时无条件跳过。
func (a *CLIHub) SetPruneProtector(fn func() map[string]struct{}) {
	a.mu.Lock()
	a.pruneProtector = fn
	a.mu.Unlock()
}

func isRecordPinnedMeta(rec *cliSessionRecord) bool {
	if rec == nil || len(rec.Metadata) == 0 {
		return false
	}
	if v, ok := rec.Metadata["pinned"].(bool); ok && v {
		return true
	}
	return false
}

// PruneHiddenSessions 按「保留最近 N 天（默认 7 天）且最多最近 M 条（默认 60 条）」自动清理空闲的 hidden=true 自动化历史会话。
// 严格保护：绝不删除普通可见会话（Hidden=false）、任何助理关联会话（AssistantID!=""）、置顶会话、运行中会话或受保护清单中的会话。
func (a *CLIHub) PruneHiddenSessions(now time.Time) []string {
	a.mu.Lock()
	protector := a.pruneProtector
	archive := a.archive
	fts := a.fts
	maxAge := a.hiddenMaxAge
	if maxAge <= 0 {
		maxAge = defaultHiddenRetentionAge
	}
	maxCount := a.hiddenMaxCount
	if maxCount <= 0 {
		maxCount = defaultHiddenMaxCount
	}
	a.mu.Unlock()

	// 先在无锁状态下采集外部受保护会话 ID，避免与助理/自动化锁形成反向嵌套
	var protected map[string]struct{}
	if protector != nil {
		protected = protector()
	}

	type hiddenCandidate struct {
		id        string
		updatedAt int64
		createdAt int64
	}
	type pruneTarget struct {
		id       string
		jsonPath string
	}

	a.mu.Lock()
	var candidates []hiddenCandidate
	for id, rec := range a.sessions {
		if rec == nil || !rec.Hidden {
			continue
		}
		if strings.TrimSpace(rec.AssistantID) != "" {
			continue
		}
		if isRecordPinnedMeta(rec) {
			continue
		}
		if protected != nil {
			if _, keep := protected[id]; keep {
				continue
			}
		}
		if a.isSessionPinnedLocked(id, rec) {
			continue
		}
		ts := rec.UpdatedAt
		if ts <= 0 {
			ts = rec.CreatedAt
		}
		candidates = append(candidates, hiddenCandidate{
			id:        id,
			updatedAt: ts,
			createdAt: rec.CreatedAt,
		})
	}

	// 按最近活跃时间倒序排列：优先保留最新的 maxCount 条且在 maxAge 内的隐藏会话
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].updatedAt != candidates[j].updatedAt {
			return candidates[i].updatedAt > candidates[j].updatedAt
		}
		if candidates[i].createdAt != candidates[j].createdAt {
			return candidates[i].createdAt > candidates[j].createdAt
		}
		return candidates[i].id > candidates[j].id
	})

	cutoffMs := now.Add(-maxAge).UnixMilli()
	var targets []pruneTarget
	for idx, c := range candidates {
		overCount := idx >= maxCount
		overAge := c.updatedAt > 0 && c.updatedAt < cutoffMs
		if !overCount && !overAge {
			continue
		}
		targets = append(targets, pruneTarget{
			id:       c.id,
			jsonPath: a.paths[c.id],
		})
		a.removeLRULocked(c.id)
		delete(a.finishedSubTurns, c.id)
		delete(a.paths, c.id)
		delete(a.sessions, c.id)
	}
	a.mu.Unlock()

	if len(targets) == 0 {
		return nil
	}

	prunedIDs := make([]string, 0, len(targets))
	for _, t := range targets {
		if t.jsonPath != "" {
			_ = os.Remove(t.jsonPath)
			a.pruneEmptyDirs(filepath.Dir(t.jsonPath))
			if fts != nil {
				fts.NotifySessionSaved(t.jsonPath)
			}
		}
		_ = os.Remove(a.checkpointPath(t.id))
		if archive != nil {
			archive.RemoveSession(t.id)
		}
		a.discard(t.id)
		prunedIDs = append(prunedIDs, t.id)
	}
	log.Printf("已自动清理 %d 条过期隐藏自动化会话（保留策略：近 %d 天且最多 %d 条）", len(prunedIDs), int(maxAge/(24*time.Hour)), maxCount)
	return prunedIDs
}

// StartHiddenSessionCleaner 定期在后台清理超期或超量的空闲隐藏自动化会话。
func (a *CLIHub) StartHiddenSessionCleaner(ctx context.Context) {
	ticker := time.NewTicker(defaultHiddenCleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			a.PruneHiddenSessions(now)
		}
	}
}
