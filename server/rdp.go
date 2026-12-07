package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// rdpPreset 定义远程桌面画质档位：同时覆盖 H.264 硬件视频流与 JPEG 脏瓦片降级模式
type rdpPreset struct {
	Name        string
	MaxW        int
	H264Fps     int
	H264Bitrate int           // kbps
	BaseQ       int           // JPEG 首帧/常规质量
	MotionQ     int           // JPEG 连续动态画面质量
	SharpQ      int           // JPEG 静止锐化帧质量
	MinInterval time.Duration // JPEG 帧间隔下限
}

var rdpPresets = map[string]rdpPreset{
	"eco":      {Name: "eco", MaxW: 960, H264Fps: 24, H264Bitrate: 480, BaseQ: 50, MotionQ: 44, SharpQ: 72, MinInterval: 65 * time.Millisecond},
	"balanced": {Name: "balanced", MaxW: 1280, H264Fps: 30, H264Bitrate: 1100, BaseQ: 60, MotionQ: 52, SharpQ: 80, MinInterval: 42 * time.Millisecond},
	"hd":       {Name: "hd", MaxW: 1600, H264Fps: 45, H264Bitrate: 2200, BaseQ: 72, MotionQ: 64, SharpQ: 86, MinInterval: 48 * time.Millisecond},
}

func resolveRdpPreset(name string) rdpPreset {
	if p, ok := rdpPresets[strings.ToLower(strings.TrimSpace(name))]; ok {
		return p
	}
	return rdpPresets["balanced"]
}

// RDPProxy 负责代理远程桌面 H.264/JPEG 画面、WASAPI 音频、隐私黑屏、剪贴板、文件传输与 P2P 信令
type RDPProxy struct {
	nodes  *NodeManager
	client *http.Client
}

// NewRDPProxy 创建远程桌面代理（复用长连接并禁用冗余 gzip 压缩；严格限制建连与响应头超时防止 SSH 隧道半开挂死）
func NewRDPProxy(nodes *NodeManager) *RDPProxy {
	tr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   4 * time.Second,
			KeepAlive: 15 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: 8 * time.Second,
		MaxIdleConns:          24,
		MaxIdleConnsPerHost:   12,
		IdleConnTimeout:       60 * time.Second,
		DisableCompression:    true,
	}
	return &RDPProxy{
		nodes:  nodes,
		client: &http.Client{Transport: tr},
	}
}

func randomHexID(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (p *RDPProxy) fetchNodeInfo(ctx context.Context, cfg NodeConfig) (map[string]any, int, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, cfg.RDPURL+"/rdp/info", nil)
	if err != nil {
		return nil, http.StatusInternalServerError, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("%s 远程桌面代理未连接（请确认本机 RDP 守护进程与隧道已启动）", cfg.Name)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, http.StatusBadGateway, err
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, http.StatusBadGateway, fmt.Errorf("节点返回数据异常 (HTTP %d)", resp.StatusCode)
	}
	return obj, resp.StatusCode, nil
}

// HandleInfo 返回指定节点的显示器清单、编码能力与权限状态
func (p *RDPProxy) HandleInfo(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node"))
	cfg, ok := p.nodes.FindNode(nodeID)
	if !ok || !cfg.SupportsRDP || cfg.RDPURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该设备暂不支持远程桌面"})
		return
	}
	if cfg.Token == "" {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "目标设备未配置访问令牌"})
		return
	}
	info, status, err := p.fetchNodeInfo(r.Context(), cfg)
	if err != nil {
		writeJSON(w, status, map[string]any{"error": err.Error()})
		return
	}
	info["nodeId"] = cfg.ID
	info["nodeName"] = cfg.Name
	writeJSON(w, status, info)
}

