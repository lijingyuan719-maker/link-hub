package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultVoiceEngineURL      = "http://127.0.0.1:4195"
	voiceTempAudioDir          = "/tmp/link-voice-audio"
	defaultVoiceprintThreshold = 0.45
	minEnrollSamplesToEnable   = 3
	recommendedEnrollSamples   = 5
	maxVoiceprintSamples       = 12
	maxAudioTurnBytes          = 12 * 1024 * 1024
)

// writeTempVoiceAudio 将本轮耳机录音写入临时目录供 Google 多模态大脑原声直听，并在 5 分钟后自动清理不留副本。
func writeTempVoiceAudio(audioBytes []byte, contentType string) (string, error) {
	if len(audioBytes) < 64 {
		return "", errors.New("音频体积过小")
	}
	if err := os.MkdirAll(voiceTempAudioDir, 0o700); err != nil {
		return "", err
	}
	// 顺手清理超过 5 分钟的历史临时音频
	if entries, err := os.ReadDir(voiceTempAudioDir); err == nil {
		cutoff := time.Now().Add(-5 * time.Minute)
		for _, ent := range entries {
			if info, ierr := ent.Info(); ierr == nil && info.ModTime().Before(cutoff) {
				_ = os.Remove(filepath.Join(voiceTempAudioDir, ent.Name()))
			}
		}
	}
	ext := ".wav"
	ct := strings.ToLower(strings.TrimSpace(contentType))
	switch {
	case strings.Contains(ct, "mpeg") || strings.Contains(ct, "mp3"):
		ext = ".mp3"
	case strings.Contains(ct, "webm"):
		ext = ".webm"
	case strings.Contains(ct, "ogg"):
		ext = ".ogg"
	case strings.Contains(ct, "mp4") || strings.Contains(ct, "m4a"):
		ext = ".m4a"
	}
	p := filepath.Join(voiceTempAudioDir, newShortTaskID("audio")+ext)
	if err := os.WriteFile(p, audioBytes, 0o600); err != nil {
		return "", err
	}
	time.AfterFunc(5*time.Minute, func() { _ = os.Remove(p) })
	return p, nil
}

// VoiceprintSample 保存单次声纹复读注册样本（只落 192 维特征向量与文本，不落大体积原始音频）。
type VoiceprintSample struct {
	ID          string    `json:"id"`
	Phrase      string    `json:"phrase,omitempty"`
	Transcript  string    `json:"transcript,omitempty"`
	Source      string    `json:"source,omitempty"`
	DurationSec float64   `json:"durationSec"`
	RMS         float64   `json:"rms"`
	Embedding   []float32 `json:"embedding"`
	CreatedAt   int64     `json:"createdAt"`
}

// VoiceprintProfile 持久化主人的声纹模板、门控阈值与个性化唤醒触发词。
type VoiceprintProfile struct {
	Enabled         bool               `json:"enabled"`
	Threshold       float64            `json:"threshold"`
	OwnerName       string             `json:"ownerName"`
	WakeWords       []string           `json:"wakeWords"`
	LearnedVariants []string           `json:"learnedVariants,omitempty"`
	Centroid        []float32          `json:"centroid,omitempty"`
	Samples         []VoiceprintSample `json:"samples,omitempty"`
	UpdatedAt       int64              `json:"updatedAt"`
}

// VoiceprintSampleMeta 用于对外展示（省略长浮点向量数组）。
type VoiceprintSampleMeta struct {
	ID          string  `json:"id"`
	Phrase      string  `json:"phrase,omitempty"`
	Transcript  string  `json:"transcript,omitempty"`
	Source      string  `json:"source,omitempty"`
	DurationSec float64 `json:"durationSec"`
	RMS         float64 `json:"rms"`
	CreatedAt   int64   `json:"createdAt"`
}

// VoiceEngineHealth 描述本地 3D-Speaker + SenseVoice 推理引擎状态。
type VoiceEngineHealth struct {
	Reachable    bool   `json:"reachable"`
	SpeakerReady bool   `json:"speakerReady"`
	SpeakerDim   int    `json:"speakerDim"`
	SpeakerError string `json:"speakerError,omitempty"`
	STTReady     bool   `json:"sttReady"`
	STTError     string `json:"sttError,omitempty"`
}

