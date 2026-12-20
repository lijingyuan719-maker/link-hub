package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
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
