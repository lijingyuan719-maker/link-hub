package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/webrtc/v4"
)

// MeshPilot WebRTC P2P 打洞伴生进程
// 监听本机回环端口接收云端转发的 SDP Offer，尝试与客户端建立 UDP 直连 DataChannel；
// 打通后直接从本机 RDP 守护进程拉流并经 P2P 发送，绕过云端公网带宽（零云流量）

const maxDcChunkBytes = 48000

type presetSpec struct {
	MaxW        int
	H264Fps     int
	H264Bitrate int
	JpegQ       int
}

var presets = map[string]presetSpec{
	"eco":      {MaxW: 960, H264Fps: 24, H264Bitrate: 550, JpegQ: 50},
	"balanced": {MaxW: 1280, H264Fps: 30, H264Bitrate: 1400, JpegQ: 62},
	"hd":       {MaxW: 1600, H264Fps: 60, H264Bitrate: 3200, JpegQ: 76},
}

func resolvePreset(name string) presetSpec {
	if p, ok := presets[strings.ToLower(strings.TrimSpace(name))]; ok {
		return p
	}
	return presets["balanced"]
}

func loadAuthToken() string {
	if v := strings.TrimSpace(os.Getenv("MESHPILOT_RDP_TOKEN")); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		os.Getenv("MESHPILOT_MCP_CONFIG"),
		`C:\remote-agent-hub\config\mcp-proxy.json`,
		filepath.Join(home, "project", "misc", "remote-agent-hub", "config", "mcp-proxy.json"),
		filepath.Join(home, ".config", "meshpilot", "mcp-proxy.json"),
	}
	for _, p := range candidates {
		if strings.TrimSpace(p) == "" {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var cfg struct {
			MCPProxy struct {
				Options struct {
					AuthTokens []string `json:"authTokens"`
				} `json:"options"`
			} `json:"mcpProxy"`
		}
		if json.Unmarshal(data, &cfg) == nil && len(cfg.MCPProxy.Options.AuthTokens) > 0 {
			if tok := strings.TrimSpace(cfg.MCPProxy.Options.AuthTokens[0]); tok != "" {
				return tok
			}
		}
	}
	return ""
}

