package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// rdpPreset 定义远程桌面画质、动态压缩与渐进清晰档位（针对 6Mbps 左右公网带宽优化）
type rdpPreset struct {
	Name        string
	MaxW        int
	BaseQ       int           // 首帧/常规质量
	MotionQ     int           // 连续高帧率动态画面质量（压缩提速）
	SharpQ      int           // 静止后自动补发的高清锐化帧质量
	MinInterval time.Duration // 帧间隔下限
}

var rdpPresets = map[string]rdpPreset{
	"eco":      {Name: "eco", MaxW: 960, BaseQ: 50, MotionQ: 44, SharpQ: 72, MinInterval: 65 * time.Millisecond},
	"balanced": {Name: "balanced", MaxW: 1280, BaseQ: 60, MotionQ: 52, SharpQ: 80, MinInterval: 42 * time.Millisecond},
	"hd":       {Name: "hd", MaxW: 1600, BaseQ: 72, MotionQ: 64, SharpQ: 86, MinInterval: 48 * time.Millisecond},
}

func resolveRdpPreset(name string) rdpPreset {
	if p, ok := rdpPresets[strings.ToLower(strings.TrimSpace(name))]; ok {
		return p
	}
	return rdpPresets["balanced"]
}

// RDPProxy 负责通过节点独立 SSH 反向隧道代理远程桌面帧流、键鼠控制与双向剪贴板
type RDPProxy struct {
	nodes  *NodeManager
	client *http.Client
}

