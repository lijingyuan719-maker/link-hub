package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestParseSSListeningSSHD(t *testing.T) {
	sample := `LISTEN 0 128 127.0.0.1:18102 0.0.0.0:* users:(("sshd-session",pid=3559206,fd=10))
LISTEN 0 128 127.0.0.1:18101 0.0.0.0:* users:(("sshd-session",pid=2498034,fd=10))
LISTEN 0 4096 127.0.0.1:18102 0.0.0.0:* users:(("agenthub-server",pid=99999,fd=7))
LISTEN 0 128 0.0.0.0:18102 0.0.0.0:* users:(("sshd",pid=3742,fd=6))
`
	pids := parseSSListeningSSHD(sample, 18102)
	if len(pids) != 1 || pids[0] != 3559206 {
		t.Fatalf("应仅匹配 127.0.0.1:18102 的 sshd-session，实际得到: %v", pids)
	}
}

func TestNodeManager_EvictStaleTunnelAndRecover(t *testing.T) {
	// 启动一个只接受连接但永不回包的本地监听，模拟半死僵死 SSH 反向隧道
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听测试端口失败: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	stopAccept := make(chan struct{})
	defer close(stopAccept)
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				<-stopAccept
			}(c)
		}
	}()

	var mu sync.Mutex
	var evictedPorts []int
	mgr := &NodeManager{
		nodes: []NodeConfig{
			{
				ID:          "win",
				Name:        "Windows Test",
				OS:          "windows",
				BaseURL:     fmt.Sprintf("http://127.0.0.1:%d", port),
				Token:       "tok",
				HasLocalMCP: true,
			},
		},
		httpCli: &http.Client{Timeout: 300 * time.Millisecond},
		evictPortFn: func(p int) ([]int, error) {
			mu.Lock()
			evictedPorts = append(evictedPorts, p)
			mu.Unlock()
			return []int{43210}, nil
		},
	}

	// 1. RecoverNode 在探测到超时占坑时应立刻触发清理
	res, err := mgr.RecoverNode(context.Background(), "win")
	if err != nil {
		t.Fatalf("RecoverNode 失败: %v", err)
	}
	if res.Online || !res.Evicted || res.Reason != "evicted_stale_tunnel" {
		t.Fatalf("期望触发僵死隧道清理，实际: %+v", res)
	}
	mu.Lock()
	gotPorts := append([]int(nil), evictedPorts...)
	mu.Unlock()
	if len(gotPorts) != 1 || gotPorts[0] != port {
		t.Fatalf("期望清理端口 %d，实际: %v", port, gotPorts)
	}

	// 2. 端口未监听（connection refused）时，绝不应误触发清理
	lnClosed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("申请临时端口失败: %v", err)
	}
	deadPort := lnClosed.Addr().(*net.TCPAddr).Port
	_ = lnClosed.Close()

	mgr2 := &NodeManager{
		nodes: []NodeConfig{
			{
				ID:          "win",
				Name:        "Windows Dead",
				OS:          "windows",
				BaseURL:     fmt.Sprintf("http://127.0.0.1:%d", deadPort),
				Token:       "tok",
				HasLocalMCP: true,
			},
		},
		httpCli: &http.Client{Timeout: 300 * time.Millisecond},
		evictPortFn: func(p int) ([]int, error) {
			t.Fatalf("connection refused 不应触发僵死隧道清理: port=%d", p)
			return nil, nil
		},
	}
	res2, err := mgr2.RecoverNode(context.Background(), "win")
	if err != nil {
		t.Fatalf("RecoverNode(dead) 失败: %v", err)
	}
	if res2.Evicted || res2.Reason != "tunnel_not_connected" {
		t.Fatalf("期望返回 tunnel_not_connected，实际: %+v", res2)
	}
}