func readLengthPrefixed(r io.Reader, maxLen uint32) ([]byte, error) {
	var lb [4]byte
	if _, err := io.ReadFull(r, lb[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(lb[:])
	if n == 0 || n > maxLen {
		return nil, fmt.Errorf("bad len %d", n)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

var chunkMsgSeq uint32

// sendBinaryChunked 对大于 48KB 的关键帧做 MC 分片封装，避免超出浏览器 SCTP 单包上限
func sendBinaryChunked(dc *webrtc.DataChannel, data []byte) error {
	if len(data) <= maxDcChunkBytes {
		return dc.Send(data)
	}
	msgID := uint16(atomic.AddUint32(&chunkMsgSeq, 1))
	total := (len(data) + maxDcChunkBytes - 1) / maxDcChunkBytes
	if total > 250 {
		return nil
	}
	for i := 0; i < total; i++ {
		s := i * maxDcChunkBytes
		e := s + maxDcChunkBytes
		if e > len(data) {
			e = len(data)
		}
		pkt := make([]byte, 6+(e-s))
		pkt[0] = 0x4D // 'M'
		pkt[1] = 0x43 // 'C' (MeshPilot Chunk)
		binary.BigEndian.PutUint16(pkt[2:4], msgID)
		pkt[4] = byte(i)
		pkt[5] = byte(total)
		copy(pkt[6:], data[s:e])
		if err := dc.Send(pkt); err != nil {
			return err
		}
	}
	return nil
}

// 有序数据通道逐条调用消息回调。等待本机处理完成再读下一条，避免松开先于按下、回车先于文本。
func forwardInput(ctx context.Context, client *http.Client, baseURL, token string, raw []byte) error {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(c, http.MethodPost, baseURL+"/rdp/input", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)); err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("本机远控服务返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

// 按码率保留约四分之一秒的视频预算，给关键帧突发留短暂排空时间。
func videoBudget(kbps int) uint64 { return max(48*1024, uint64(kbps)*1000/32) }

func waitVideoRoom(ctx context.Context, buffered func() uint64, budget uint64) bool {
	if buffered() <= budget {
		return ctx.Err() == nil
	}
	wait, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-wait.Done():
			return false
		case <-tick.C:
			if buffered() <= budget {
				return true
			}
		}
	}
}

func main() {
	token := loadAuthToken()
	if token == "" {
		log.Fatal("未找到访问令牌（MESHPILOT_RDP_TOKEN 或 mcp-proxy.json），拒绝启动")
	}
	defaultListen := "127.0.0.1:18093"
	defaultRdpURL := "http://127.0.0.1:18091"
	if runtime.GOOS == "windows" {
		defaultListen = "127.0.0.1:18094"
		defaultRdpURL = "http://127.0.0.1:18092"
	}
	listenAddr := strings.TrimSpace(os.Getenv("MESHPILOT_P2P_LISTEN"))
	if listenAddr == "" {
		listenAddr = defaultListen
	}
	rdpBaseURL := strings.TrimSpace(os.Getenv("MESHPILOT_RDP_LOCAL_URL"))
	if rdpBaseURL == "" {
		rdpBaseURL = defaultRdpURL
	}

	httpCli := &http.Client{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   3 * time.Second,
				KeepAlive: 15 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: 8 * time.Second,
			MaxIdleConnsPerHost:   8,
			DisableCompression:    true,
		},
	}

	iceServers := []webrtc.ICEServer{
		{URLs: []string{
			"stun:stun.miwifi.com:3478",
			"stun:stun.qq.com:3478",
			"stun:stun.l.google.com:19302",
		}},
	}

	mux := p2pHandler(token, rdpBaseURL, httpCli, func() (*webrtc.PeerConnection, error) {
		return webrtc.NewPeerConnection(webrtc.Configuration{ICEServers: iceServers})
	})
	log.Printf("MeshPilot WebRTC P2P 打洞伴生进程监听在 http://%s (本机 RDP: %s)", listenAddr, rdpBaseURL)
	if err := http.ListenAndServe(listenAddr, mux); err != nil {
		log.Fatal(err)
	}
}

func p2pHandler(token, rdpBaseURL string, httpCli *http.Client, newPeer func() (*webrtc.PeerConnection, error)) http.Handler {
	checkAuth := func(r *http.Request) bool {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			return false
		}
		got := strings.TrimSpace(auth[7:])
		return subtle.ConstantTimeCompare([]byte(got), []byte(token)) == 1
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /_health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"p2p":true}`))
	})

	mux.HandleFunc("POST /p2p/offer", func(w http.ResponseWriter, r *http.Request) {
		if !checkAuth(r) {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		var reqBody struct {
			SDP     string `json:"sdp"`
			Type    string `json:"type"`
			Preset  string `json:"preset"`
			Display int    `json:"display"`
			Codec   string `json:"codec"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 512*1024)).Decode(&reqBody); err != nil {
			http.Error(w, `{"error":"invalid_json"}`, http.StatusBadRequest)
			return
		}

		pc, err := newPeer()
		if err != nil {
			http.Error(w, `{"error":"pc_create_failed"}`, http.StatusInternalServerError)
			return
		}

		sessCtx, sessCancel := context.WithCancel(context.Background())

		pc.OnICEConnectionStateChange(func(st webrtc.ICEConnectionState) {
			if st == webrtc.ICEConnectionStateFailed || st == webrtc.ICEConnectionStateClosed || st == webrtc.ICEConnectionStateDisconnected {
				sessCancel()
				_ = pc.Close()
			}
		})

		pc.OnDataChannel(func(dc *webrtc.DataChannel) {
			var mu sync.Mutex
			curPreset := resolvePreset(reqBody.Preset)
			curDisplay := reqBody.Display
			curCodec := strings.ToLower(strings.TrimSpace(reqBody.Codec))
			if curCodec == "" {
				curCodec = "h264"
			}
			paused := false
			refreshJPEG := true
			var streamCancel context.CancelFunc
			var audioCancel context.CancelFunc
			wakeCh := make(chan struct{}, 1)
			notify := func() {
				select {
				case wakeCh <- struct{}{}:
				default:
				}
			}

			dc.OnClose(func() {
				sessCancel()
				mu.Lock()
				if streamCancel != nil {
					streamCancel()
				}
				if audioCancel != nil {
					audioCancel()
				}
				mu.Unlock()
			})

			dc.OnMessage(func(msg webrtc.DataChannelMessage) {
				if !msg.IsString {
					return
				}
				var head struct {
					Type     string `json:"type"`
					InputSeq uint64 `json:"inputSeq"`
					Preset   string `json:"preset"`
					Codec    string `json:"codec"`
					Display  *int   `json:"display"`
					Paused   *bool  `json:"paused"`
					Enabled  *bool  `json:"enabled"`
				}
				if json.Unmarshal(msg.Data, &head) != nil {
					return
				}
				switch head.Type {
				case "config":
					mu.Lock()
					refreshJPEG = true
					if head.Preset != "" {
						curPreset = resolvePreset(head.Preset)
					}
					if head.Codec != "" {
						curCodec = strings.ToLower(head.Codec)
					}
					if head.Display != nil && *head.Display >= 0 {
						curDisplay = *head.Display
					}
					if head.Paused != nil {
						paused = *head.Paused
					}
					cf := streamCancel
					mu.Unlock()
					notify()
					if cf != nil {
						cf()
					}
				case "audio":
					if head.Enabled == nil {
						return
					}
					mu.Lock()
					if audioCancel != nil {
						audioCancel()
						audioCancel = nil
					}
					if !*head.Enabled {
						mu.Unlock()
						return
					}
					aCtx, aCancel := context.WithCancel(sessCtx)
					audioCancel = aCancel
					mu.Unlock()
					go func() {
						defer aCancel()
						req, _ := http.NewRequestWithContext(aCtx, http.MethodGet, rdpBaseURL+"/rdp/audio", nil)
						req.Header.Set("Authorization", "Bearer "+token)
						resp, err := httpCli.Do(req)
						if err != nil || resp.StatusCode != http.StatusOK {
							if resp != nil {
								resp.Body.Close()
							}
							return
						}
						defer resp.Body.Close()
						for {
							pkt, rerr := readLengthPrefixed(resp.Body, 256*1024)
							if rerr != nil {
								return
							}
							if dc.BufferedAmount() > 48*1024 {
								continue
							}
							if sendBinaryChunked(dc, pkt) != nil {
								return
							}
						}
					}()
				case "mouse", "key", "text", "combo", "system":
					if err := forwardInput(sessCtx, httpCli, rdpBaseURL, token, msg.Data); err != nil {
						if sessCtx.Err() == nil {
							log.Printf("直连输入转发失败（%s）：%v", head.Type, err)
							_ = dc.SendText(`{"type":"rdp.inputError","message":"直连输入未获电脑确认，请重新连接"}`)
						}
					} else if head.InputSeq != 0 {
						_ = dc.SendText(fmt.Sprintf(`{"type":"rdp.inputAck","inputSeq":%d}`, head.InputSeq))
					}
				}
			})

			dc.OnOpen(func() {
				go func() {
					sid := fmt.Sprintf("p2p_%d", time.Now().UnixNano())
					zeroFrameRetries := 0
					for {
						if sessCtx.Err() != nil {
							return
						}
						mu.Lock()
						isPaused := paused
						p := curPreset
						d := curDisplay
						c := curCodec
						mu.Unlock()
						if isPaused {
							select {
							case <-sessCtx.Done():
								return
							case <-wakeCh:
								continue
							}
						}

						sCtx, sCancel := context.WithCancel(sessCtx)
						mu.Lock()
						streamCancel = sCancel
						mu.Unlock()

						if c == "h264" {
							u := fmt.Sprintf("%s/rdp/stream?display=%d&maxW=%d&fps=%d&bitrate=%d",
								rdpBaseURL, d, p.MaxW, p.H264Fps, p.H264Bitrate)
							req, _ := http.NewRequestWithContext(sCtx, http.MethodGet, u, nil)
							req.Header.Set("Authorization", "Bearer "+token)
							resp, err := httpCli.Do(req)
							if err == nil && resp.StatusCode == http.StatusOK {
								// P2P 侧同样增加 6 秒首帧看门狗与连续空帧退出保护，避免 DXGI 异常时死循环空转
								firstFrameCh := make(chan struct{})
								var firstOnce sync.Once
								var firstTimedOut atomic.Bool
								go func() {
									t := time.NewTimer(6 * time.Second)
									defer t.Stop()
									select {
									case <-firstFrameCh:
									case <-sCtx.Done():
									case <-t.C:
										firstTimedOut.Store(true)
										sCancel()
									}
								}()

								waitingKey := true
								sentFrames := 0
								for {
									pkt, rerr := readLengthPrefixed(resp.Body, 4*1024*1024)
									if rerr != nil {
										break
									}
									isKey := len(pkt) > 2 && (pkt[2]&1) != 0
									if waitingKey && !isKey {
										continue
									}
									if !waitVideoRoom(sCtx, dc.BufferedAmount, videoBudget(p.H264Bitrate)) {
										waitingKey = true
										continue
									}
									waitingKey = false
									if sendBinaryChunked(dc, pkt) != nil {
										break
									}
									sentFrames++
									firstOnce.Do(func() { close(firstFrameCh) })
								}
								resp.Body.Close()
								sCancel()
								if sentFrames == 0 && sessCtx.Err() == nil {
									zeroFrameRetries++
									if firstTimedOut.Load() || zeroFrameRetries >= 2 {
										mu.Lock()
										curCodec = "jpeg"
										mu.Unlock()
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
							if resp != nil {
								resp.Body.Close()
							}
							sCancel()
							// 节点无 H.264 时退回 JPEG 帧
							mu.Lock()
							curCodec = "jpeg"
							mu.Unlock()
							zeroFrameRetries = 0
							continue
						}

						// 拉取前等待发送空间，不能丢弃已经推进节点基线的增量瓦片。
						if !waitVideoRoom(sCtx, dc.BufferedAmount, videoBudget(p.H264Bitrate)) {
							sCancel()
							continue
						}
						mu.Lock()
						full := 0
						if refreshJPEG {
							full = 1
							refreshJPEG = false
						}
						mu.Unlock()
						u := fmt.Sprintf("%s/rdp/frame?display=%d&maxW=%d&q=%d&keyframe=%d&sid=%s&waitMs=800", rdpBaseURL, d, p.MaxW, p.JpegQ, full, sid)
						req, _ := http.NewRequestWithContext(sCtx, http.MethodGet, u, nil)
						req.Header.Set("Authorization", "Bearer "+token)
						resp, err := httpCli.Do(req)
						delivered := false
						if err == nil {
							if resp.StatusCode == http.StatusOK {
								body, readErr := io.ReadAll(io.LimitReader(resp.Body, (4<<20)+1))
								if readErr == nil && len(body) >= 16 && len(body) <= 4<<20 && sCtx.Err() == nil {
									delivered = sendBinaryChunked(dc, body) == nil
								}
							} else {
								delivered = resp.StatusCode == http.StatusNoContent && full == 0
							}
							resp.Body.Close()
						}
						if !delivered {
							mu.Lock()
							refreshJPEG = true
							mu.Unlock()
						}
						sCancel()
						time.Sleep(16 * time.Millisecond)
					}
				}()
			})
		})

		offer := webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: reqBody.SDP}
		if err := pc.SetRemoteDescription(offer); err != nil {
			_ = pc.Close()
			http.Error(w, `{"error":"bad_offer"}`, http.StatusBadRequest)
			return
		}
		answer, err := pc.CreateAnswer(nil)
		if err != nil {
			_ = pc.Close()
			http.Error(w, `{"error":"create_answer_failed"}`, http.StatusInternalServerError)
			return
		}
		gatherDone := webrtc.GatheringCompletePromise(pc)
		if err := pc.SetLocalDescription(answer); err != nil {
			_ = pc.Close()
			http.Error(w, `{"error":"set_local_failed"}`, http.StatusInternalServerError)
			return
		}
		// 最多等 2.8 秒收集本地局域网 + STUN 公网打洞候选地址
		select {
		case <-gatherDone:
		case <-time.After(2800 * time.Millisecond):
		}

		// 若 20 秒内未连上 P2P，自动释放 PeerConnection 防止泄漏
		go func() {
			time.Sleep(20 * time.Second)
			st := pc.ICEConnectionState()
			if st != webrtc.ICEConnectionStateConnected && st != webrtc.ICEConnectionStateCompleted {
				sessCancel()
				_ = pc.Close()
			}
		}()

		local := pc.LocalDescription()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":   true,
			"type": local.Type.String(),
			"sdp":  local.SDP,
		})
	})

	return mux
}
