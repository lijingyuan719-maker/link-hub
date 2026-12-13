package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
)

// 只允许两个本地端点互连，不请求公网 STUN，不连接用户桌面。
func loopbackPeer() (*webrtc.PeerConnection, error) {
	var settings webrtc.SettingEngine
	settings.SetIncludeLoopbackCandidate(true)
	settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() && ip.To4() != nil })
	return webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(webrtc.Configuration{})
}

func TestDirectInputOrder(t *testing.T) {
	events := []string{
		`{"type":"key","action":"down","code":"ShiftLeft"}`,
		`{"type":"key","action":"up","code":"ShiftLeft"}`,
		`{"type":"text","text":"中文","inputSeq":9}`,
		`{"type":"key","action":"tap","code":"Enter"}`,
	}
	applied := make(chan string, len(events))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rdp/input" {
			body, _ := io.ReadAll(r.Body)
			if string(body) == events[0] || string(body) == events[2] {
				time.Sleep(80 * time.Millisecond)
			}
			applied <- string(body)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	mux := p2pHandler("test", srv.URL, srv.Client(), loopbackPeer)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	pc, err := loopbackPeer()
	must(err)
	defer pc.Close()
	dc, err := pc.CreateDataChannel("rdp", nil)
	must(err)
	opened := make(chan struct{})
	replies := make(chan string, 4)
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if m.IsString {
			replies <- string(m.Data)
		}
	})
	dc.OnOpen(func() { close(opened) })
	offer, err := pc.CreateOffer(nil)
	must(err)
	gather := webrtc.GatheringCompletePromise(pc)
	must(pc.SetLocalDescription(offer))
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	select {
	case <-gather:
	case <-ctx.Done():
		t.Fatal("本机直连候选地址收集超时")
	}
	body, err := json.Marshal(map[string]string{"type": "offer", "sdp": pc.LocalDescription().SDP, "codec": "jpeg"})
	must(err)
	req := httptest.NewRequest("POST", "/p2p/offer", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer test")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("本机直连协商失败：%d", rec.Code)
	}
	var answer webrtc.SessionDescription
	must(json.Unmarshal(rec.Body.Bytes(), &answer))
	must(pc.SetRemoteDescription(answer))
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal("本机直连未就绪")
	}
	for _, event := range events {
		must(dc.SendText(event))
	}
	for _, expected := range events {
		select {
		case got := <-applied:
			if got != expected {
				t.Fatalf("直连输入顺序错误，应为 %s，实际为 %s", expected, got)
			}
		case <-ctx.Done():
			t.Fatal("未收到全部输入")
		}
	}
	select {
	case msg := <-replies:
		if msg != `{"type":"rdp.inputAck","inputSeq":9}` {
			t.Fatalf("输入回执异常：%s", msg)
		}
	case <-ctx.Done():
		t.Fatal("未收到直连输入回执")
	}
}

func TestForwardInputError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer srv.Close()
	if err := forwardInput(t.Context(), srv.Client(), srv.URL, "test", nil); err == nil {
		t.Fatal("权限拒绝应返回错误")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := forwardInput(ctx, srv.Client(), srv.URL, "test", nil); err == nil {
		t.Fatal("会话结束后不得报告输入成功")
	}
}

func TestVideoBackpressure(t *testing.T) {
	if videoBudget(1400) >= 128<<10 || videoBudget(3200) <= videoBudget(1400) {
		t.Fatal("直连视频预算未随档位调整")
	}
	n := 0
	if !waitVideoRoom(t.Context(), func() uint64 {
		n++
		if n == 1 {
			return 90000
		}
		return 0
	}, 50000) || n < 2 {
		t.Fatal("短暂拥塞应先等队列排空")
	}
	if waitVideoRoom(t.Context(), func() uint64 { return 90000 }, 50000) {
		t.Fatal("不能继续向拥塞队列写入")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if waitVideoRoom(ctx, func() uint64 { return 0 }, 50000) {
		t.Fatal("切流后不能继续获取旧画面")
	}
}