type voiceEngineAnalyzeResult struct {
	OK             bool      `json:"ok"`
	Error          string    `json:"error,omitempty"`
	TooQuiet       bool      `json:"tooQuiet,omitempty"`
	RawDurationSec float64   `json:"rawDurationSec"`
	DurationSec    float64   `json:"durationSec"`
	RMS            float64   `json:"rms"`
	SpeakerDim     int       `json:"speakerDim"`
	Embedding      []float32 `json:"embedding"`
	Text           string    `json:"text"`
	ElapsedMs      int64     `json:"elapsedMs"`
}

// VoiceprintVerifyResult 表示一次声纹比对结果。
type VoiceprintVerifyResult struct {
	Enrolled        bool    `json:"enrolled"`
	Enabled         bool    `json:"enabled"`
	Verified        bool    `json:"verified"`
	Score           float64 `json:"score"`
	CentroidScore   float64 `json:"centroidScore"`
	BestSampleScore float64 `json:"bestSampleScore"`
	Threshold       float64 `json:"threshold"`
	Transcript      string  `json:"transcript,omitempty"`
	WakeWordMatched bool    `json:"wakeWordMatched,omitempty"`
	MatchedWord     string  `json:"matchedWord,omitempty"`
	SpokenText      string  `json:"spokenText,omitempty"`
	ElapsedMs       int64   `json:"elapsedMs,omitempty"`
}

func defaultVoiceprintProfile() VoiceprintProfile {
	return VoiceprintProfile{
		Enabled:   false,
		Threshold: defaultVoiceprintThreshold,
		OwnerName: "主人",
		WakeWords: []string{"小灵", "总管", "随身总管", "嘿总管", "Link"},
	}
}

func normalizeVoiceprintProfile(in VoiceprintProfile) VoiceprintProfile {
	def := defaultVoiceprintProfile()
	out := in
	if out.Threshold < 0.30 || out.Threshold > 0.90 {
		out.Threshold = def.Threshold
	}
	if strings.TrimSpace(out.OwnerName) == "" {
		out.OwnerName = def.OwnerName
	}
	out.WakeWords = dedupStrings(out.WakeWords)
	if len(out.WakeWords) == 0 {
		out.WakeWords = def.WakeWords
	}
	out.LearnedVariants = dedupStrings(out.LearnedVariants)
	if len(out.Samples) == 0 {
		out.Centroid = nil
		out.Enabled = false
	} else {
		out.Centroid = computeCentroid(out.Samples)
	}
	return out
}

func dedupStrings(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		key := strings.ToLower(s)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, s)
	}
	return out
}

func l2Normalize(vec []float32) []float32 {
	if len(vec) == 0 {
		return nil
	}
	var sum float64
	for _, v := range vec {
		sum += float64(v) * float64(v)
	}
	norm := math.Sqrt(sum)
	if norm < 1e-8 {
		return nil
	}
	out := make([]float32, len(vec))
	for i, v := range vec {
		out[i] = float32(float64(v) / norm)
	}
	return out
}

func cosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		fa := float64(a[i])
		fb := float64(b[i])
		dot += fa * fb
		na += fa * fa
		nb += fb * fb
	}
	denom := math.Sqrt(na) * math.Sqrt(nb)
	if denom < 1e-8 {
		return 0
	}
	score := dot / denom
	if score > 1 {
		score = 1
	} else if score < -1 {
		score = -1
	}
	return score
}

func computeCentroid(samples []VoiceprintSample) []float32 {
	if len(samples) == 0 {
		return nil
	}
	dim := len(samples[0].Embedding)
	if dim == 0 {
		return nil
	}
	acc := make([]float64, dim)
	count := 0
	for _, s := range samples {
		if len(s.Embedding) != dim {
			continue
		}
		for i, v := range s.Embedding {
			acc[i] += float64(v)
		}
		count++
	}
	if count == 0 {
		return nil
	}
	raw := make([]float32, dim)
	for i, v := range acc {
		raw[i] = float32(v / float64(count))
	}
	return l2Normalize(raw)
}