// HandleClipboard 代理读取或写入目标电脑的系统剪贴板文本
func (p *RDPProxy) HandleClipboard(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node"))
	cfg, ok := p.nodes.FindNode(nodeID)
	if !ok || !cfg.SupportsRDP || cfg.RDPURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该设备暂不支持远程桌面剪贴板"})
		return
	}
	if cfg.Token == "" {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "目标设备未配置访问令牌"})
		return
	}

	reqCtx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()

	var bodyReader io.Reader
	if r.Method == http.MethodPost {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 512*1024))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取剪贴板请求失败"})
			return
		}
		bodyReader = bytes.NewReader(raw)
	}

	upReq, err := http.NewRequestWithContext(reqCtx, r.Method, cfg.RDPURL+"/rdp/clipboard", bodyReader)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	upReq.Header.Set("Authorization", "Bearer "+cfg.Token)
	if r.Method == http.MethodPost {
		upReq.Header.Set("Content-Type", "application/json")
	}

	resp, err := p.client.Do(upReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "目标电脑剪贴板通道不可达"})
		return
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}

// HandleP2POffer 代理 WebRTC P2P SDP Offer 到目标电脑的打洞伴生进程，返回含 ICE 候选地址的 SDP Answer
func (p *RDPProxy) HandleP2POffer(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node"))
	cfg, ok := p.nodes.FindNode(nodeID)
	if !ok || !cfg.SupportsRDP || cfg.RDPURL == "" || cfg.Token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该设备暂不支持 P2P 信令"})
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 512*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取 Offer 失败"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	upReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, cfg.RDPURL+"/rdp/p2p/offer", bytes.NewReader(raw))
	upReq.Header.Set("Authorization", "Bearer "+cfg.Token)
	upReq.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(upReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "节点 P2P 伴生进程未运行"})
		return
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(data)
}

func (p *RDPProxy) setNodePrivacy(ctx context.Context, cfg NodeConfig, enabled bool) (bool, string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	payload, _ := json.Marshal(map[string]any{"enabled": enabled})
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.RDPURL+"/rdp/privacy", bytes.NewReader(payload))
	if err != nil {
		return false, "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	var obj map[string]any
	_ = json.Unmarshal(body, &obj)
	active, _ := obj["privacyActive"].(bool)
	msg, _ := obj["message"].(string)
	if resp.StatusCode != http.StatusOK && msg == "" {
		msg = fmt.Sprintf("设置隐私黑屏失败 (HTTP %d)", resp.StatusCode)
	}
	return active, msg, nil
}

func (p *RDPProxy) sendNodeInput(ctx context.Context, cfg NodeConfig, payload []byte) (int, string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, cfg.RDPURL+"/rdp/input", bytes.NewReader(payload))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	return resp.StatusCode, string(body), nil
}

// readLengthPrefixedPacket 从节点流式 HTTP 响应中读取 4 字节大端长度 + 完整负载
func readLengthPrefixedPacket(r io.Reader, maxLen uint32) ([]byte, error) {
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	if n == 0 || n > maxLen {
		return nil, fmt.Errorf("无效数据包长度: %d", n)
	}
	pkt := make([]byte, n)
	if _, err := io.ReadFull(r, pkt); err != nil {
		return nil, err
	}
	return pkt, nil
}

type prefetchedFrame struct {
	gen  uint64
	body []byte
}

