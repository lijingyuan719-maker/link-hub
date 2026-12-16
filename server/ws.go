package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// wsConn 封装基于 Go 标准库劫持连接实现的精简 RFC 6455 WebSocket 会话
type wsConn struct {
	conn net.Conn
	br   *bufio.Reader
	wmu  sync.Mutex
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))

	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	n := len(payload)
	hlen := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hlen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hlen = 10
	}
	if _, err := c.conn.Write(hdr[:hlen]); err != nil {
		return err
	}
	if n > 0 {
		if _, err := c.conn.Write(payload); err != nil {
			return err
		}
	}
	return nil
}

func (c *wsConn) readFrame() (byte, []byte, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	var b [2]byte
	if _, err := io.ReadFull(c.br, b[:]); err != nil {
		return 0, nil, err
	}
	opcode := b[0] & 0x0f
	masked := (b[1] & 0x80) != 0
	length := uint64(b[1] & 0x7f)

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > 2*1024*1024 {
		return 0, nil, errors.New("WebSocket 帧过大")
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(c.br, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}
	}
	return opcode, payload, nil
}

// subscribeBrainEvents 优先走内存广播，未实现时通过 StreamEvents 适配成事件通道
func subscribeBrainEvents(ctx context.Context, brain AgentAdapter) (<-chan []byte, func()) {
	if broker, ok := brain.(EventBroker); ok {
		return broker.SubscribeEvents()
	}
	ch := make(chan []byte, 64)
	sctx, cancel := context.WithCancel(ctx)
	go func() {
		defer close(ch)
		w := &wsSSEBridgeWriter{ch: ch}
		_ = brain.StreamEvents(sctx, w, func() {})
	}()
	return ch, cancel
}

type wsSSEBridgeWriter struct {
	buf bytes.Buffer
	ch  chan []byte
}

func (w *wsSSEBridgeWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	for {
		line, err := w.buf.ReadBytes('\n')
		if err != nil {
			w.buf.Write(line)
			break
		}
		s := strings.TrimSpace(string(line))
		if !strings.HasPrefix(s, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(s, "data:"))
		if payload == "" {
			continue
		}
		cp := []byte(payload)
		select {
		case w.ch <- cp:
		default:
		}
	}
	return len(p), nil
}

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// calcLastMessageSignature 计算末尾消息轻量内容签名（与前端 calcLocalLastContentSig 保持严格一致；
// 因 lite 接口与快照均裁剪了工具的 p.Output，故签名不计入 p.Output，避免每次心跳误判过期导致全量重刷）
func calcLastMessageSignature(msgs []HubMessage) (string, int) {
	if len(msgs) == 0 {
		return "", 0
	}
	m := msgs[len(msgs)-1]
	sig := utf16Len(m.Text) + len(m.Parts)*100
	for _, p := range m.Parts {
		sig += utf16Len(p.Text)
		if p.Status == "completed" || p.Status == "error" {
			sig += 50
		}
	}
	return m.ID, sig
}