func (v *VoiceHub) initVoiceprint(cfgPath string) {
	if cfgPath != "" {
		v.vpPath = filepath.Join(filepath.Dir(cfgPath), "hub-voiceprint.json")
	}
	v.engineURL = strings.TrimRight(strings.TrimSpace(os.Getenv("LINK_VOICE_ENGINE_URL")), "/")
	if v.engineURL == "" {
		v.engineURL = defaultVoiceEngineURL
	}
	v.vp = defaultVoiceprintProfile()
	v.loadVoiceprint()
}

func (v *VoiceHub) loadVoiceprint() {
	if v.vpPath == "" {
		return
	}
	data, err := os.ReadFile(v.vpPath)
	if err != nil {
		return
	}
	var disk VoiceprintProfile
	if err := json.Unmarshal(data, &disk); err != nil {
		return
	}
	v.mu.Lock()
	v.vp = normalizeVoiceprintProfile(disk)
	v.mu.Unlock()
}

func (v *VoiceHub) saveVoiceprintLocked() error {
	if v.vpPath == "" {
		return nil
	}
	data, err := json.MarshalIndent(v.vp, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(v.vpPath, data, 0o600)
}

func (v *VoiceHub) voiceEngineHTTPClient() *http.Client {
	return &http.Client{Timeout: 25 * time.Second}
}

func (v *VoiceHub) CheckVoiceEngineHealth(ctx context.Context) VoiceEngineHealth {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.engineURL+"/health", nil)
	if err != nil {
		return VoiceEngineHealth{Reachable: false, SpeakerError: err.Error(), STTError: err.Error()}
	}
	resp, err := v.voiceEngineHTTPClient().Do(req)
	if err != nil {
		return VoiceEngineHealth{
			Reachable:    false,
			SpeakerError: "本地语音引擎未启动或不可达",
			STTError:     "本地语音引擎未启动或不可达",
		}
	}
	defer resp.Body.Close()
	var h VoiceEngineHealth
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32*1024)).Decode(&h); err != nil {
		return VoiceEngineHealth{Reachable: false, SpeakerError: err.Error()}
	}
	h.Reachable = resp.StatusCode == http.StatusOK
	return h
}

func (v *VoiceHub) analyzeAudioWithEngine(ctx context.Context, audioBytes []byte, contentType, mode string) (voiceEngineAnalyzeResult, error) {
	if len(audioBytes) == 0 {
		return voiceEngineAnalyzeResult{}, errors.New("未收到音频数据")
	}
	if contentType == "" {
		contentType = "audio/wav"
	}
	endpoint := fmt.Sprintf("%s/analyze?mode=%s", v.engineURL, url.QueryEscape(mode))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(audioBytes))
	if err != nil {
		return voiceEngineAnalyzeResult{}, err
	}
	req.Header.Set("Content-Type", contentType)
	resp, err := v.voiceEngineHTTPClient().Do(req)
	if err != nil {
		return voiceEngineAnalyzeResult{}, fmt.Errorf("本地声纹与语音识别引擎不可用: %w", err)
	}
	defer resp.Body.Close()
	var out voiceEngineAnalyzeResult
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(&out); err != nil {
		return voiceEngineAnalyzeResult{}, fmt.Errorf("解析语音引擎返回失败: %w", err)
	}
	if resp.StatusCode != http.StatusOK || !out.OK {
		msg := strings.TrimSpace(out.Error)
		if msg == "" {
			msg = fmt.Sprintf("语音引擎返回异常 HTTP %d", resp.StatusCode)
		}
		return out, errors.New(msg)
	}
	return out, nil
}

