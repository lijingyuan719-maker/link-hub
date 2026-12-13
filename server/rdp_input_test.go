package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 在本机模拟远端回执传播延迟，服务端收包和处理不受返回路径的等待阻塞。
func inputTestLink(t *testing.T, delay time.Duration) (NodeConfig, chan string) {
	t.Helper()
	got := make(chan string, 320)
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/rdp/input" || r.Header.Get("Authorization") != "Bearer test" {
			w.WriteHeader(403)
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		got <- string(b)
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(node.Close)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				n, err := net.Dial("tcp", node.Listener.Addr().String())
				if err != nil {
					return
				}
				defer n.Close()
				go func() { io.Copy(n, c); n.Close() }()
				br := bufio.NewReader(n)
				for {
					b, err := br.Peek(1)
					if err != nil || len(b) == 0 {
						return
					}
					time.Sleep(delay)
					if _, err := io.CopyN(c, br, int64(br.Buffered())); err != nil {
						return
					}
				}
			}()
		}
	}()
	return NodeConfig{RDPURL: "http://" + ln.Addr().String(), Token: "test"}, got
}

func TestInputDelay(t *testing.T) {
	cfg, got := inputTestLink(t, 60*time.Millisecond)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	start := time.Now()
	sent := make(chan error, 1)
	acks := make(chan uint64, 24)
	q := newInputQueue()
	for i := 0; i < 24; i++ {
		payload, _ := json.Marshal(map[string]any{"type": "key", "seq": i})
		if !q.push(orderedInput{payload: payload, seq: uint64(i + 1)}) {
			t.Fatal("队列已满")
		}
	}
	go func() { sent <- q.run(ctx, cfg, func(seq uint64) { acks <- seq }) }()
	for i := 0; i < 24; i++ {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case raw := <-got:
			var v struct{ Seq int }
			if err := json.Unmarshal([]byte(raw), &v); err != nil || v.Seq != i {
				t.Fatalf("输入顺序不正确 %s (期待%d)", raw, i)
			}
		}
	}
	t.Logf("模拟回执延迟 60ms，24 条输入到达耗时 %v", time.Since(start))
	if time.Since(start) > time.Second {
		t.Fatal("输入仍在逐次等待回执")
	}
	for i := uint64(1); i <= 24; i++ {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case err := <-sent:
			t.Fatal(err)
		case n := <-acks:
			if n != i {
				t.Fatalf("回执错序 %d", n)
			}
		}
	}
	cancel()
	if err := <-sent; err != context.Canceled {
		t.Fatal(err)
	}
}

func TestInputEdges(t *testing.T) {
	q := newInputQueue()
	for _, item := range []orderedInput{
		{isMove: true, seq: 1}, {isMove: true, payload: []byte("最新")},
		{isMove: true, buttons: 1}, {isMove: true, buttons: 1, display: 1},
		{isMove: true, buttons: 1, display: 1, mods: [4]bool{true}},
		{seq: 3}, {isMove: true}, {seq: 4},
	} {
		q.push(item)
	}
	if len(q.pending) != 7 || string(q.pending[0].payload) != "最新" || q.pending[0].seq != 1 {
		t.Fatal("只能合并同屏、同按键和修饰键的相邻移动，必须保留采样")
	}
	for len(q.pending) < 128 {
		q.push(orderedInput{})
	}
	if q.push(orderedInput{}) {
		t.Fatal("队列溢出不能伪装发送成功")
	}
}

func TestInputRejected(t *testing.T) {
	cfg, got := inputTestLink(t, 0)
	cfg.Token = "wrong"
	q := newInputQueue()
	q.push(orderedInput{payload: []byte("{}"), seq: 5})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := q.run(ctx, cfg, func(uint64) { t.Error("失败的按键不能确认") })
	if err == nil || err.Error() != "远控节点拒绝了输入（HTTP 403）" || len(got) != 0 {
		t.Fatalf("拒绝输入应报错：%v", err)
	}
}

// 使用实际 WebSocket 入口和假节点，覆盖握手、键鼠回执、热更新占用计数与退出松键。
func TestRdpInputSession(t *testing.T) {
	received := make(chan string, 4)
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rdp/info":
			fmt.Fprint(w, `{"displays":[]}`)
		case "/rdp/frame":
			<-r.Context().Done()
		case "/rdp/input":
			b, _ := io.ReadAll(r.Body)
			received <- string(b)
			fmt.Fprint(w, `{"ok":true}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer node.Close()
	proxy := NewRDPProxy(&NodeManager{nodes: []NodeConfig{{ID: "test", RDPURL: node.URL, SupportsRDP: true, Token: "test"}}})
	defer proxy.client.CloseIdleConnections()
	hub := httptest.NewServer(http.HandlerFunc(proxy.HandleWebSocket))
	defer hub.Close()
	conn, err := net.DialTimeout("tcp", hub.Listener.Addr().String(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprintf(conn, "GET /?node=test HTTP/1.1\r\nHost: localhost\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n")
	ws := &wsConn{conn: conn, br: bufio.NewReader(conn)}
	res, err := http.ReadResponse(ws.br, nil)
	if err != nil || res.StatusCode != 101 {
		t.Fatalf("握手失败 %v", err)
	}
	defer res.Body.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if _, _, err := ws.readFrame(); err != nil || proxy.active.Load() != 1 {
		t.Fatalf("连接未纳入计数 %v", err)
	}
	payload := `{"type":"key","action":"down","code":"KeyA","inputSeq":7}`
	if err := ws.writeFrame(1, []byte(payload)); err != nil {
		t.Fatal(err)
	}
	_, ack, err := ws.readFrame()
	var msg struct {
		Type     string
		InputSeq int
	}
	if err != nil || json.Unmarshal(ack, &msg) != nil || msg.Type != "rdp.inputAck" || msg.InputSeq != 7 {
		t.Fatalf("未收到正确回执 %s %v", ack, err)
	}
	if err := ws.writeFrame(8, nil); err != nil {
		t.Fatal(err)
	}
	for _, expect := range []string{payload, `{"type":"mouse","action":"release_all"}`} {
		select {
		case got := <-received:
			if got != expect {
				t.Fatalf("顺序错误 %s", got)
			}
		case <-ctx.Done():
			t.Fatal("输入或释放没有送达")
		}
	}
	for proxy.active.Load() != 0 {
		select {
		case <-ctx.Done():
			t.Fatal("退出未释放热更新占用")
		case <-time.After(time.Millisecond):
		}
	}
}