// HandleWebSocket 升级并驱动单会话远程桌面（优先 H.264 硬件流 + 自动降级 JPEG 脏瓦片 + WASAPI 音频 + 隐私黑屏自动恢复）
func (p *RDPProxy) HandleWebSocket(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "需要 WebSocket 升级请求", http.StatusUpgradeRequired)
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "缺少 Sec-WebSocket-Key", http.StatusBadRequest)
		return
	}
	nodeID := strings.TrimSpace(r.URL.Query().Get("node"))
	cfg, ok := p.nodes.FindNode(nodeID)
	if !ok || !cfg.SupportsRDP || cfg.RDPURL == "" {
		http.Error(w, "该设备暂不支持远程桌面", http.StatusBadRequest)
		return
	}
	if cfg.Token == "" {
		http.Error(w, "目标设备未配置访问令牌", http.StatusBadGateway)
		return
	}

	initPreset := resolveRdpPreset(r.URL.Query().Get("preset"))
	initDisplay, _ := strconv.Atoi(r.URL.Query().Get("display"))
	if initDisplay < 0 {
		initDisplay = 0
	}
	wantCodec := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("codec")))

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "服务器不支持连接劫持", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		log.Printf("RDP WebSocket Hijack 失败: %v", err)
		return
	}
	defer conn.Close()

	h := sha1.New()
	_, _ = h.Write([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(h.Sum(nil))
	respHdr := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := rw.WriteString(respHdr); err != nil {
		return
	}
	if err := rw.Flush(); err != nil {
		return
	}

	wc := &wsConn{conn: conn, br: rw.Reader}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sendJSON := func(msg map[string]any) error {
		b, _ := json.Marshal(msg)
		return wc.writeFrame(0x1, b)
	}

	// 1. 首包先下发节点显示器、编码能力与权限状态
	info, status, ierr := p.fetchNodeInfo(ctx, cfg)
	if ierr != nil || status != http.StatusOK {
		errMsg := "远程桌面代理未响应"
		if ierr != nil {
			errMsg = ierr.Error()
		}
		_ = sendJSON(map[string]any{
			"type":    "rdp.error",
			"code":    "offline",
			"message": errMsg,
		})
		return
	}

	nodeSupportsH264 := false
	if caps, ok := info["capabilities"].(map[string]any); ok {
		if h264, ok2 := caps["h264"].(bool); ok2 && h264 {
			nodeSupportsH264 = true
		}
	}
	activeCodec := "jpeg"
	if wantCodec == "h264" && nodeSupportsH264 {
		activeCodec = "h264"
	}

	infoMsg := map[string]any{
		"type":        "rdp.info",
		"nodeId":      cfg.ID,
		"nodeName":    cfg.Name,
		"preset":      initPreset.Name,
		"display":     initDisplay,
		"activeCodec": activeCodec,
	}
	for k, v := range info {
		infoMsg[k] = v
	}
	if err := sendJSON(infoMsg); err != nil {
		return
	}

	if perms, ok := info["permissions"].(map[string]any); ok {
		if sr, ok2 := perms["screenRecording"].(bool); ok2 && !sr {
			hint, _ := perms["hint"].(string)
			if hint == "" {
				hint = fmt.Sprintf("%s 尚未授予屏幕录制权限，无法采集画面。", cfg.Name)
			}
			_ = sendJSON(map[string]any{
				"type":    "rdp.error",
				"code":    "permission_denied",
				"message": hint,
			})
			return
		}
	}

	// 运行时流状态（受互斥锁保护）
	var stateMu sync.Mutex
	curPreset := initPreset
	curDisplay := initDisplay
	curCodec := activeCodec
	paused := false
	needKeyframe := true
	privacyEnabledByMe := false
	var cfgGen uint64
	var curStreamCancel context.CancelFunc
	var audioCancel context.CancelFunc

	// 断开 WebSocket 时自动解除本会话开启的隐私黑屏、停掉音频流并释放可能未松开的键鼠按键
	defer func() {
		stateMu.Lock()
		ac := audioCancel
		audioCancel = nil
		shouldRestorePrivacy := privacyEnabledByMe
		stateMu.Unlock()
		if ac != nil {
			ac()
		}
		bgCtx, bgCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _, _ = p.sendNodeInput(bgCtx, cfg, []byte(`{"type":"mouse","action":"release_all"}`))
		if shouldRestorePrivacy {
			_, _, _ = p.setNodePrivacy(bgCtx, cfg, false)
		}
		bgCancel()
	}()

	ackCh := make(chan struct{}, 2)
	videoWakeCh := make(chan struct{}, 1)
	notifyVideo := func() {
		select {
		case videoWakeCh <- struct{}{}:
		default:
		}
	}

	// 启动/停止 WASAPI 系统音频回环流
	setAudioEnabled := func(enable bool) {
		stateMu.Lock()
		if audioCancel != nil {
			audioCancel()
			audioCancel = nil
		}
		if !enable {
			stateMu.Unlock()
			_ = sendJSON(map[string]any{"type": "rdp.audio_state", "enabled": false})
			return
		}
		aCtx, aCancel := context.WithCancel(ctx)
		audioCancel = aCancel
		stateMu.Unlock()

		go func() {
			defer aCancel()
			req, _ := http.NewRequestWithContext(aCtx, http.MethodGet, cfg.RDPURL+"/rdp/audio", nil)
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			resp, aerr := p.client.Do(req)
			if aerr != nil {
				if aCtx.Err() == nil {
					_ = sendJSON(map[string]any{"type": "rdp.toast", "level": "warn", "message": "无法连接目标电脑音频通道"})
					_ = sendJSON(map[string]any{"type": "rdp.audio_state", "enabled": false})
				}
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				msg := "目标电脑不支持或未就绪音频回传"
				var errObj map[string]any
				if json.Unmarshal(body, &errObj) == nil {
					if m, _ := errObj["message"].(string); m != "" {
						msg = m
					}
				}
				_ = sendJSON(map[string]any{"type": "rdp.toast", "level": "warn", "message": msg})
				_ = sendJSON(map[string]any{"type": "rdp.audio_state", "enabled": false})
				return
			}
			_ = sendJSON(map[string]any{"type": "rdp.audio_state", "enabled": true})
			for {
				pkt, rerr := readLengthPrefixedPacket(resp.Body, 256*1024)
				if rerr != nil {
					break
				}
				if werr := wc.writeFrame(0x2, pkt); werr != nil {
					return
				}
			}
			if ctx.Err() == nil && aCtx.Err() == nil {
				_ = sendJSON(map[string]any{"type": "rdp.audio_state", "enabled": false})
			}
		}()
	}

	// 单通道严格保序键鼠队列（连续同屏 mouse_move 自动尾部合并，绝不与 down/up/key 乱序竞态）
	type orderedInput struct {
		payload []byte
		isMove  bool
		display int
		buttons int
	}
	var inputMu sync.Mutex
	var inputBuf []orderedInput
	inputWake := make(chan struct{}, 1)
	enqueueInput := func(item orderedInput) {
		inputMu.Lock()
		if item.isMove && len(inputBuf) > 0 {
			last := &inputBuf[len(inputBuf)-1]
			if last.isMove && last.display == item.display && last.buttons == item.buttons {
				last.payload = item.payload
				inputMu.Unlock()
				return
			}
		}
		if len(inputBuf) < 128 {
			inputBuf = append(inputBuf, item)
		}
		inputMu.Unlock()
		select {
		case inputWake <- struct{}{}:
		default:
		}
	}

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-inputWake:
				for {
					inputMu.Lock()
					if len(inputBuf) == 0 {
						inputMu.Unlock()
						break
					}
					item := inputBuf[0]
					inputBuf = inputBuf[1:]
					inputMu.Unlock()

					st, body, serr := p.sendNodeInput(ctx, cfg, item.payload)
					if serr == nil && st == http.StatusForbidden {
						var errObj map[string]any
						if json.Unmarshal([]byte(body), &errObj) == nil {
							if msg, _ := errObj["message"].(string); msg != "" {
								_ = sendJSON(map[string]any{"type": "rdp.toast", "level": "warn", "message": msg})
							}
						}
					}
				}
			}
		}
	}()

	// 客户端消息读循环
	go func() {
		defer cancel()
		for {
			op, data, rerr := wc.readFrame()
			if rerr != nil {
				return
			}
			switch op {
			case 0x8: // Close
				_ = wc.writeFrame(0x8, nil)
				return
			case 0x9: // Ping
				if err := wc.writeFrame(0xA, data); err != nil {
					return
				}
			case 0xA: // Pong
				continue
			case 0x1: // Text JSON
				var head struct {
					Type            string `json:"type"`
					Action          string `json:"action"`
					Preset          string `json:"preset"`
					Codec           string `json:"codec"`
					Display         *int   `json:"display"`
					Buttons         int    `json:"buttons"`
					Paused          *bool  `json:"paused"`
					Enabled         *bool  `json:"enabled"`
					RequestKeyframe bool   `json:"requestKeyframe"`
				}
				if json.Unmarshal(data, &head) != nil {
					continue
				}
				switch head.Type {
				case "ping":
					_ = wc.writeFrame(0x1, []byte(`{"type":"pong"}`))
				case "ack":
					select {
					case ackCh <- struct{}{}:
					default:
					}
				case "audio":
					if head.Enabled != nil {
						setAudioEnabled(*head.Enabled)
					}
				case "privacy":
					if head.Enabled != nil {
						want := *head.Enabled
						go func(enable bool) {
							active, msg, perr := p.setNodePrivacy(ctx, cfg, enable)
							if perr != nil {
								_ = sendJSON(map[string]any{"type": "rdp.toast", "level": "error", "message": "切换隐私黑屏失败: " + perr.Error()})
								return
							}
							stateMu.Lock()
							privacyEnabledByMe = active
							stateMu.Unlock()
							_ = sendJSON(map[string]any{"type": "rdp.privacy_state", "enabled": active})
							if msg != "" {
								_ = sendJSON(map[string]any{"type": "rdp.toast", "level": "warn", "message": msg})
							}
						}(want)
					}
				case "config":
					stateMu.Lock()
					if head.Preset != "" {
						curPreset = resolveRdpPreset(head.Preset)
						needKeyframe = true
					}
					if head.Codec != "" {
						c := strings.ToLower(strings.TrimSpace(head.Codec))
						if c == "h264" && nodeSupportsH264 {
							curCodec = "h264"
						} else if c == "jpeg" {
							curCodec = "jpeg"
						}
						needKeyframe = true
					}
					if head.Display != nil && *head.Display >= 0 {
						curDisplay = *head.Display
						needKeyframe = true
					}
					if head.Paused != nil {
						paused = *head.Paused
						if !paused {
							needKeyframe = true
						}
					}
					if head.RequestKeyframe {
						needKeyframe = true
					}
					cfgGen++
					cancelFn := curStreamCancel
					stateMu.Unlock()
					notifyVideo()
					if cancelFn != nil {
						cancelFn()
					}
				case "mouse":
					cp := append([]byte(nil), data...)
					dispVal := 0
					if head.Display != nil {
						dispVal = *head.Display
					}
					enqueueInput(orderedInput{
						payload: cp,
						isMove:  head.Action == "move",
						display: dispVal,
						buttons: head.Buttons,
					})
				case "key", "text", "combo", "system":
					cp := append([]byte(nil), data...)
					enqueueInput(orderedInput{payload: cp})
				}
			}
		}
	}()

	// 主视频调度循环：根据 curCodec 自动运行 H.264 硬件流或 JPEG 脏瓦片流水线
	pingTicker := time.NewTicker(25 * time.Second)
	defer pingTicker.Stop()
	zeroFrameRetries := 0

	for {
		if ctx.Err() != nil {
			return
		}
		stateMu.Lock()
		isPaused := paused
		codec := curCodec
		preset := curPreset
		disp := curDisplay
		loopGen := cfgGen
		stateMu.Unlock()

		if isPaused {
			select {
			case <-ctx.Done():
				return
			case <-videoWakeCh:
				continue
			case <-pingTicker.C:
				if err := wc.writeFrame(0x9, []byte("hb")); err != nil {
					return
				}
				continue
			}
		}

		// ===== 模式 A：H.264 硬件流（DXGI + h264_amf/nvenc/qsv/x264 -> WebCodecs 30~45fps）=====
		if codec == "h264" {
			streamCtx, streamCancel := context.WithCancel(ctx)
			stateMu.Lock()
			if cfgGen != loopGen {
				stateMu.Unlock()
				streamCancel()
				zeroFrameRetries = 0
				continue
			}
			curStreamCancel = streamCancel
			stateMu.Unlock()

			u := fmt.Sprintf("%s/rdp/stream?display=%d&maxW=%d&fps=%d&bitrate=%d",
				cfg.RDPURL, disp, preset.MaxW, preset.H264Fps, preset.H264Bitrate)
			req, _ := http.NewRequestWithContext(streamCtx, http.MethodGet, u, nil)
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			resp, serr := p.client.Do(req)

			if serr != nil || resp.StatusCode != http.StatusOK {
				errDetail := ""
				if resp != nil {
					body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
					resp.Body.Close()
					var errObj map[string]any
					if json.Unmarshal(body, &errObj) == nil {
						if m, _ := errObj["message"].(string); strings.TrimSpace(m) != "" {
							errDetail = strings.TrimSpace(m)
						}
					}
					if errDetail == "" {
						errDetail = fmt.Sprintf("HTTP %d", resp.StatusCode)
					}
				} else if serr != nil {
					errDetail = serr.Error()
				}
				streamCancel()
				stateMu.Lock()
				curStreamCancel = nil
				changed := (cfgGen != loopGen)
				stateMu.Unlock()
				if ctx.Err() != nil {
					return
				}
				if changed {
					zeroFrameRetries = 0
					continue
				}
				// H.264 流启动失败时诚实告知原因并切换到 JPEG 脏瓦片模式
				toastMsg := "硬件 H.264 流暂不可用，已切换为 JPEG 脏瓦片模式"
				if errDetail != "" {
					if len(errDetail) > 120 {
						errDetail = errDetail[:120] + "..."
					}
					toastMsg = fmt.Sprintf("硬件 H.264 流不可用（%s），已切换为 JPEG 脏瓦片模式", errDetail)
				}
				_ = sendJSON(map[string]any{"type": "rdp.toast", "level": "warn", "message": toastMsg})
				_ = sendJSON(map[string]any{"type": "rdp.codec", "codec": "jpeg"})
				stateMu.Lock()
				curCodec = "jpeg"
				needKeyframe = true
				stateMu.Unlock()
				zeroFrameRetries = 0
				continue
			}

			// 异步写入队列 + 弱网拥塞智能丢 P 帧保低延迟
			sendCh := make(chan []byte, 4)
			sendDone := make(chan struct{})
			go func() {
				defer close(sendDone)
				for pkt := range sendCh {
					if err := wc.writeFrame(0x2, pkt); err != nil {
						streamCancel()
						cancel()
						return
					}
				}
			}()

			// 首帧看门狗：若 HTTP 200 后 6 秒内仍未收到任何有效关键帧，立即中止本次拉流，绝不把前端永久卡在连接中
			firstFrameCh := make(chan struct{})
			var firstFrameOnce sync.Once
			var firstFrameTimedOut atomic.Bool
			go func() {
				t := time.NewTimer(6 * time.Second)
				defer t.Stop()
				select {
				case <-firstFrameCh:
				case <-streamCtx.Done():
				case <-t.C:
					firstFrameTimedOut.Store(true)
					streamCancel()
				}
			}()

			waitingKey := true
			sentFrames := 0
			for {
				pkt, rerr := readLengthPrefixedPacket(resp.Body, 4*1024*1024)
				if rerr != nil {
					break
				}
				if len(pkt) < 16 || pkt[0] != 0x4D || pkt[1] != 0x56 {
					continue
				}
				isKey := (pkt[2] & 1) != 0
				if waitingKey {
					if !isKey {
						continue
					}
					waitingKey = false
				}
				delivered := false
				select {
				case sendCh <- pkt:
					delivered = true
				default:
					// 通道满说明客户端公网暂时拥塞：丢弃旧 P 帧等待下个 IDR 关键帧，绝不堆积高延迟
					if isKey {
						select {
						case <-sendCh:
						default:
						}
						sendCh <- pkt
						delivered = true
					} else {
						waitingKey = true
					}
				}
				if delivered {
					sentFrames++
					firstFrameOnce.Do(func() { close(firstFrameCh) })
				}
			}

			resp.Body.Close()
			close(sendCh)
			<-sendDone
			streamCancel()
			stateMu.Lock()
			curStreamCancel = nil
			changed := (cfgGen != loopGen)
			stateMu.Unlock()
			if ctx.Err() != nil {
				return
			}
			if changed {
				zeroFrameRetries = 0
				continue
			}
			if sentFrames == 0 {
				zeroFrameRetries++
				if firstFrameTimedOut.Load() || zeroFrameRetries >= 2 {
					toastMsg := "硬件 H.264 流连续空帧退出（可能处于锁屏/UAC/DXGI 重置），已切换为 JPEG 脏瓦片模式"
					if firstFrameTimedOut.Load() {
						toastMsg = "硬件 H.264 流首帧超时（6 秒未出帧），已切换为 JPEG 脏瓦片模式"
					}
					_ = sendJSON(map[string]any{"type": "rdp.toast", "level": "warn", "message": toastMsg})
					_ = sendJSON(map[string]any{"type": "rdp.codec", "codec": "jpeg"})
					stateMu.Lock()
					curCodec = "jpeg"
					needKeyframe = true
					stateMu.Unlock()
					zeroFrameRetries = 0
					continue
				}
				time.Sleep(400 * time.Millisecond)
				continue
			}
			zeroFrameRetries = 0
			time.Sleep(250 * time.Millisecond)
			continue
		}

		// ===== 模式 B：JPEG 8×6 脏瓦片流水线 + 动态渐进清晰（全平台兜底与 macOS 主力）=====
		p.runJpegLoop(ctx, wc, cfg, &stateMu, &curPreset, &curDisplay, &curCodec, &paused, &needKeyframe, &cfgGen, &curStreamCancel, ackCh, videoWakeCh, sendJSON)
	}
}