// NewRDPProxy 创建远程桌面代理（复用长连接并禁用冗余 gzip 压缩）
func NewRDPProxy(nodes *NodeManager) *RDPProxy {
	tr := &http.Transport{
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     90 * time.Second,
		DisableCompression:  true,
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

// HandleInfo 返回指定节点的显示器清单与远程桌面权限状态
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

type prefetchedFrame struct {
	gen  uint64
	body []byte
}

// HandleWebSocket 升级并驱动单会话远程桌面二进制流与键鼠控制通道（含单帧流水线预取 + 动态压缩 + 渐进清晰）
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

	// 1. 首包先下发节点显示器与权限状态，权限不足时明确告知前端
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

	infoMsg := map[string]any{
		"type":     "rdp.info",
		"nodeId":   cfg.ID,
		"nodeName": cfg.Name,
		"preset":   initPreset.Name,
		"display":  initDisplay,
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
	paused := false
	needKeyframe := true
	var cfgGen uint64
	var curFetchCancel context.CancelFunc

	ackCh := make(chan struct{}, 2)
	prodWakeCh := make(chan struct{}, 1)
	sendWakeCh := make(chan struct{}, 1)
	readyFrameCh := make(chan prefetchedFrame, 1) // 深度 1 预取队列：客户端收发/解码同时后台采下一帧

	notifyCfg := func() {
		select {
		case prodWakeCh <- struct{}{}:
		default:
		}
		select {
		case sendWakeCh <- struct{}{}:
		default:
		}
	}

	// 独立鼠标移动合并通道 + 有序键鼠输入队列
	inputQueue := make(chan []byte, 64)
	var moveMu sync.Mutex
	var pendingMove []byte
	moveWake := make(chan struct{}, 1)

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case payload := <-inputQueue:
				st, body, serr := p.sendNodeInput(ctx, cfg, payload)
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
	}()

	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-moveWake:
				for {
					moveMu.Lock()
					payload := pendingMove
					pendingMove = nil
					moveMu.Unlock()
					if payload == nil {
						break
					}
					_, _, _ = p.sendNodeInput(ctx, cfg, payload)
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
					Display         *int   `json:"display"`
					Paused          *bool  `json:"paused"`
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
				case "config":
					stateMu.Lock()
					if head.Preset != "" {
						curPreset = resolveRdpPreset(head.Preset)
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
					cancelFn := curFetchCancel
					stateMu.Unlock()
					notifyCfg()
					if cancelFn != nil {
						cancelFn()
					}
				case "mouse":
					cp := append([]byte(nil), data...)
					if head.Action == "move" {
						moveMu.Lock()
						pendingMove = cp
						moveMu.Unlock()
						select {
						case moveWake <- struct{}{}:
						default:
						}
					} else {
						select {
						case inputQueue <- cp:
						default:
						}
					}
				case "key", "text", "combo", "system":
					cp := append([]byte(nil), data...)
					select {
					case inputQueue <- cp:
					default:
					}
				}
			}
		}
	}()

	// 生产者协程：向目标节点拉取差分帧并支持「动态压缩 + 静止后渐进清晰」
	go func() {
		defer close(readyFrameCh)
		sid := randomHexID(8)
		consecutiveMotion := 0
		needsSharpRefine := false

		for {
			if ctx.Err() != nil {
				return
			}
			stateMu.Lock()
			isPaused := paused
			preset := curPreset
			disp := curDisplay
			kf := needKeyframe
			needKeyframe = false
			loopGen := cfgGen
			stateMu.Unlock()

			if isPaused {
				select {
				case <-ctx.Done():
					return
				case <-prodWakeCh:
					continue
				}
			}

			// 连续运动时略降质量提高帧率，停稳后自动补发一张高清锐化帧
			q := preset.BaseQ
			waitMs := 1200
			if !kf && consecutiveMotion >= 2 {
				q = preset.MotionQ
				waitMs = 360 // 缩短静止检测窗口，停下来后 360ms 立即补高清帧
			} else if kf && needsSharpRefine && consecutiveMotion == 0 {
				q = preset.SharpQ
				needsSharpRefine = false
			}

			kfFlag := "0"
			if kf {
				kfFlag = "1"
			}
			url := fmt.Sprintf("%s/rdp/frame?display=%d&maxW=%d&q=%d&keyframe=%s&sid=%s&waitMs=%d",
				cfg.RDPURL, disp, preset.MaxW, q, kfFlag, sid, waitMs)

			// fetchCancel 必须在 io.ReadAll(resp.Body) 完成后再调用，绝不提前截断大帧
			fetchCtx, fetchCancel := context.WithTimeout(ctx, 10*time.Second)
			stateMu.Lock()
			curFetchCancel = fetchCancel
			stateMu.Unlock()

			clearFetch := func() {
				fetchCancel()
				stateMu.Lock()
				curFetchCancel = nil
				stateMu.Unlock()
			}

			req, _ := http.NewRequestWithContext(fetchCtx, http.MethodGet, url, nil)
			req.Header.Set("Authorization", "Bearer "+cfg.Token)
			resp, ferr := p.client.Do(req)

			if ferr != nil {
				clearFetch()
				if ctx.Err() != nil {
					return
				}
				stateMu.Lock()
				changed := (cfgGen != loopGen)
				if kf {
					needKeyframe = true
				}
				stateMu.Unlock()
				if changed {
					consecutiveMotion = 0
					needsSharpRefine = false
					select {
					case <-prodWakeCh:
					default:
					}
					continue
				}
				_ = sendJSON(map[string]any{
					"type":    "rdp.error",
					"code":    "stream_lost",
					"message": fmt.Sprintf("与 %s 画面通道中断: %v", cfg.Name, ferr),
				})
				cancel()
				return
			}

			if resp.StatusCode == http.StatusNoContent {
				resp.Body.Close()
				clearFetch()
				// 画面刚停稳且之前以动态压缩质量传过帧 -> 下轮自动补 1 帧高清锐化关键帧，之后归零流量
				if consecutiveMotion >= 2 && needsSharpRefine {
					consecutiveMotion = 0
					stateMu.Lock()
					needKeyframe = true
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
				if ctx.Err() != nil {
					return
				}
				if kf {
					stateMu.Lock()
					needKeyframe = true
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
				cancel()
				return
			}
			if resp.StatusCode != http.StatusOK || len(body) < 16 {
				continue
			}

			if q == preset.MotionQ {
				needsSharpRefine = true
			}
			if !kf || q != preset.SharpQ {
				consecutiveMotion++
			}

			// 放入深度 1 预取槽（等待消费者取走，天然背压防止过度采集）
			select {
			case readyFrameCh <- prefetchedFrame{gen: loopGen, body: body}:
			case <-ctx.Done():
				return
			case <-prodWakeCh:
				consecutiveMotion = 0
				needsSharpRefine = false
			}
		}
	}()

	// 消费者主循环：向浏览器写出二进制帧 + 异步 ACK 节流
	pingTicker := time.NewTicker(25 * time.Second)
	defer pingTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-pingTicker.C:
			if err := wc.writeFrame(0x9, []byte("hb")); err != nil {
				return
			}
		case <-sendWakeCh:
			continue
		case frame, ok := <-readyFrameCh:
			if !ok {
				return
			}
			stateMu.Lock()
			curGen := cfgGen
			isPaused := paused
			minInt := curPreset.MinInterval
			stateMu.Unlock()
			if isPaused || frame.gen != curGen {
				continue
			}

			sendStart := time.Now()
			if err := wc.writeFrame(0x2, frame.body); err != nil {
				return
			}

			// 等待客户端解码 ACK（最多 1.8s 防假死）；与此同时生产者已在后台并行采集下一帧！
			ackTimer := time.NewTimer(1800 * time.Millisecond)
			select {
			case <-ctx.Done():
				ackTimer.Stop()
				return
			case <-ackCh:
				ackTimer.Stop()
			case <-sendWakeCh:
				ackTimer.Stop()
				continue
			case <-ackTimer.C:
			}

			if elapsed := time.Since(sendStart); elapsed < minInt {
				sleepTimer := time.NewTimer(minInt - elapsed)
				select {
				case <-ctx.Done():
					sleepTimer.Stop()
					return
				case <-sendWakeCh:
					sleepTimer.Stop()
				case <-sleepTimer.C:
				}
			}
		}
	}
}
