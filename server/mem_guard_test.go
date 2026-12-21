package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseMemAvailableMiB(t *testing.T) {
	sample := `MemTotal:        3819348 kB
MemFree:          139924 kB
MemAvailable:    1258980 kB
Buffers:           34496 kB
`
	mib, ok := parseMemAvailableMiB(sample)
	if !ok || mib != 1258980/1024 {
		t.Fatalf("parseMemAvailableMiB got (%d, %v), want (%d, true)", mib, ok, 1258980/1024)
	}
	if _, ok := parseMemAvailableMiB("MemTotal: 1000 kB\n"); ok {
		t.Fatalf("缺少 MemAvailable 字段时应返回 ok=false")
	}
	if _, ok := parseMemAvailableMiB("MemAvailable: bad kB\n"); ok {
		t.Fatalf("非法 MemAvailable 数值时应返回 ok=false")
	}
}

func TestAgyRuntimeEvictIdleWorkers(t *testing.T) {
	rt := &agyRuntime{workers: make(map[string]*agyWorker)}
	var closedMu sync.Mutex
	closedIDs := make(map[string]bool)
	makeWorker := func(id string, busy, alive bool, lastUsed time.Time) *agyWorker {
		done := make(chan struct{})
		if !alive {
			close(done)
		}
		return &agyWorker{
			done:     done,
			busy:     busy,
			lastUsed: lastUsed,
			cancel: func() {
				closedMu.Lock()
				closedIDs[id] = true
				closedMu.Unlock()
			},
		}
	}

	now := time.Now()
	rt.workers["busy1"] = makeWorker("busy1", true, true, now.Add(-20*time.Minute))
	rt.workers["idle_old"] = makeWorker("idle_old", false, true, now.Add(-4*time.Minute))
	rt.workers["idle_mid"] = makeWorker("idle_mid", false, true, now.Add(-2*time.Minute))
	rt.workers["idle_hot"] = makeWorker("idle_hot", false, true, now.Add(-10*time.Second))
	rt.workers["dead1"] = makeWorker("dead1", false, false, now.Add(-1*time.Minute))

	// 1. 保留 1 个最热空闲进程：应回收 idle_old、idle_mid 与已退出的 dead1，保留 idle_hot 与 busy1
	evicted := rt.EvictIdleWorkers(1)
	if evicted != 2 {
		t.Fatalf("EvictIdleWorkers(1) 应回收 2 个存活空闲进程，实际 %d", evicted)
	}
	if _, ok := rt.workers["busy1"]; !ok {
		t.Fatalf("运行中的 busy1 绝不能被驱逐")
	}
	if _, ok := rt.workers["idle_hot"]; !ok {
		t.Fatalf("最热的 idle_hot 应被保留")
	}
	if _, ok := rt.workers["idle_old"]; ok {
		t.Fatalf("idle_old 应已被驱逐")
	}
	if _, ok := rt.workers["dead1"]; ok {
		t.Fatalf("dead1 应已被清理")
	}
	closedMu.Lock()
	if !closedIDs["idle_old"] || !closedIDs["idle_mid"] || closedIDs["idle_hot"] || closedIDs["busy1"] {
		t.Fatalf("关闭进程集合不符: %+v", closedIDs)
	}
	closedMu.Unlock()

	// 2. EvictIdleWorkers(0) 回收全部空闲进程，但仍不中断 busy1
	evicted2 := rt.EvictIdleWorkers(0)
	if evicted2 != 1 {
		t.Fatalf("EvictIdleWorkers(0) 应回收剩余 1 个空闲进程，实际 %d", evicted2)
	}
	if _, ok := rt.workers["busy1"]; !ok {
		t.Fatalf("busy1 仍应保留")
	}
	if _, ok := rt.workers["idle_hot"]; ok {
		t.Fatalf("idle_hot 应已被回收")
	}
}

type blockingMemGuardEngine struct {
	mu       sync.Mutex
	release  chan struct{}
	evicted  atomic.Int32
	onEvict  func()
	maxKeepS []int
}

func (e *blockingMemGuardEngine) run(ctx context.Context, _ *cliTurn) cliResult {
	select {
	case <-ctx.Done():
		return cliResult{err: ctx.Err()}
	case <-e.release:
		return cliResult{parts: []HubPart{{Type: "text", Text: "完成"}}}
	}
}
func (e *blockingMemGuardEngine) title(context.Context, string, *ModelRef) (string, error) {
	return "标题", nil
}
func (e *blockingMemGuardEngine) ListModels(context.Context) ([]HubModel, error) {
	return []HubModel{{ProviderID: "agy", ID: "test-model", Name: "Test"}}, nil
}
func (e *blockingMemGuardEngine) warm(string, *ModelRef) bool { return false }
func (e *blockingMemGuardEngine) discard(string)              {}
func (e *blockingMemGuardEngine) EvictIdleWorkers(maxKeep int) int {
	e.mu.Lock()
	e.maxKeepS = append(e.maxKeepS, maxKeep)
	fn := e.onEvict
	e.mu.Unlock()
	if fn != nil {
		fn()
	}
	e.evicted.Add(1)
	return 1
}

