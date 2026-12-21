package main

import (
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// 后台任务派发前的动态内存水位护栏（单位 MiB）：
	// 1. 低于 380 MiB 时先主动驱逐全部空闲 agy 进程并重新检测；
	// 2. 驱逐后仍低于 260 MiB 时温和限流，保护常驻语音引擎与系统不发生 OOM。
	bgMemWarnThresholdMiB int64 = 380
	bgMemHardFloorMiB     int64 = 260
	defaultMemEvictSettle       = 250 * time.Millisecond
)

// idleWorkerEvictor 由支持空闲进程池回收的引擎（如 agyRuntime）实现。
type idleWorkerEvictor interface {
	EvictIdleWorkers(maxKeep int) int
}

// parseMemAvailableMiB 解析 Linux /proc/meminfo 文本中的 MemAvailable 数值并换算为 MiB。
func parseMemAvailableMiB(raw string) (int64, bool) {
	for _, line := range strings.Split(raw, "\n") {
		if !strings.HasPrefix(line, "MemAvailable:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0, false
		}
		val, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || val < 0 {
			return 0, false
		}
		unit := "kb"
		if len(fields) >= 3 {
			unit = strings.ToLower(strings.TrimSpace(fields[2]))
		}
		switch unit {
		case "kb", "kib":
			return val / 1024, true
		case "mb", "mib":
			return val, true
		case "gb", "gib":
			return val * 1024, true
		case "b", "bytes":
			return val / (1024 * 1024), true
		default:
			return val / 1024, true
		}
	}
	return 0, false
}

// readLinuxMemAvailableMiB 读取本机 Linux /proc/meminfo 中的可用内存（MiB）；非 Linux 环境返回 (0, false)。
func readLinuxMemAvailableMiB() (int64, bool) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, false
	}
	return parseMemAvailableMiB(string(raw))
}

// EvictIdleWorkers 主动驱逐所有已注册引擎中超出 maxKeep 数量的空闲常驻进程，返回实际回收的存活空闲进程数。
func (a *CLIHub) EvictIdleWorkers(maxKeep int) int {
	if maxKeep < 0 {
		maxKeep = 0
	}
	a.mu.Lock()
	engines := make([]cliEngine, 0, len(a.engines))
	for _, eng := range a.engines {
		if eng != nil {
			engines = append(engines, eng)
		}
	}
	a.mu.Unlock()

	total := 0
	for _, eng := range engines {
		if ev, ok := eng.(idleWorkerEvictor); ok {
			total += ev.EvictIdleWorkers(maxKeep)
		}
	}
	return total
}

// checkBackgroundMemoryGuard 在启动新的后台并发任务前核查云端可用内存水位（调用方不得持有 a.mu）。
func (a *CLIHub) checkBackgroundMemoryGuard() error {
	a.mu.Lock()
	fn := a.memAvailFn
	settle := defaultMemEvictSettle
	if a.memEvictSettleSet {
		settle = a.memEvictSettle
	}
	a.mu.Unlock()

	if fn == nil {
		fn = readLinuxMemAvailableMiB
	}
	availMiB, ok := fn()
	if !ok || availMiB >= bgMemWarnThresholdMiB {
		return nil
	}

	evicted := a.EvictIdleWorkers(0)
	log.Printf("[mem-guard] 云端可用内存偏低 (%d MiB < %d MiB)，已主动回收 %d 个空闲常驻进程", availMiB, bgMemWarnThresholdMiB, evicted)
	if evicted > 0 && settle > 0 {
		time.Sleep(settle)
	}
	availAfter, okAfter := fn()
	if okAfter && availAfter < bgMemHardFloorMiB {
		log.Printf("[mem-guard] 回收 %d 个空闲进程后可用内存仍不足 (%d MiB < %d MiB)，暂缓派发新后台任务以保护语音引擎", evicted, availAfter, bgMemHardFloorMiB)
		return fmt.Errorf("云端可用内存不足（当前仅剩 %d MiB，已回收 %d 个空闲进程，安全底线 %d MiB），为保护语音引擎与系统稳定暂缓派发新后台任务，请待现有任务完成后重试", availAfter, evicted, bgMemHardFloorMiB)
	}
	return nil
}
