package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"
)

// 单条有序连接允许多个事件在途。窗口耗尽时仍能合并相邻移动，按键与滚轮不跳过。
const inputWindow = 12
const inputTimeout = 4 * time.Second

type orderedInput struct {
	payload          []byte
	isMove           bool
	display, buttons int
	mods             [4]bool
	seq              uint64
}

type inputQueue struct {
	mu      sync.Mutex
	pending []orderedInput
	wake    chan struct{}
}

func newInputQueue() *inputQueue {
	return &inputQueue{wake: make(chan struct{}, 1)}
}

func (q *inputQueue) push(v orderedInput) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	n := len(q.pending)
	if n > 0 && v.isMove {
		tail := &q.pending[n-1]
		if tail.isMove && tail.display == v.display && tail.buttons == v.buttons && tail.mods == v.mods {
			if v.seq == 0 {
				v.seq = tail.seq
			}
			*tail = v
			return true
		}
	}
	if n >= 128 {
		return false
	}
	q.pending = append(q.pending, v)
	select {
	case q.wake <- struct{}{}:
	default:
	}
	return true
}

func (q *inputQueue) take() (orderedInput, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.pending) == 0 {
		return orderedInput{}, false
	}
	item := q.pending[0]
	q.pending[0] = orderedInput{}
	q.pending = q.pending[1:]
	return item, true
}

func dialInput(ctx context.Context, base string) (net.Conn, error) {
	u, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	port := u.Port()
	d := &net.Dialer{Timeout: inputTimeout}
	switch u.Scheme {
	case "https":
		if port == "" {
			port = "443"
		}
		return (&tls.Dialer{NetDialer: d}).DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	case "http":
		if port == "" {
			port = "80"
		}
		return d.DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	default:
		return nil, fmt.Errorf("不支持的远控节点协议")
	}
}

type inputReceipt struct {
	seq      uint64
	deadline time.Time
}

func readInputReply(br *bufio.Reader) error {
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16385))
	if err != nil {
		return err
	}
	if len(body) > 16384 {
		return fmt.Errorf("远控输入回执超出长度限制")
	}
	if resp.StatusCode != http.StatusOK {
		var detail struct{ Message string }
		if resp.StatusCode == http.StatusForbidden && json.Unmarshal(body, &detail) == nil && detail.Message != "" {
			return fmt.Errorf("%s", detail.Message)
		}
		return fmt.Errorf("远控节点拒绝了输入（HTTP %d）", resp.StatusCode)
	}
	if resp.Close {
		return fmt.Errorf("远控节点已关闭输入连接")
	}
	return nil
}

// 一个写端负责按序发送，一个读端并行回收回执。连接异常后不重放可能已执行的按键。
func (q *inputQueue) run(ctx context.Context, cfg NodeConfig, ack func(uint64)) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-q.wake:
		}
		conn, err := dialInput(ctx, cfg.RDPURL)
		if err != nil {
			return err
		}
		err = q.serve(ctx, cfg, conn, ack)
		if err != nil {
			return err
		}
	}
}

func (q *inputQueue) serve(ctx context.Context, cfg NodeConfig, conn net.Conn, ack func(uint64)) error {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	reading := make(chan inputReceipt, inputWindow)
	replies := make(chan error, inputWindow)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		br := bufio.NewReader(conn)
		for item := range reading {
			err := conn.SetReadDeadline(item.deadline)
			if err == nil {
				err = readInputReply(br)
			}
			replies <- err
			if err != nil {
				return
			}
			if item.seq != 0 {
				ack(item.seq)
			}
		}
	}()
	defer func() { close(reading); conn.Close(); <-finished }()
	writer := bufio.NewWriter(conn)
	idle := time.NewTimer(0)
	defer idle.Stop()
	inFlight := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		var wake <-chan struct{}
		var timeout <-chan time.Time
		if inFlight < inputWindow {
			if item, ok := q.take(); ok {
				req, err := http.NewRequest(http.MethodPost, cfg.RDPURL+"/rdp/input", bytes.NewReader(item.payload))
				if err != nil {
					return err
				}
				req.Header.Set("Authorization", "Bearer "+cfg.Token)
				req.Header.Set("Content-Type", "application/json")
				end := time.Now().Add(inputTimeout)
				if err := conn.SetWriteDeadline(end); err != nil {
					return err
				}
				if err := req.Write(writer); err != nil {
					return err
				}
				if err := writer.Flush(); err != nil {
					return err
				}
				reading <- inputReceipt{seq: item.seq, deadline: end}
				inFlight++
				continue
			}
			wake = q.wake
			if inFlight == 0 {
				// 在节点的保活超时前主动结束空闲连接。
				idle.Reset(8 * time.Second)
				timeout = idle.C
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout:
			return nil
		case <-wake:
		case err := <-replies:
			if err != nil {
				return err
			}
			inFlight--
		}
	}
}
