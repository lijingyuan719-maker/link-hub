package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 进度频繁变化，只写小快照，不为每个工具事件重写整份聊天记录。
// 启动和结束都由会话 JSON 标明有效的消息 ID，过期快照不会变成活跃任务。
func (a *CLIHub) checkpointPath(id string) string {
	return filepath.Join(a.chatsDir, ".progress", sanitizeSegment(id, "session")+".state")
}

func (a *CLIHub) checkpointLocked(id, key string, prev, cur *HubLiveState) {
	if cur == nil {
		return
	}
	if a.lastCheckpoint == nil {
		a.lastCheckpoint = make(map[string]time.Time)
	}
	// 首次及切换步骤立即保存，同一步的心跳最多三秒写一次。
	if prev != nil && prev.Kind == cur.Kind && prev.Title == cur.Title && prev.StepStartedAt == cur.StepStartedAt && time.Since(a.lastCheckpoint[key]) < 3*time.Second {
		return
	}
	a.lastCheckpoint[key] = time.Now()
	data, err := json.Marshal(a.activeTasksLocked(id))
	if err == nil {
		err = writeFileAtomic(a.checkpointPath(id), data, 0600)
	}
	if err != nil {
		log.Printf("保存任务进度失败 %s: %v", id, err)
	}
}

func (a *CLIHub) interruptionNote(rec *cliSessionRecord) string {
	var saved []HubActiveTask
	if data, err := os.ReadFile(a.checkpointPath(rec.ID)); err == nil {
		if err = json.Unmarshal(data, &saved); err != nil {
			log.Printf("读取进度失败 %s: %v", rec.ID, err)
		}
	}
	var lines []string
	for _, task := range rec.ActiveTasks {
		for _, snap := range saved {
			if snap.AssistantMessageID == task.AssistantMessageID && snap.LiveState != nil {
				task.LiveState = snap.LiveState
			}
		}
		detail := task.CurrentStep
		if st := task.LiveState; st != nil {
			detail = strings.TrimSpace(st.Title + " " + st.Detail)
			if st.SubagentSteps > 0 {
				detail += fmt.Sprintf("（第 %d 步）", st.SubagentSteps)
			}
		}
		lines = append(lines, strings.TrimSpace("· "+task.Label+" "+detail))
	}
	if n := len(rec.QueuedItems); n > 0 {
		lines = append(lines, fmt.Sprintf("有 %d 条补充尚未交给模型，请核对上方消息。", n))
	}
	return strings.TrimSpace("服务重启，以下工作已中断。已保留进度，未自动重做；可发送「继续」先核对执行结果。\n" + strings.Join(lines, "\n"))
}

// 不自动重放可能已经产生外部效果的请求，旧进度作为中断记录长期保留。
func (a *CLIHub) recoverInterrupted(rec *cliSessionRecord) {
	if len(rec.ActiveTasks) == 0 && len(rec.QueuedItems) == 0 {
		return
	}
	now := time.Now().UnixMilli()
	rec.Messages = append(rec.Messages, HubMessage{ID: newSessionID(), Role: "error", CreatedAt: now, Text: a.interruptionNote(rec)})
	rec.ActiveTasks = nil
	rec.QueuedItems = nil
	rec.QueuedCount = 0
	rec.UpdatedAt = now
	if err := a.saveLocked(rec); err != nil {
		log.Printf("中断记录落盘失败 %s: %v", rec.ID, err)
	}
}