// handleWebSocket 升级并维持客户端长连接：推送实时对话事件、心跳保活、版本信息并响应会话快照订阅
func handleWebSocket(w http.ResponseWriter, r *http.Request, brain AgentAdapter, frontendVersion string) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "需要 WebSocket 升级请求", http.StatusUpgradeRequired)
		return
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		http.Error(w, "缺少 Sec-WebSocket-Key", http.StatusBadRequest)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "服务器不支持连接劫持", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		log.Printf("WebSocket Hijack 失败: %v", err)
		return
	}
	defer conn.Close()

	h := sha1.New()
	_, _ = h.Write([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(h.Sum(nil))

	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := rw.WriteString(resp); err != nil {
		return
	}
	if err := rw.Flush(); err != nil {
		return
	}

	wc := &wsConn{conn: conn, br: rw.Reader}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	evCh, unsub := subscribeBrainEvents(ctx, brain)
	defer unsub()

	hello, _ := json.Marshal(map[string]any{
		"type": "server.hello",
		"data": map[string]any{"frontendVersion": frontendVersion},
	})
	if err := wc.writeFrame(0x1, hello); err != nil {
		return
	}

	// 读循环：响应客户端 Ping/Close、应用层心跳以及按需下发会话实时快照
	go func() {
		defer cancel()
		var msgBuf bytes.Buffer
		for {
			op, data, rerr := wc.readFrame()
			if rerr != nil {
				return
			}
			switch op {
			case 0x8: // Close
				_ = wc.writeFrame(0x8, nil)
				return
			case 0x9: // Ping -> Pong
				if err := wc.writeFrame(0xA, data); err != nil {
					return
				}
			case 0xA: // Pong
				continue
			case 0x1, 0x0: // Text / Continuation
				msgBuf.Write(data)
				if op == 0x0 && msgBuf.Len() > 2*1024*1024 {
					return
				}
				var req struct {
					Type           string `json:"type"`
					SessionID      string `json:"sessionID"`
					LastMessageID  string `json:"lastMessageID"`
					MessageCount   *int   `json:"messageCount"`
					LastContentSig *int   `json:"lastContentSig"`
				}
				if json.Unmarshal(msgBuf.Bytes(), &req) != nil {
					msgBuf.Reset()
					continue
				}
				msgBuf.Reset()
				switch req.Type {
				case "ping":
					if req.SessionID == "" {
						_ = wc.writeFrame(0x1, []byte(`{"type":"pong"}`))
					} else {
						sctx, scancel := context.WithTimeout(ctx, 3*time.Second)
						sess, serr := brain.GetSession(sctx, req.SessionID)
						msgs, merr := brain.GetMessages(sctx, req.SessionID)
						scancel()
						if serr == nil && merr == nil {
							lastID, lastSig := calcLastMessageSignature(msgs)
							busyStarted := int64(0)
							if sess.Busy {
								busyStarted = sess.BusyStartedAt
							}
							pong, _ := json.Marshal(map[string]any{
								"type": "pong",
								"data": map[string]any{
									"sessionID":      req.SessionID,
									"busy":           sess.Busy,
									"busyStartedAt":  busyStarted,
									"activeTasks":    sess.ActiveTasks,
									"queuedItems":    sess.QueuedItems,
									"messageCount":   len(msgs),
									"lastMessageID":  lastID,
									"lastContentSig": lastSig,
								},
							})
							_ = wc.writeFrame(0x1, pong)
						} else {
							_ = wc.writeFrame(0x1, []byte(`{"type":"pong"}`))
						}
					}
				case "subscribe":
					if req.SessionID != "" {
						sctx, scancel := context.WithTimeout(ctx, 5*time.Second)
						sess, serr := brain.GetSession(sctx, req.SessionID)
						if serr == nil {
							msgs, merr := brain.GetMessages(sctx, req.SessionID)
							scancel()
							if merr == nil {
								msgCount := len(msgs)
								lastID, lastSig := calcLastMessageSignature(msgs)
								stale := (req.MessageCount != nil && *req.MessageCount != msgCount) ||
									(req.LastMessageID != "" && req.LastMessageID != lastID) ||
									(req.LastContentSig != nil && *req.LastContentSig != lastSig)
								if !sess.Busy && !stale && len(sess.QueuedItems) == 0 {
									st, _ := json.Marshal(map[string]any{
										"type": "session.status",
										"data": map[string]any{
											"sessionID":      req.SessionID,
											"busy":           false,
											"busyStartedAt":  0,
											"activeTasks":    sess.ActiveTasks,
											"queuedItems":    sess.QueuedItems,
											"messageCount":   msgCount,
											"lastMessageID":  lastID,
											"lastContentSig": lastSig,
										},
									})
									_ = wc.writeFrame(0x1, st)
								} else {
									tail := msgs
									if len(tail) > 20 {
										tail = tail[len(tail)-20:]
									}
									busyStarted := int64(0)
									if sess.Busy {
										busyStarted = sess.BusyStartedAt
									}
									snap, _ := json.Marshal(map[string]any{
										"type": "session.snapshot",
										"data": map[string]any{
											"sessionID":      req.SessionID,
											"busy":           sess.Busy,
											"busyStartedAt":  busyStarted,
											"activeTasks":    sess.ActiveTasks,
											"queuedItems":    sess.QueuedItems,
											"partial":        true,
											"total":          msgCount,
											"lastMessageID":  lastID,
											"lastContentSig": lastSig,
											"messages":       compactMessagesForLite(tail),
										},
									})
									_ = wc.writeFrame(0x1, snap)
								}
							}
						} else {
							scancel()
						}
					}
				}
			}
		}
	}()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := wc.writeFrame(0x9, []byte("hb")); err != nil {
				return
			}
		case payload, ok := <-evCh:
			if !ok {
				return
			}
			if err := wc.writeFrame(0x1, payload); err != nil {
				return
			}
		}
	}
}