func TestBackgroundDispatchMemoryGuardAndNewLimits(t *testing.T) {
	root := t.TempDir()
	eng := &blockingMemGuardEngine{release: make(chan struct{})}
	defer close(eng.release)

	nodes := NewNodeManager("", "", "")
	nodes.nodes = []NodeConfig{{ID: "cloud", Name: "腾讯云", OS: "linux", DefaultDir: root}}
	hub := newCLIHub("agy", eng, root, filepath.Join(root, "chats"), nodes)
	hub.memEvictSettle = 0
	hub.memEvictSettleSet = true

	// 1. 构造 v1 旧注册表（含旧默认 maxConcurrency=3 与显式配置 7），验证重载平滑升级 3->5 且保留 7
	storePath := filepath.Join(root, "hub-assistants.json")
	assistantsDir := filepath.Join(root, "assistants")
	legacyPayload := assistantDiskPayload{
		Version: 1,
		Items: []*Assistant{
			{ID: "ast_a", Slug: "a", Name: "助理A", NodeID: "cloud", ProjectDir: root, ConcurrencyMode: "parallel", MaxConcurrency: 3},
			{ID: "ast_b", Slug: "b", Name: "助理B", NodeID: "cloud", ProjectDir: root, ConcurrencyMode: "parallel", MaxConcurrency: 7},
		},
	}
	raw, _ := json.Marshal(legacyPayload)
	if err := os.WriteFile(storePath, raw, 0600); err != nil {
		t.Fatalf("写入旧版注册表失败: %v", err)
	}
	mgr, err := NewAssistantManager(storePath, assistantsDir, hub)
	if err != nil {
		t.Fatalf("加载旧版助理注册表失败: %v", err)
	}
	hub.SetAssistants(mgr)

	if _, limitA := mgr.DispatchPolicy("ast_a"); limitA != 5 {
		t.Fatalf("旧版默认 maxConcurrency=3 应平滑升级为 5，实际 %d", limitA)
	}
	if _, limitB := mgr.DispatchPolicy("ast_b"); limitB != 7 {
		t.Fatalf("显式配置的 maxConcurrency=7 应保留，实际 %d", limitB)
	}

	ctx := context.Background()
	sessA, _, err := mgr.OpenSession(ctx, "ast_a")
	if err != nil {
		t.Fatalf("打开助理A会话失败: %v", err)
	}
	sessB, _, err := mgr.OpenSession(ctx, "ast_b")
	if err != nil {
		t.Fatalf("打开助理B会话失败: %v", err)
	}

	// 2. 动态内存水位检查：低于 380 MiB 时先驱逐空闲进程，回收后恢复至 460 MiB 应顺利放行
	var curMem atomic.Int64
	curMem.Store(340)
	hub.memAvailFn = func() (int64, bool) { return curMem.Load(), true }
	eng.onEvict = func() { curMem.Store(460) }

	if _, _, err := hub.DispatchBackgroundTask(ctx, sessA.ID, "任务1", "执行任务1", "", "", nil); err != nil {
		t.Fatalf("回收后内存恢复到 460 MiB 应放行，实际失败: %v", err)
	}
	if eng.evicted.Load() != 1 {
		t.Fatalf("低于 380 MiB 应触发 1 次 EvictIdleWorkers(0)，实际 %d 次", eng.evicted.Load())
	}

	// 3. 动态内存水位检查：回收后仍低于 260 MiB 应温和限流拒绝，保护语音引擎不 OOM
	curMem.Store(210)
	eng.onEvict = func() { curMem.Store(230) }
	if _, _, err := hub.DispatchBackgroundTask(ctx, sessA.ID, "低内存任务", "不应启动", "", "", nil); err == nil {
		t.Fatalf("回收后仍低于 260 MiB 应拒绝派发")
	} else if !strings.Contains(err.Error(), "可用内存不足") || !strings.Contains(err.Error(), "语音引擎") {
		t.Fatalf("限流报错信息不够清晰: %v", err)
	}

	// 4. 内存充足（>= 380 MiB）时不触发驱逐；验证单助理上限 5 与全局上限 8
	curMem.Store(900)
	eng.onEvict = nil
	evictBefore := eng.evicted.Load()
	for i := 2; i <= 5; i++ {
		if _, _, err := hub.DispatchBackgroundTask(ctx, sessA.ID, "任务", "内容", "", "", nil); err != nil {
			t.Fatalf("助理A第 %d 个并行任务应允许（新默认上限 5），实际失败: %v", i, err)
		}
	}
	if eng.evicted.Load() != evictBefore {
		t.Fatalf("内存充足时不应触发驱逐")
	}
	if _, _, err := hub.DispatchBackgroundTask(ctx, sessA.ID, "超额任务", "第6个", "", "", nil); err == nil || !strings.Contains(err.Error(), "上限（5 个）") {
		t.Fatalf("助理A第 6 个任务应命中单助理上限 5，实际 err=%v", err)
	}

	// 助理B 再并发 3 个达到全局 8 个，第 9 个应命中全局上限 8
	for i := 1; i <= 3; i++ {
		if _, _, err := hub.DispatchBackgroundTask(ctx, sessB.ID, "B任务", "内容", "", "", nil); err != nil {
			t.Fatalf("助理B第 %d 个任务（全局第 %d 个）应允许，实际失败: %v", i, 5+i, err)
		}
	}
	if _, _, err := hub.DispatchBackgroundTask(ctx, sessB.ID, "全局超额", "第9个", "", "", nil); err == nil || !strings.Contains(err.Error(), "上限（8 个）") {
		t.Fatalf("全局第 9 个任务应命中全局上限 8，实际 err=%v", err)
	}
}