// EvaluateVoiceprint 使用当前已注册声纹模板计算待检向量的余弦匹配度。
func (v *VoiceHub) EvaluateVoiceprint(embedding []float32) VoiceprintVerifyResult {
	v.mu.Lock()
	profile := v.vp
	samples := append([]VoiceprintSample(nil), v.vp.Samples...)
	centroid := append([]float32(nil), v.vp.Centroid...)
	v.mu.Unlock()

	res := VoiceprintVerifyResult{
		Enrolled:  len(samples) > 0 && len(centroid) > 0,
		Enabled:   profile.Enabled && len(samples) > 0 && len(centroid) > 0,
		Threshold: profile.Threshold,
	}
	if !res.Enrolled {
		res.Verified = true
		return res
	}
	normEmb := l2Normalize(embedding)
	if len(normEmb) == 0 || len(normEmb) != len(centroid) {
		res.Verified = !res.Enabled
		return res
	}

	cScore := cosineSimilarity(normEmb, centroid)
	bestSample := -1.0
	for _, s := range samples {
		if sc := cosineSimilarity(normEmb, s.Embedding); sc > bestSample {
			bestSample = sc
		}
	}
	if bestSample < 0 {
		bestSample = cScore
	}
	// 质心权重 0.45 + 最近样本 0.55：兼顾跨麦克风信道（手机麦 + 蓝牙 HFP 压缩麦混合样本）与抗噪稳定性
	score := 0.45*cScore + 0.55*bestSample
	res.CentroidScore = math.Round(cScore*1000) / 1000
	res.BestSampleScore = math.Round(bestSample*1000) / 1000
	res.Score = math.Round(score*1000) / 1000
	if res.Enabled {
		res.Verified = score >= profile.Threshold
	} else {
		res.Verified = true
	}
	return res
}

// StripWakeWordFromTranscript 匹配并剥离句首自定义唤醒词或复读期间学习到的口音听写变体。
func stripWakeWordFromTranscript(raw string, wakeWords, learned []string) (rest string, matched bool, matchedWord string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, ""
	}
	candidates := make([]string, 0, len(wakeWords)+len(learned))
	candidates = append(candidates, wakeWords...)
	candidates = append(candidates, learned...)
	// 优先匹配更长的短语，避免“总管”抢先吃掉“随身总管”
	for i := 0; i < len(candidates); i++ {
		for j := i + 1; j < len(candidates); j++ {
			if len([]rune(candidates[j])) > len([]rune(candidates[i])) {
				candidates[i], candidates[j] = candidates[j], candidates[i]
			}
		}
	}
	cleanStart := strings.TrimLeft(trimmed, " ，,。！？!?、:：;；“”\"'·-—")
	lowerClean := strings.ToLower(cleanStart)
	for _, w := range candidates {
		wTrim := strings.TrimSpace(w)
		if wTrim == "" {
			continue
		}
		wLower := strings.ToLower(wTrim)
		if strings.HasPrefix(lowerClean, wLower) {
			// 按 rune 长度安全截断
			wRunes := len([]rune(wTrim))
			cRunes := []rune(cleanStart)
			after := ""
			if len(cRunes) > wRunes {
				after = strings.TrimLeft(string(cRunes[wRunes:]), " ，,。！？!?、:：;；“”\"'·-—")
			}
			return strings.TrimSpace(after), true, wTrim
		}
	}
	return trimmed, false, ""
}

