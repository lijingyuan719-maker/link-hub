package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"os"
	"sync"
	"time"
)

// 签名只给已登录用户辨认本机，不代替会话鉴权，也不授予设备访问权限。
func identifyClient(nodes []NodeConfig, nonce, proof string) (string, error) {
	digest, err := hex.DecodeString(proof)
	if nonce == "" || err != nil {
		return "", errors.New("节点签名无效")
	}
	id := ""
	for _, n := range nodes {
		if !n.HasLocalMCP || n.Token == "" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(n.Token))
		mac.Write([]byte("link-node:v1:" + nonce))
		if !hmac.Equal(digest, mac.Sum(nil)) {
			continue
		}
		if id != "" {
			return "", errors.New("多个节点使用同一凭据，无法区分本机")
		}
		id = n.ID
	}
	if id == "" {
		return "", errors.New("节点签名不匹配")
	}
	return id, nil
}

type workVisit struct {
	At       int64  `json:"at"`
	Device   string `json:"device"`
	ResultID string `json:"resultId"`
}
type workHistory struct {
	Since  int64                `json:"since"`
	Visits map[string]workVisit `json:"visits"`
}
type workStore struct {
	mu   sync.Mutex
	path string
	data workHistory
}

func openWorkStore(path string) (*workStore, error) {
	s := &workStore{path: path}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		err = s.commit(workHistory{Since: time.Now().UnixMilli(), Visits: make(map[string]workVisit)})
	} else if err == nil {
		err = json.Unmarshal(data, &s.data)
		if err == nil && s.data.Visits == nil {
			err = errors.New("工作记录格式错误")
		}
	}
	return s, err
}

func (s *workStore) commit(next workHistory) error {
	data, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if err = os.WriteFile(s.path+".tmp", data, 0600); err != nil {
		return err
	}
	if err = os.Rename(s.path+".tmp", s.path); err != nil {
		return err
	}
	s.data = next
	return nil
}

func (s *workStore) attach(list []HubSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range list {
		item := &list[i]
		v := s.data.Visits[item.ID]
		item.OpenedAt = v.At
		item.OpenedFrom = v.Device
		item.UnreadResult = item.ResultID != "" && item.ResultAt >= s.data.Since && item.ResultID != v.ResultID
	}
}

func (s *workStore) visit(id, device, resultID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := workHistory{Since: s.data.Since, Visits: maps.Clone(s.data.Visits)}
	v := next.Visits[id]
	v.At = time.Now().UnixMilli()
	v.Device = device
	if resultID != "" {
		v.ResultID = resultID
	}
	next.Visits[id] = v
	return s.commit(next)
}

func (s *workStore) register(mux *http.ServeMux, auth *AuthManager, nodes *NodeManager, brain AgentAdapter) {
	mux.HandleFunc("POST /hub/api/client/identity", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Nonce, Proof string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
			writeJSON(w, 400, map[string]string{"error": "无法读取节点签名"})
			return
		}
		id, err := identifyClient(nodes.ListNodes(), in.Nonce, in.Proof)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"nodeId": id})
	}))
	mux.HandleFunc("PUT /hub/api/continuity/{id}", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var in workVisit
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil {
			writeJSON(w, 400, map[string]string{"error": "无法读取工作进度"})
			return
		}
		item, err := brain.GetSession(r.Context(), r.PathValue("id"))
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": err.Error()})
			return
		}
		// 旧窗口的迟到请求不能把刚到的结果标成已读。
		if in.ResultID != "" && in.ResultID != item.ResultID {
			writeJSON(w, 409, map[string]string{"error": "会话已有新进展"})
			return
		}
		if err = s.visit(item.ID, in.Device, in.ResultID); err != nil {
			writeJSON(w, 500, map[string]string{"error": "无法保存工作进度"})
			return
		}
		if pub, ok := brain.(EventPublisher); ok {
			pub.PublishEvent("continuity.changed", map[string]any{"sessionID": item.ID})
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
}
