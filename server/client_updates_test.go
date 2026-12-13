package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestClientUpdateStore_CheckAndDownload(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "macos"), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("PK\x03\x04fake-macos-zip-payload-v1.0.2")
	zipPath := filepath.Join(dir, "macos", "Link-macOS.zip")
	if err := os.WriteFile(zipPath, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	manifest := map[string]any{
		"macos": map[string]any{
			"version": "1.0.2",
			"build":   3,
			"file":    "macos/Link-macOS.zip",
			"notes":   "支持一键自更新与持久签名防丢权限",
		},
		"invalid": map[string]any{
			"version": "9.9.9",
			"build":   99,
			"file":    "../etc/passwd",
		},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewClientUpdateStore(dir)

	// 1. 旧 build 检查更新 -> hasUpdate=true 且返回实时计算的 SHA-256
	req := httptest.NewRequest(http.MethodGet, "/hub/api/updates/check?platform=macos&version=1.0.1&build=2", nil)
	rec := httptest.NewRecorder()
	store.HandleCheck(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("HandleCheck 状态码异常: %d", rec.Code)
	}
	var resp struct {
		HasUpdate bool           `json:"hasUpdate"`
		Latest    *ClientRelease `json:"latest"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.HasUpdate || resp.Latest == nil || resp.Latest.SHA256 != wantHex || resp.Latest.Size != int64(len(payload)) {
		t.Fatalf("更新检查结果不符合预期: %+v", resp)
	}

	// 2. 同 build 检查更新 -> hasUpdate=false
	req2 := httptest.NewRequest(http.MethodGet, "/hub/api/updates/check?platform=macos&version=1.0.2&build=3", nil)
	rec2 := httptest.NewRecorder()
	store.HandleCheck(rec2, req2)
	var resp2 struct {
		HasUpdate bool `json:"hasUpdate"`
	}
	_ = json.Unmarshal(rec2.Body.Bytes(), &resp2)
	if resp2.HasUpdate {
		t.Fatalf("同版本不应提示有更新")
	}

	// 3. 流式下载校验头与字节一致
	dlReq := httptest.NewRequest(http.MethodGet, "/hub/api/updates/download/macos", nil)
	dlReq.SetPathValue("platform", "macos")
	dlRec := httptest.NewRecorder()
	store.HandleDownload(dlRec, dlReq)
	if dlRec.Code != http.StatusOK || dlRec.Header().Get("X-Content-SHA256") != wantHex || dlRec.Body.String() != string(payload) {
		t.Fatalf("下载响应不符合预期: code=%d sha=%s len=%d", dlRec.Code, dlRec.Header().Get("X-Content-SHA256"), dlRec.Body.Len())
	}
}