func TestRecoverPreservesSharedTunnel(t *testing.T) {
	for _, slow := range []string{"/_readyz", "/_health"} {
		t.Run(slow, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == slow {
					<-r.Context().Done()
					return
				}
				fmt.Fprint(w, `{"status":"ok"}`)
			}))
			defer srv.Close()
			cfg := NodeConfig{ID: "dual", BaseURL: srv.URL, RDPURL: srv.URL, HasLocalMCP: true, SupportsRDP: true, Token: "token"}
			m := &NodeManager{nodes: []NodeConfig{cfg}, httpCli: &http.Client{Timeout: 100 * time.Millisecond}, evictPortFn: func(p int) ([]int, error) { t.Errorf("不应中断共享隧道 %d", p); return nil, nil }}
			for i := 0; i < 2; i++ {
				m.ProbeAll(context.Background())
			}
			m.staleMu.Lock()
			if m.staleTimeouts[cfg.ID] != 0 || m.staleRDPTimeouts[cfg.ID] != 0 {
				t.Error("单通道超时不能累计为隧道故障")
			}
			m.staleMu.Unlock()
			res, err := m.RecoverNode(context.Background(), cfg.ID)
			if err != nil || res.Evicted || res.Reason != "partial_online" || res.Node.Online == res.Node.RDPOnline {
				t.Fatalf("单通道应保留: %+v %v", res, err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if _, err = m.RecoverNode(ctx, cfg.ID); err == nil {
				t.Fatal("请求取消不应触发隧道操作")
			}
		})
	}
}

func TestProbeDefaultsAndTimeouts(t *testing.T) {
	m := NewNodeManager("tok-mac", "tok-win", filepath.Join(t.TempDir(), "fav.json"))
	if m.mcpProbeTimeoutDur() != 5*time.Second {
		t.Fatalf("MCP 探活超时应为 5s，实际 %v", m.mcpProbeTimeoutDur())
	}
	if m.rdpProbeTimeoutDur() != 4*time.Second {
		t.Fatalf("RDP 探活超时应为 4s，实际 %v", m.rdpProbeTimeoutDur())
	}
	if m.staleFailThresholdCount() != 3 {
		t.Fatalf("连续失败阈值应为 3，实际 %d", m.staleFailThresholdCount())
	}
	if m.staleFailMinIntervalDur() != 10*time.Second {
		t.Fatalf("两次失败最小间隔应为 10s，实际 %v", m.staleFailMinIntervalDur())
	}
	if m.evictCooldownDur() != 45*time.Second {
		t.Fatalf("强杀冷却时间应为 45s，实际 %v", m.evictCooldownDur())
	}
	if m.tunnelGracePeriodDur() != 30*time.Second {
		t.Fatalf("新隧道豁免期应为 30s，实际 %v", m.tunnelGracePeriodDur())
	}
}