// EnrollVoiceprintSample 记录主人的一遍复读声纹样本，录满 3 遍自动启用声纹门控。
func (v *VoiceHub) EnrollVoiceprintSample(ctx context.Context, audioBytes []byte, contentType, phrase, source string) (map[string]any, error) {
	analyzed, err := v.analyzeAudioWithEngine(ctx, audioBytes, contentType, "full")
	if err != nil {
		return nil, err
	}
	if analyzed.TooQuiet || len(analyzed.Embedding) == 0 {
		return map[string]any{
			"ok":         false,
			"tooQuiet":   true,
			"spokenText": "这一遍声音有点轻或太短，请靠近耳机正常音量再复读一遍。",
			"speechRate": v.GetConfig().SpeechRate,
		}, nil
	}
	normEmb := l2Normalize(analyzed.Embedding)
	if len(normEmb) == 0 {
		return nil, errors.New("提取到的声纹向量无效")
	}

	cleanPhrase := strings.TrimSpace(phrase)
	cleanTranscript := strings.Trim(strings.TrimSpace(analyzed.Text), " ，,。！？!?、")

	v.mu.Lock()
	var selfCheck float64
	if len(v.vp.Centroid) == len(normEmb) {
		selfCheck = math.Round(cosineSimilarity(normEmb, v.vp.Centroid)*1000) / 1000
	}
	sample := VoiceprintSample{
		ID:          newShortTaskID("vp"),
		Phrase:      cleanPhrase,
		Transcript:  cleanTranscript,
		Source:      firstNonEmptyString(strings.TrimSpace(source), "headset"),
		DurationSec: analyzed.DurationSec,
		RMS:         analyzed.RMS,
		Embedding:   normEmb,
		CreatedAt:   time.Now().UnixMilli(),
	}
	v.vp.Samples = append(v.vp.Samples, sample)
	if len(v.vp.Samples) > maxVoiceprintSamples {
		v.vp.Samples = v.vp.Samples[len(v.vp.Samples)-maxVoiceprintSamples:]
	}
	if cleanPhrase != "" {
		v.vp.WakeWords = dedupStrings(append(v.vp.WakeWords, cleanPhrase))
	}
	// 短唤醒词听写变体自动纳入别名，提升用户本人触发词识别宽容度
	if cleanTranscript != "" && len([]rune(cleanTranscript)) <= 12 {
		v.vp.LearnedVariants = dedupStrings(append(v.vp.LearnedVariants, cleanTranscript))
	}
	v.vp.Centroid = computeCentroid(v.vp.Samples)
	autoActivated := false
	if len(v.vp.Samples) >= minEnrollSamplesToEnable && !v.vp.Enabled {
		v.vp.Enabled = true
		autoActivated = true
	}
	v.vp.UpdatedAt = time.Now().UnixMilli()
	sampleCount := len(v.vp.Samples)
	enabled := v.vp.Enabled
	threshold := v.vp.Threshold
	saveErr := v.saveVoiceprintLocked()
	cfgRate := v.cfg.SpeechRate
	v.mu.Unlock()

	if saveErr != nil {
		return nil, saveErr
	}

	var spoken string
	switch {
	case sampleCount < minEnrollSamplesToEnable:
		spoken = fmt.Sprintf("第%d遍录好了，清晰度不错，请再复读第%d遍。", sampleCount, sampleCount+1)
	case autoActivated:
		spoken = fmt.Sprintf("第%d遍录好了，你的专属声纹已经生效，建议再复读两遍会更稳。", sampleCount)
	case sampleCount < recommendedEnrollSamples:
		spoken = fmt.Sprintf("第%d遍录好了，自检匹配度百分之%d，再录一遍就圆满完成。", sampleCount, int(math.Round(selfCheck*100)))
	case sampleCount == recommendedEnrollSamples:
		spoken = fmt.Sprintf("第%d遍录好了，声纹建模完成，自检匹配度百分之%d，现在可以直接语音吩咐我了。", sampleCount, int(math.Round(selfCheck*100)))
	default:
		spoken = fmt.Sprintf("已追加第%d条声纹样本，当前匹配度百分之%d。", sampleCount, int(math.Round(selfCheck*100)))
	}

	return map[string]any{
		"ok":                 true,
		"sampleCount":        sampleCount,
		"recommendedSamples": recommendedEnrollSamples,
		"enabled":            enabled,
		"autoActivated":      autoActivated,
		"threshold":          threshold,
		"selfCheckScore":     selfCheck,
		"transcript":         cleanTranscript,
		"durationSec":        analyzed.DurationSec,
		"elapsedMs":          analyzed.ElapsedMs,
		"spokenText":         spoken,
		"speechRate":         cfgRate,
	}, nil
}

