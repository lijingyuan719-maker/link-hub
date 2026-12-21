package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	maxNotepadKeyLen     = 128
	maxNotepadValueBytes = 16 * 1024
	maxNotepadKeysPerJob = 100
)

// NotepadEntry 表示自动化任务游标 KV 中的单条记录（如上次已处理的工单 ID、时间戳或哈希）。
type NotepadEntry struct {
	Value     string `json:"value"`
	UpdatedAt int64  `json:"updatedAt"`
}

type automationNotepadDisk struct {
	Version int                                `json:"version"`
	Jobs    map[string]map[string]NotepadEntry `json:"jobs"`
}

// AutomationNotepad 管理云端自动化任务的轻量持久化游标 KV，默认落盘 /opt/remote-agent-hub/data/automation-notepad.json。
type AutomationNotepad struct {
	mu       sync.Mutex
	filePath string
	jobs     map[string]map[string]NotepadEntry
}

// NewAutomationNotepad 创建并加载自动化任务游标 KV 存储。
func NewAutomationNotepad(filePath string) (*AutomationNotepad, error) {
	n := &AutomationNotepad{
		filePath: filepath.Clean(strings.TrimSpace(filePath)),
		jobs:     make(map[string]map[string]NotepadEntry),
	}
	if err := n.loadLocked(); err != nil {
		return nil, err
	}
	return n, nil
}

func validateNotepadID(raw, label string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("%s不能为空", label)
	}
	if len(s) > maxNotepadKeyLen {
		return "", fmt.Errorf("%s长度超过上限（%d 字节）", label, maxNotepadKeyLen)
	}
	if strings.ContainsAny(s, "\r\n\x00/") {
		return "", fmt.Errorf("%s包含非法字符", label)
	}
	return s, nil
}

func (n *AutomationNotepad) loadLocked() error {
	if n.filePath == "" || n.filePath == "." {
		return nil
	}
	raw, err := os.ReadFile(n.filePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取自动化游标文件失败: %w", err)
	}
	var disk automationNotepadDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		return fmt.Errorf("解析自动化游标文件失败: %w", err)
	}
	if disk.Jobs != nil {
		n.jobs = disk.Jobs
	}
	return nil
}

func (n *AutomationNotepad) saveLocked() error {
	if n.filePath == "" || n.filePath == "." {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(n.filePath), 0700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(automationNotepadDisk{Version: 1, Jobs: n.jobs}, "", "  ")
	if err != nil {
		return err
	}
	tmp := n.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, n.filePath)
}

// List 返回指定任务 ID 下的全部游标 KV 副本。
func (n *AutomationNotepad) List(jobID string) (map[string]NotepadEntry, error) {
	jid, err := validateNotepadID(jobID, "任务 ID")
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	out := make(map[string]NotepadEntry)
	for k, v := range n.jobs[jid] {
		out[k] = v
	}
	return out, nil
}

// Get 读取指定任务 ID 下某个键的游标值。
func (n *AutomationNotepad) Get(jobID, key string) (NotepadEntry, bool, error) {
	jid, err := validateNotepadID(jobID, "任务 ID")
	if err != nil {
		return NotepadEntry{}, false, err
	}
	k, err := validateNotepadID(key, "游标键名")
	if err != nil {
		return NotepadEntry{}, false, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if bucket := n.jobs[jid]; bucket != nil {
		if entry, ok := bucket[k]; ok {
			return entry, true, nil
		}
	}
	return NotepadEntry{}, false, nil
}

// Set 写入或更新指定任务 ID 下的某个游标键并原子落盘。
func (n *AutomationNotepad) Set(jobID, key, value string) (NotepadEntry, error) {
	jid, err := validateNotepadID(jobID, "任务 ID")
	if err != nil {
		return NotepadEntry{}, err
	}
	k, err := validateNotepadID(key, "游标键名")
	if err != nil {
		return NotepadEntry{}, err
	}
	if len(value) > maxNotepadValueBytes {
		return NotepadEntry{}, fmt.Errorf("游标值体积超过上限（%d 字节）", maxNotepadValueBytes)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	bucket := n.jobs[jid]
	if bucket == nil {
		bucket = make(map[string]NotepadEntry)
		n.jobs[jid] = bucket
	}
	if _, exists := bucket[k]; !exists && len(bucket) >= maxNotepadKeysPerJob {
		return NotepadEntry{}, fmt.Errorf("单任务游标键数量已达上限（%d 个）", maxNotepadKeysPerJob)
	}
	prev, hadPrev := bucket[k]
	entry := NotepadEntry{
		Value:     value,
		UpdatedAt: time.Now().UnixMilli(),
	}
	bucket[k] = entry
	if err := n.saveLocked(); err != nil {
		if hadPrev {
			bucket[k] = prev
		} else {
			delete(bucket, k)
		}
		return NotepadEntry{}, fmt.Errorf("保存自动化游标失败: %w", err)
	}
	return entry, nil
}

// Delete 删除指定任务 ID 下的单个游标键。
func (n *AutomationNotepad) Delete(jobID, key string) (bool, error) {
	jid, err := validateNotepadID(jobID, "任务 ID")
	if err != nil {
		return false, err
	}
	k, err := validateNotepadID(key, "游标键名")
	if err != nil {
		return false, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	bucket := n.jobs[jid]
	if bucket == nil {
		return false, nil
	}
	prev, ok := bucket[k]
	if !ok {
		return false, nil
	}
	delete(bucket, k)
	if len(bucket) == 0 {
		delete(n.jobs, jid)
	}
	if err := n.saveLocked(); err != nil {
		if n.jobs[jid] == nil {
			n.jobs[jid] = make(map[string]NotepadEntry)
		}
		n.jobs[jid][k] = prev
		return false, fmt.Errorf("保存自动化游标失败: %w", err)
	}
	return true, nil
}

// ClearJob 清理已删除自动化任务的全部游标记录。
func (n *AutomationNotepad) ClearJob(jobID string) error {
	jid := strings.TrimSpace(jobID)
	if jid == "" {
		return errors.New("任务 ID 不能为空")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, ok := n.jobs[jid]; !ok {
		return nil
	}
	delete(n.jobs, jid)
	return n.saveLocked()
}