func TestProbeAll_ConcurrentBurstMinIntervalAndCooldown(t *testing.T) {
	// 启动一个永远挂起的测试 HTTP 服务模拟双通道半开僵死隧道
	hangSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer hangSrv.Close()

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 21, 20, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	var evictMu sync.Mutex
	evictCount := 0
	cfg := NodeConfig{
		ID:          "mac",
		Name:        "MacBook Air",
		BaseURL:     hangSrv.URL,
		RDPURL:      hangSrv.URL,
		HasLocalMCP: true,
		SupportsRDP: true,
		Token:       "tok",
	}
	m := &NodeManager{
		nodes:           []NodeConfig{cfg},
		httpCli:         &http.Client{Timeout: 60 * time.Millisecond},
		mcpProbeTimeout: 60 * time.Millisecond,
		rdpProbeTimeout: 60 * time.Millisecond,
		nowFn:           nowFn,
		evictPortFn: func(p int) ([]int, error) {
			evictMu.Lock()
			evictCount++
			evictMu.Unlock()
			return []int{9001}, nil
		},
	}

	// 1. 并发 5 次 ProbeAll 同时在 0s 超时：最小间隔 10s 应将连续计数严格压在 1 次，绝不误杀
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m.ProbeAll(context.Background())
		}()
	}
	wg.Wait()
	m.staleMu.Lock()
	c1 := m.staleTimeouts[cfg.ID]
	m.staleMu.Unlock()
	if c1 != 1 || evictCount != 0 {
		t.Fatalf("5 次并发 ProbeAll 不应把计数打满或触发强杀: count=%d evict=%d", c1, evictCount)
	}

	// 2. 间隔 5 秒（< 10s）再次超时：计数仍应停留在 1
	advance(5 * time.Second)
	m.ProbeAll(context.Background())
	m.staleMu.Lock()
	c2 := m.staleTimeouts[cfg.ID]
	m.staleMu.Unlock()
	if c2 != 1 || evictCount != 0 {
		t.Fatalf("小于 10s 间隔不应累加失败计数: count=%d evict=%d", c2, evictCount)
	}

	// 3. 距首次失败满 10s：累加为第 2 次，仍不触发（阈值 3）
	advance(5 * time.Second)
	m.ProbeAll(context.Background())
	m.staleMu.Lock()
	c3 := m.staleTimeouts[cfg.ID]
	m.staleMu.Unlock()
	if c3 != 2 || evictCount != 0 {
		t.Fatalf("满 10s 应累加至 2 且暂不强杀: count=%d evict=%d", c3, evictCount)
	}

	// 4. 再过 11s：累加至第 3 次，触发 1 次强杀
	advance(11 * time.Second)
	m.ProbeAll(context.Background())
	if evictCount != 1 {
		t.Fatalf("连续 3 次间隔 >=10s 超时后应触发 1 次强杀，实际 %d", evictCount)
	}

	// 5. 强杀后 45 秒冷却期内调用 tryEvictStalePorts 必须被拦截（先推进 31s 越过新隧道 30s 豁免但仍在 45s 冷却内）
	advance(31 * time.Second)
	if pids := m.tryEvictStalePorts(cfg, true, true); len(pids) != 0 {
		t.Fatalf("45s 冷却期内不应再次强杀，实际 pids=%v", pids)
	}
	if evictCount != 1 {
		t.Fatalf("冷却期内 evictCount 应保持 1，实际 %d", evictCount)
	}

	// 6. 满 45s 冷却期后再清理应放行
	advance(15 * time.Second)
	if pids := m.tryEvictStalePorts(cfg, true, true); len(pids) == 0 || evictCount != 2 {
		t.Fatalf("超过 45s 冷却期后应允许再次清理: pids=%v evictCount=%d", pids, evictCount)
	}
}