// VerifyVoiceprintAudio 对试说音频执行一次完整的声纹匹配 + 文字转写自测。
func (v *VoiceHub) VerifyVoiceprintAudio(ctx context.Context, audioBytes []byte, contentType string) (VoiceprintVerifyResult, error) {
	analyzed, err := v.analyzeAudioWithEngine(ctx, audioBytes, contentType, "full")
	if err != nil {
		return VoiceprintVerifyResult{}, err
	}
	if analyzed.TooQuiet {
		return VoiceprintVerifyResult{
			Verified:   false,
			SpokenText: "刚才声音太轻了，请靠近耳机再试说一句。",
			ElapsedMs:  analyzed.ElapsedMs,
		}, nil
	}
	res := v.EvaluateVoiceprint(analyzed.Embedding)
	res.Transcript = analyzed.Text
	res.ElapsedMs = analyzed.ElapsedMs
	log.Printf("语音声纹自测: verified=%v score=%.3f centroid=%.3f best=%.3f threshold=%.2f dur=%.2fs text=%q",
		res.Verified, res.Score, res.CentroidScore, res.BestSampleScore, res.Threshold, analyzed.DurationSec, analyzed.Text)

	v.mu.Lock()
	wakeWords := append([]string(nil), v.vp.WakeWords...)
	learned := append([]string(nil), v.vp.LearnedVariants...)
	v.mu.Unlock()
	_, wakeMatched, matchedWord := stripWakeWordFromTranscript(analyzed.Text, wakeWords, learned)
	res.WakeWordMatched = wakeMatched
	res.MatchedWord = matchedWord

	pct := int(math.Round(res.Score * 100))
	if !res.Enrolled {
		res.SpokenText = fmt.Sprintf("你还没录入声纹，刚才听写的是：%s。", truncateRunes(analyzed.Text, 24))
	} else if res.Verified {
		res.SpokenText = fmt.Sprintf("声纹验证通过，匹配度百分之%d。", pct)
	} else {
		res.SpokenText = fmt.Sprintf("声纹未通过，匹配度只有百分之%d，低于阈值百分之%d。", pct, int(math.Round(res.Threshold*100)))
	}
	return res, nil
}

// HandleAudioTurn 处理耳机录制的原始音频：声纹验真 + SenseVoice 高精度转写 + 唤醒词剥离 + 单一满血大脑执行。
func (v *VoiceHub) HandleAudioTurn(ctx context.Context, audioBytes []byte, contentType, source string, ackWaitMs int, explicitTrigger, assistantID string) (map[string]any, error) {
	cfg := v.GetConfig()
	useNativeAudio := cfg.NativeAudioMode != "off"
	analyzed, err := v.analyzeAudioWithEngine(ctx, audioBytes, contentType, "full")
	if err != nil {
		return nil, err
	}
	if analyzed.TooQuiet || (!useNativeAudio && strings.TrimSpace(analyzed.Text) == "") {
		return map[string]any{
			"ok":         true,
			"action":     "empty",
			"done":       true,
			"verified":   true,
			"spokenText": "刚才没听清，请再说一遍。",
			"speechRate": cfg.SpeechRate,
			"elapsedMs":  analyzed.ElapsedMs,
		}, nil
	}

	vpRes := v.EvaluateVoiceprint(analyzed.Embedding)
	log.Printf("语音指令声纹校验: verified=%v score=%.3f centroid=%.3f best=%.3f threshold=%.2f dur=%.2fs text=%q",
		vpRes.Verified, vpRes.Score, vpRes.CentroidScore, vpRes.BestSampleScore, vpRes.Threshold, analyzed.DurationSec, analyzed.Text)
	if vpRes.Enabled && !vpRes.Verified {
		return map[string]any{
			"ok":              true,
			"action":          "voiceprint_rejected",
			"done":            true,
			"verified":        false,
			"voiceprintScore": vpRes.Score,
			"threshold":       vpRes.Threshold,
			"transcript":      analyzed.Text,
			"spokenText":      fmt.Sprintf("声纹未匹配，匹配度百分之%d，未执行指令。", int(math.Round(vpRes.Score*100))),
			"speechRate":      cfg.SpeechRate,
			"elapsedMs":       analyzed.ElapsedMs,
		}, nil
	}

	v.mu.Lock()
	wakeWords := append([]string(nil), v.vp.WakeWords...)
	learned := append([]string(nil), v.vp.LearnedVariants...)
	v.mu.Unlock()

	cleanedText, wakeMatched, matchedWord := stripWakeWordFromTranscript(analyzed.Text, wakeWords, learned)
	if wakeMatched && strings.TrimSpace(cleanedText) == "" {
		return map[string]any{
			"ok":              true,
			"action":          "wake_ack",
			"done":            true,
			"verified":        true,
			"voiceprintScore": vpRes.Score,
			"transcript":      analyzed.Text,
			"wakeWordMatched": true,
			"matchedWord":     matchedWord,
			"spokenText":      "在呢，请讲。",
			"speechRate":      cfg.SpeechRate,
			"elapsedMs":       analyzed.ElapsedMs,
		}, nil
	}

	// 开启原声直听时：非毫秒级纯控制短令一律保存短命临时音频交给 Google 多模态大脑直接听原声
	var audioFile string
	if useNativeAudio {
		intent, _ := classifyVoiceIntent(cleanedText, explicitTrigger, cfg.Triggers)
		if intent != "replay" && intent != "status" && intent != "cancel" {
			p, werr := writeTempVoiceAudio(audioBytes, contentType)
			if werr != nil {
				return nil, fmt.Errorf("保存原声临时音频失败: %w", werr)
			}
			audioFile = p
		}
	}

	turnResp, err := v.HandleTurn(ctx, VoiceTurnRequest{
		Text:          cleanedText,
		Trigger:       explicitTrigger,
		AssistantID:   assistantID,
		Source:        firstNonEmptyString(strings.TrimSpace(source), "android-audio"),
		AckWaitMs:     ackWaitMs,
		AudioFilePath: audioFile,
	})
	if err != nil {
		if audioFile != "" {
			_ = os.Remove(audioFile)
		}
		return nil, err
	}
	return map[string]any{
		"ok":              turnResp.OK,
		"action":          turnResp.Action,
		"done":            turnResp.Done,
		"spokenText":      turnResp.SpokenText,
		"speechRate":      turnResp.SpeechRate,
		"assistantId":     turnResp.AssistantID,
		"sessionId":       turnResp.SessionID,
		"taskId":          turnResp.TaskID,
		"taskLabel":       turnResp.TaskLabel,
		"activeCount":     turnResp.ActiveCount,
		"latestSeq":       turnResp.LatestSeq,
		"transcript":      analyzed.Text,
		"cleanedText":     cleanedText,
		"nativeAudio":     audioFile != "",
		"wakeWordMatched": wakeMatched,
		"matchedWord":     matchedWord,
		"verified":        vpRes.Verified,
		"voiceprintScore": vpRes.Score,
		"voiceprintOn":    vpRes.Enabled,
		"sttElapsedMs":    analyzed.ElapsedMs,
	}, nil
}

