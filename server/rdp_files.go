package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// HandleFilesList 代理列出目标电脑指定目录的文件与子目录
func (p *RDPProxy) HandleFilesList(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node"))
	cfg, ok := p.nodes.ResolveNode(nodeID)
	if !ok || !cfg.SupportsRDP || cfg.RDPURL == "" || cfg.Token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该设备暂不支持远程文件浏览"})
		return
	}
	reqPath := strings.TrimSpace(r.URL.Query().Get("path"))
	if reqPath == "" {
		reqPath = cfg.DefaultDir
	}
	u := fmt.Sprintf("%s/rdp/files/list?path=%s", cfg.RDPURL, url.QueryEscape(reqPath))
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := p.client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("连接 %s 文件服务失败", cfg.Name)})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// HandleFilesDownload 流式透传下载目标电脑文件（云端不落盘保留副本）
func (p *RDPProxy) HandleFilesDownload(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node"))
	filePath := strings.TrimSpace(r.URL.Query().Get("path"))
	cfg, ok := p.nodes.ResolveNode(nodeID)
	if !ok || !cfg.SupportsRDP || cfg.RDPURL == "" || cfg.Token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该设备暂不支持文件下载"})
		return
	}
	if filePath == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少文件路径"})
		return
	}
	u := fmt.Sprintf("%s/rdp/files/download?path=%s", cfg.RDPURL, url.QueryEscape(filePath))
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, u, nil)
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	resp, err := p.client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "目标设备文件下载通道不可达"})
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return
	}

	baseName := extractBaseFileName(filePath)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(baseName)))
	if resp.ContentLength > 0 {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", resp.ContentLength))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, resp.Body)
}

// HandleFilesUpload 流式透传上传文件到目标电脑指定目录（云端不落盘）
func (p *RDPProxy) HandleFilesUpload(w http.ResponseWriter, r *http.Request) {
	nodeID := strings.TrimSpace(r.URL.Query().Get("node"))
	dir := strings.TrimSpace(r.URL.Query().Get("dir"))
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	cfg, ok := p.nodes.ResolveNode(nodeID)
	if !ok || !cfg.SupportsRDP || cfg.RDPURL == "" || cfg.Token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "该设备暂不支持文件上传"})
		return
	}
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少文件名"})
		return
	}
	u := fmt.Sprintf("%s/rdp/files/upload?dir=%s&name=%s", cfg.RDPURL, url.QueryEscape(dir), url.QueryEscape(name))
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, u, r.Body)
	req.Header.Set("Authorization", "Bearer "+cfg.Token)
	req.Header.Set("Content-Type", "application/octet-stream")
	if r.ContentLength > 0 {
		req.ContentLength = r.ContentLength
	}
	resp, err := p.client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": "上传到目标设备失败: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 65536))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// HandleFilesTransfer 跨设备流式直传（例如 Windows -> Mac 或 Mac -> Windows，云端零落盘）
func (p *RDPProxy) HandleFilesTransfer(w http.ResponseWriter, r *http.Request) {
	var reqBody struct {
		FromNode string `json:"fromNode"`
		FromPath string `json:"fromPath"`
		ToNode   string `json:"toNode"`
		ToDir    string `json:"toDir"`
	}
	if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "请求格式错误"})
		return
	}
	srcCfg, ok1 := p.nodes.ResolveNode(strings.TrimSpace(reqBody.FromNode))
	dstCfg, ok2 := p.nodes.ResolveNode(strings.TrimSpace(reqBody.ToNode))
	if !ok1 || !ok2 || !srcCfg.SupportsRDP || !dstCfg.SupportsRDP || srcCfg.Token == "" || dstCfg.Token == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "源或目标设备不支持跨机文件传输"})
		return
	}
	if strings.TrimSpace(reqBody.FromPath) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "缺少源文件路径"})
		return
	}

	start := time.Now()
	fileName := extractBaseFileName(reqBody.FromPath)

	// 1. 打开源设备下载流
	srcURL := fmt.Sprintf("%s/rdp/files/download?path=%s", srcCfg.RDPURL, url.QueryEscape(reqBody.FromPath))
	srcReq, _ := http.NewRequestWithContext(r.Context(), http.MethodGet, srcURL, nil)
	srcReq.Header.Set("Authorization", "Bearer "+srcCfg.Token)
	srcResp, err := p.client.Do(srcReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("从 %s 读取文件失败: %v", srcCfg.Name, err)})
		return
	}
	defer srcResp.Body.Close()
	if srcResp.StatusCode != http.StatusOK {
		errBody, _ := io.ReadAll(io.LimitReader(srcResp.Body, 8192))
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(srcResp.StatusCode)
		_, _ = w.Write(errBody)
		return
	}

	// 2. 直接流式灌入目标设备上传接口（零云端临时文件）
	dstURL := fmt.Sprintf("%s/rdp/files/upload?dir=%s&name=%s", dstCfg.RDPURL, url.QueryEscape(strings.TrimSpace(reqBody.ToDir)), url.QueryEscape(fileName))
	dstReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, dstURL, srcResp.Body)
	dstReq.Header.Set("Authorization", "Bearer "+dstCfg.Token)
	dstReq.Header.Set("Content-Type", "application/octet-stream")
	if srcResp.ContentLength > 0 {
		dstReq.ContentLength = srcResp.ContentLength
	}
	dstResp, err := p.client.Do(dstReq)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": fmt.Sprintf("写入 %s 失败: %v", dstCfg.Name, err)})
		return
	}
	defer dstResp.Body.Close()

	respBytes, _ := io.ReadAll(io.LimitReader(dstResp.Body, 65536))
	if dstResp.StatusCode != http.StatusOK {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(dstResp.StatusCode)
		_, _ = w.Write(respBytes)
		return
	}

	var out map[string]any
	if json.Unmarshal(respBytes, &out) != nil {
		out = map[string]any{"ok": true}
	}
	out["elapsedMs"] = time.Since(start).Milliseconds()
	out["fromNode"] = srcCfg.ID
	out["toNode"] = dstCfg.ID
	out["name"] = fileName
	writeJSON(w, http.StatusOK, out)
}

func extractBaseFileName(p string) string {
	norm := strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")
	b := path.Base(norm)
	if b == "" || b == "." || b == "/" {
		return "file.bin"
	}
	return b
}