func TestProbeAll_NewTunnel30sGracePeriod(t *testing.T) {
	var stateMu sync.Mutex
	hang := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stateMu.Lock()
		shouldHang := hang
		stateMu.Unlock()
		if shouldHang {
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{"status":"ok","serverCount":3}`)
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 21, 20, 10, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	evictCount := 0
	cfg := NodeConfig{
		ID:          "mac",
		Name:        "MacBook Air",
		BaseURL:     srv.URL,
		RDPURL:      srv.URL,
		HasLocalMCP: true,
		SupportsRDP: true,
		Token:       "tok",
	}
	m := &NodeManager{
		nodes:           []NodeConfig{cfg},
		httpCli:         &http.Client{Timeout: 60 * time.Millisecond},
		mcpProbeTimeout: 60 * time.Millisecond,
		rdpProbeTimeout: 60 * time.Millisecond,
		nowFn:           nowFn,
		evictPortFn: func(p int) ([]int, error) {
			evictCount++
			return []int{9002}, nil
		},
	}

	// 1. t=0s 节点首次恢复在线，开启 30s 新隧道豁免期
	st := m.ProbeAll(context.Background())
	if !st[0].Online || !st[0].RDPOnline {
		t.Fatalf("期望节点初始在线，实际 %+v", st[0])
	}

	// 2. 切换为挂起；在 t=6s、t=17s、t=28s（均在 30s 豁免期内）反复探活与主动 Recover，绝不可误杀
	stateMu.Lock()
	hang = true
	stateMu.Unlock()
	for _, step := range []time.Duration{6 * time.Second, 11 * time.Second, 11 * time.Second} {
		advance(step)
		m.ProbeAll(context.Background())
		res, err := m.RecoverNode(context.Background(), cfg.ID)
		if err != nil {
			t.Fatal(err)
		}
		if res.Evicted || evictCount != 0 {
			t.Fatalf("新隧道 30 秒豁免期内绝不可触发强杀: evictCount=%d res=%+v", evictCount, res)
		}
	}

	// 3. 超过 30s 豁免期后，持续 3 次 >=10s 间隔超时才触发强杀
	advance(5 * time.Second) // t=33s（第 1 次）
	m.ProbeAll(context.Background())
	advance(11 * time.Second) // t=44s（第 2 次）
	m.ProbeAll(context.Background())
	if evictCount != 0 {
		t.Fatalf("未满 3 次超时不应提前强杀: evictCount=%d", evictCount)
	}
	advance(11 * time.Second) // t=55s（第 3 次）
	m.ProbeAll(context.Background())
	if evictCount != 1 {
		t.Fatalf("超过 30s 豁免期且连续 3 次间隔超时后应触发强杀，实际 %d", evictCount)
	}

	// 4. 模拟断线重连后立即遇到 6s 握手超时：强杀已标记 nodeDisconnected=true，新监听首次超时立即享受 30s 豁免
	advance(50 * time.Second) // 越过 45s 冷却，确保仅由 30s 豁免拦截
	m.ProbeAll(context.Background())
	if pids := m.tryEvictStalePorts(cfg, true, true); len(pids) != 0 || evictCount != 1 {
		t.Fatalf("断线重连后刚建立的新隧道在 30s 豁免期内不应被误杀: pids=%v evictCount=%d", pids, evictCount)
	}
}

func TestProbeAll_HealthyMCPProtectsSharedSSHFromRDPTimeouts(t *testing.T) {
	// MCP /_readyz 正常返回 200 OK，仅 RDP /_health 持续超时
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_health" {
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{"status":"ok","serverCount":3}`)
	}))
	defer srv.Close()

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 21, 20, 20, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curTime = curTime.Add(d)
		clockMu.Unlock()
	}

	cfg := NodeConfig{
		ID:          "mac",
		Name:        "MacBook Air",
		BaseURL:     srv.URL,
		RDPURL:      srv.URL,
		HasLocalMCP: true,
		SupportsRDP: true,
		Token:       "tok",
	}
	m := &NodeManager{
		nodes:           []NodeConfig{cfg},
		httpCli:         &http.Client{Timeout: 60 * time.Millisecond},
		mcpProbeTimeout: 60 * time.Millisecond,
		rdpProbeTimeout: 60 * time.Millisecond,
		nowFn:           nowFn,
		evictPortFn: func(p int) ([]int, error) {
			t.Fatalf("MCP 探活正常时绝不因 RDP 超时强杀共享 sshd-session (port=%d)", p)
			return nil, nil
		},
	}

	// 即使越过 30s 豁免期并连续 5 次每隔 15s 出现 RDP 超时，只要 MCP 正常就绝不可强杀
	for i := 0; i < 5; i++ {
		advance(15 * time.Second)
		statuses := m.ProbeAll(context.Background())
		if !statuses[0].Online || statuses[0].RDPOnline {
			t.Fatalf("期望 MCP 在线且 RDP 离线，实际 %+v", statuses[0])
		}
	}

	// 即便直接调用 tryEvictStalePorts(cfg, false, true) 也必须被硬拦截
	if pids := m.tryEvictStalePorts(cfg, false, true); len(pids) != 0 {
		t.Fatalf("启用 MCP 的共享隧道绝不可仅因 RDP 强杀端口: %v", pids)
	}
}