func (v *VoiceHub) getVoiceprintStatus(ctx context.Context) map[string]any {
	health := v.CheckVoiceEngineHealth(ctx)
	v.mu.Lock()
	samples := make([]VoiceprintSampleMeta, 0, len(v.vp.Samples))
	for _, s := range v.vp.Samples {
		samples = append(samples, VoiceprintSampleMeta{
			ID:          s.ID,
			Phrase:      s.Phrase,
			Transcript:  s.Transcript,
			Source:      s.Source,
			DurationSec: s.DurationSec,
			RMS:         s.RMS,
			CreatedAt:   s.CreatedAt,
		})
	}
	out := map[string]any{
		"ok":                 true,
		"engine":             health,
		"enrolled":           len(v.vp.Samples) > 0 && len(v.vp.Centroid) > 0,
		"enabled":            v.vp.Enabled,
		"threshold":          v.vp.Threshold,
		"ownerName":          v.vp.OwnerName,
		"wakeWords":          append([]string(nil), v.vp.WakeWords...),
		"learnedVariants":    append([]string(nil), v.vp.LearnedVariants...),
		"sampleCount":        len(v.vp.Samples),
		"recommendedSamples": recommendedEnrollSamples,
		"minSamples":         minEnrollSamplesToEnable,
		"samples":            samples,
		"updatedAt":          v.vp.UpdatedAt,
	}
	v.mu.Unlock()
	return out
}