func (p *RDPProxy) runJpegLoop(
	ctx context.Context,
	wc *wsConn,
	cfg NodeConfig,
	stateMu *sync.Mutex,
	curPreset *rdpPreset,
	curDisplay *int,
	curCodec *string,
	paused *bool,
	needKeyframe *bool,
	cfgGen *uint64,
	curStreamCancel *context.CancelFunc,
	ackCh <-chan struct{},
	wakeCh <-chan struct{},
	sendJSON func(map[string]any) error,
) {
	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()

	readyFrameCh := make(chan prefetchedFrame, 1)

	go func() {
		defer close(readyFrameCh)
		sid := randomHexID(8)
		consecutiveMotion := 0
		needsSharpRefine := false
		badStatusCount := 0

		for {
			if subCtx.Err() != nil {
				return
			}
			stateMu.Lock()
			if *paused || *curCodec != "jpeg" {
				stateMu.Unlock()
				return
			}
			preset := *curPreset
			disp := *curDisplay
			kf := *needKeyframe
			*needKeyframe = false
			loopGen := *cfgGen
			stateMu.Unlock()

			q := preset.BaseQ
			waitMs := 1200
			if !kf && consecutiveMotion >= 2 {
				q = preset.MotionQ
				waitMs = 360
			} else if kf && needsSharpRefine && consecutiveMotion == 0 {
				q = preset.SharpQ
				needsSharpRefine = false
			}
			kfFlag := "0"
			if kf {
				kfFlag = "1"
			}
			u := fmt.Sprintf("%s/rdp/frame?display=%d&maxW=%d&q=%d&keyframe=%s&sid=%s&waitMs=%d",
				cfg.RDPURL, disp, preset.MaxW, q, kfFlag, sid, waitMs)

			fetchCtx, fetchCancel := context.WithTimeout(subCtx, 10*time.Second)
			stateMu.Lock()
			*curStreamCancel = fetchCancel
			stateMu.Unlock()
			clearFetch := func() {
				fetchCancel()
				stateMu.Lock()
				*curStreamCancel = nil
				stateMu.Unlock()
			}

			req, _ := http.NewRequestWithContext(fetchCtx, http.MethodGet, u, nil)
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			resp, ferr := p.client.Do(req)
			if ferr != nil {
				clearFetch()
				if subCtx.Err() != nil {
					return
				}
				stateMu.Lock()
				changed := (*cfgGen != loopGen)
				if kf {
					*needKeyframe = true
				}
				stateMu.Unlock()
				if changed {
					consecutiveMotion = 0
					needsSharpRefine = false
					continue
				}
				_ = sendJSON(map[string]any{"type": "rdp.error", "code": "stream_lost", "message": fmt.Sprintf("与 %s 画面通道中断: %v", cfg.Name, ferr)})
				subCancel()
				return
			}

			if resp.StatusCode == http.StatusNoContent {
				resp.Body.Close()
				clearFetch()
				badStatusCount = 0
				if consecutiveMotion >= 2 && needsSharpRefine {
					consecutiveMotion = 0
					stateMu.Lock()
					*needKeyframe = true
					stateMu.Unlock()
				} else {
					consecutiveMotion = 0
				}
				continue
			}

			body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()
			clearFetch()
			if rerr != nil {
				if subCtx.Err() != nil {
					return
				}
				if kf {
					stateMu.Lock()
					*needKeyframe = true
					stateMu.Unlock()
				}
				continue
			}
			if resp.StatusCode == http.StatusForbidden {
				msg := "目标设备缺少屏幕录制权限"
				var errObj map[string]any
				if json.Unmarshal(body, &errObj) == nil {
					if m, _ := errObj["message"].(string); m != "" {
						msg = m
					}
				}
				_ = sendJSON(map[string]any{"type": "rdp.error", "code": "permission_denied", "message": msg})
				subCancel()
				return
			}
			if resp.StatusCode != http.StatusOK || len(body) < 16 {
				badStatusCount++
				if badStatusCount >= 5 {
					_ = sendJSON(map[string]any{
						"type":    "rdp.error",
						"code":    "stream_lost",
						"message": fmt.Sprintf("%s 画面采集持续返回异常 (HTTP %d)", cfg.Name, resp.StatusCode),
					})
					subCancel()
					return
				}
				select {
				case <-subCtx.Done():
					return
				case <-time.After(400 * time.Millisecond):
				}
				continue
			}
			badStatusCount = 0

			if q == preset.MotionQ {
				needsSharpRefine = true
			}
			if !kf || q != preset.SharpQ {
				consecutiveMotion++
			}
			select {
			case readyFrameCh <- prefetchedFrame{gen: loopGen, body: body}:
			case <-subCtx.Done():
				return
			}
		}
	}()

	pingTicker := time.NewTicker(25 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-subCtx.Done():
			return
		case <-pingTicker.C:
			if err := wc.writeFrame(0x9, []byte("hb")); err != nil {
				return
			}
		case <-wakeCh:
			stateMu.Lock()
			exitJpeg := *paused || *curCodec != "jpeg"
			stateMu.Unlock()
			if exitJpeg {
				return
			}
		case frame, ok := <-readyFrameCh:
			if !ok {
				return
			}
			stateMu.Lock()
			curGen := *cfgGen
			exitJpeg := *paused || *curCodec != "jpeg"
			minInt := curPreset.MinInterval
			stateMu.Unlock()
			if exitJpeg {
				return
			}
			if frame.gen != curGen {
				continue
			}

			sendStart := time.Now()
			if err := wc.writeFrame(0x2, frame.body); err != nil {
				return
			}
			ackTimer := time.NewTimer(1800 * time.Millisecond)
			select {
			case <-subCtx.Done():
				ackTimer.Stop()
				return
			case <-ackCh:
				ackTimer.Stop()
			case <-wakeCh:
				ackTimer.Stop()
				continue
			case <-ackTimer.C:
			}
			if elapsed := time.Since(sendStart); elapsed < minInt {
				sleepTimer := time.NewTimer(minInt - elapsed)
				select {
				case <-subCtx.Done():
					sleepTimer.Stop()
					return
				case <-wakeCh:
					sleepTimer.Stop()
				case <-sleepTimer.C:
				}
			}
		}
	}
}