func (v *VoiceHub) registerBiometricRoutes(mux *http.ServeMux, auth *AuthManager) {
	mux.HandleFunc("GET /hub/api/voice/voiceprint", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, v.getVoiceprintStatus(r.Context()))
	}))

	mux.HandleFunc("PUT /hub/api/voice/voiceprint", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Enabled   *bool    `json:"enabled"`
			Threshold *float64 `json:"threshold"`
			OwnerName *string  `json:"ownerName"`
			WakeWords []string `json:"wakeWords"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "声纹配置 JSON 格式错误"})
			return
		}
		v.mu.Lock()
		if in.Enabled != nil {
			v.vp.Enabled = *in.Enabled && len(v.vp.Samples) > 0
		}
		if in.Threshold != nil && *in.Threshold >= 0.30 && *in.Threshold <= 0.90 {
			v.vp.Threshold = math.Round(*in.Threshold*1000) / 1000
		}
		if in.OwnerName != nil && strings.TrimSpace(*in.OwnerName) != "" {
			v.vp.OwnerName = strings.TrimSpace(*in.OwnerName)
		}
		if len(in.WakeWords) > 0 {
			v.vp.WakeWords = dedupStrings(in.WakeWords)
		}
		v.vp.UpdatedAt = time.Now().UnixMilli()
		v.vp = normalizeVoiceprintProfile(v.vp)
		err := v.saveVoiceprintLocked()
		v.mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, v.getVoiceprintStatus(r.Context()))
	}))

	mux.HandleFunc("DELETE /hub/api/voice/voiceprint", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		v.mu.Lock()
		wakeWords := append([]string(nil), v.vp.WakeWords...)
		v.vp = defaultVoiceprintProfile()
		if len(wakeWords) > 0 {
			v.vp.WakeWords = wakeWords
		}
		v.vp.UpdatedAt = time.Now().UnixMilli()
		err := v.saveVoiceprintLocked()
		v.mu.Unlock()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": true})
	}))

	mux.HandleFunc("POST /hub/api/voice/voiceprint/enroll", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxAudioTurnBytes))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取录音数据失败"})
			return
		}
		res, err := v.EnrollVoiceprintSample(
			r.Context(),
			raw,
			r.Header.Get("Content-Type"),
			r.URL.Query().Get("phrase"),
			r.URL.Query().Get("source"),
		)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("POST /hub/api/voice/voiceprint/verify", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxAudioTurnBytes))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取录音数据失败"})
			return
		}
		res, err := v.VerifyVoiceprintAudio(r.Context(), raw, r.Header.Get("Content-Type"))
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("POST /hub/api/voice/audio-turn", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxAudioTurnBytes))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "读取音频数据失败"})
			return
		}
		ackWaitMs := 0
		if q := strings.TrimSpace(r.URL.Query().Get("ackWaitMs")); q != "" {
			fmt.Sscanf(q, "%d", &ackWaitMs)
		}
		res, err := v.HandleAudioTurn(
			r.Context(),
			raw,
			r.Header.Get("Content-Type"),
			r.URL.Query().Get("source"),
			ackWaitMs,
			r.URL.Query().Get("trigger"),
			r.URL.Query().Get("assistantId"),
		)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	// 神经网络真人级语音合成代理（透传给本机 link-voice-engine /tts，返回 24kHz MP3）
	mux.HandleFunc("POST /hub/api/voice/tts", auth.RequireAuth(func(w http.ResponseWriter, r *http.Request) {
		var reqBody struct {
			Text  string  `json:"text"`
			Voice string  `json:"voice"`
			Rate  float64 `json:"rate"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32*1024)).Decode(&reqBody); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "TTS 请求 JSON 格式错误"})
			return
		}
		reqBody.Text = strings.TrimSpace(reqBody.Text)
		if reqBody.Text == "" {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "播报文本不能为空"})
			return
		}
		cfg := v.GetConfig()
		if reqBody.Rate <= 0.1 {
			reqBody.Rate = cfg.SpeechRate
		}
		if strings.TrimSpace(reqBody.Voice) == "" {
			reqBody.Voice = "zh-CN-XiaoxiaoNeural"
		}
		payload, _ := json.Marshal(reqBody)
		upReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, v.engineURL+"/tts", bytes.NewReader(payload))
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		upReq.Header.Set("Content-Type", "application/json; charset=utf-8")
		upResp, err := v.voiceEngineHTTPClient().Do(upReq)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "本地神经网络 TTS 引擎不可达"})
			return
		}
		defer upResp.Body.Close()
		audioBytes, err := io.ReadAll(io.LimitReader(upResp.Body, 4*1024*1024))
		if err != nil || upResp.StatusCode != http.StatusOK || len(audioBytes) == 0 {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": "神经网络语音合成失败"})
			return
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(audioBytes)
	}))
}
