package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// MailerStatus 描述云端自动邮件推送通道的运行状态（供前端展示）
type MailerStatus struct {
	Enabled    bool   `json:"enabled"`
	To         string `json:"to,omitempty"`
	LastSentAt int64  `json:"lastSentAt,omitempty"`
	LastError  string `json:"lastError,omitempty"`
}

// NoticeMailer 负责将 Link Hub 新建通知自动推送到 Microsoft Graph 邮箱
type NoticeMailer struct {
	enabled    bool
	to         string
	pythonBin  string
	scriptPath string
	publicURL  string

	// sendFn 供单元测试注入，生产环境走 pythonBin + scriptPath
	sendFn func(ctx context.Context, subject, htmlBody string) error

	sendMu     sync.Mutex
	statMu     sync.RWMutex
	lastSentAt int64
	lastError  string
}

// NewNoticeMailerFromEnv 从环境变量初始化云端通知邮件发送器
func NewNoticeMailerFromEnv() *NoticeMailer {
	rawEn := strings.ToLower(strings.TrimSpace(os.Getenv("AGENTHUB_MAIL_ENABLED")))
	enabled := rawEn == "1" || rawEn == "true" || rawEn == "yes"
	pyBin := strings.TrimSpace(os.Getenv("AGENTHUB_MAIL_PYTHON"))
	if pyBin == "" {
		pyBin = "/opt/remote-agent-hub/mail-venv/bin/python3"
	}
	scriptPath := strings.TrimSpace(os.Getenv("AGENTHUB_MAIL_SCRIPT"))
	if scriptPath == "" {
		scriptPath = "/opt/remote-agent-hub/bin/link-graph-mail.py"
	}
	to := strings.TrimSpace(os.Getenv("AGENTHUB_MAIL_TO"))
	if to == "" {
		to = strings.TrimSpace(os.Getenv("AGENTHUB_MAIL_USER"))
	}
	publicURL := strings.TrimRight(strings.TrimSpace(os.Getenv("AGENTHUB_PUBLIC_URL")), "/")

	return &NoticeMailer{
		enabled:    enabled,
		to:         to,
		pythonBin:  pyBin,
		scriptPath: scriptPath,
		publicURL:  publicURL,
	}
}

func (m *NoticeMailer) Enabled() bool {
	if m == nil {
		return false
	}
	return m.enabled
}

func (m *NoticeMailer) Status() MailerStatus {
	if m == nil {
		return MailerStatus{}
	}
	m.statMu.RLock()
	defer m.statMu.RUnlock()
	return MailerStatus{
		Enabled:    m.enabled,
		To:         m.to,
		LastSentAt: m.lastSentAt,
		LastError:  m.lastError,
	}
}

// SendNotice 将一条通知格式化为简洁移动端友好 HTML 邮件并发送
func (m *NoticeMailer) SendNotice(ctx context.Context, item TodoItem) error {
	if m == nil || !m.enabled {
		return errors.New("云端邮件推送未启用")
	}
	subject, body := buildNoticeEmail(item, m.publicURL)
	err := m.send(ctx, subject, body)
	m.recordResult(err)
	return err
}

// SendTest 发送一封测试通知邮件以验证云端通道
func (m *NoticeMailer) SendTest(ctx context.Context) error {
	if m == nil || !m.enabled {
		return errors.New("云端邮件推送未启用")
	}
	now := time.Now().UnixMilli()
	sample := TodoItem{
		Kind:      "notice",
		Title:     "云端邮件推送测试",
		Detail:    "这是一封由 Link Hub 服务端主动发出的测试邮件。以后所有新通知都会自动同步到你的邮箱，方便手机及时提醒。",
		Priority:  "info",
		Source:    "手动测试",
		CreatedAt: now,
		UpdatedAt: now,
	}
	return m.SendNotice(ctx, sample)
}

func (m *NoticeMailer) recordResult(err error) {
	m.statMu.Lock()
	defer m.statMu.Unlock()
	if err != nil {
		m.lastError = err.Error()
	} else {
		m.lastSentAt = time.Now().UnixMilli()
		m.lastError = ""
	}
}

func (m *NoticeMailer) send(ctx context.Context, subject, htmlBody string) error {
	m.sendMu.Lock()
	defer m.sendMu.Unlock()

	if m.sendFn != nil {
		return m.sendFn(ctx, subject, htmlBody)
	}
	if _, err := os.Stat(m.scriptPath); err != nil {
		return fmt.Errorf("未找到邮件发送脚本 %s", m.scriptPath)
	}

	runCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()

	payload := map[string]any{
		"subject":         subject,
		"body":            htmlBody,
		"bodyType":        "Html",
		"saveToSentItems": false,
	}
	if m.to != "" {
		payload["to"] = []string{m.to}
	}
	rawIn, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	cmd := exec.CommandContext(runCtx, m.pythonBin, m.scriptPath, "send")
	cmd.Stdin = bytes.NewReader(rawIn)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	runErr := cmd.Run()
	var parsed struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &parsed)
	if runErr != nil || !parsed.OK {
		msg := strings.TrimSpace(parsed.Error)
		if msg == "" {
			msg = strings.TrimSpace(stderr.String())
		}
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg == "" && runErr != nil {
			msg = runErr.Error()
		}
		if len([]rune(msg)) > 260 {
			msg = string([]rune(msg)[:260]) + "…"
		}
		log.Printf("[mailer] 发送通知邮件失败 subject=%q err=%s", subject, msg)
		return errors.New(msg)
	}
	log.Printf("[mailer] 通知邮件已提交 Graph subject=%q to=%s", subject, m.to)
	return nil
}

func buildNoticeEmail(item TodoItem, publicURL string) (string, string) {
	prefix := "[Link 通知]"
	accent := "#2563eb"
	badge := "通知"
	switch item.Priority {
	case "urgent":
		prefix = "[紧急通知]"
		accent = "#dc2626"
		badge = "紧急"
	case "warn":
		prefix = "[重要提醒]"
		accent = "#d97706"
		badge = "重要"
	}

	subject := fmt.Sprintf("%s %s", prefix, strings.TrimSpace(item.Title))

	loc := time.FixedZone("CST", 8*3600)
	ts := time.Now().In(loc)
	if item.CreatedAt > 0 {
		ts = time.UnixMilli(item.CreatedAt).In(loc)
	}
	timeStr := ts.Format("2006-01-02 15:04")

	metaParts := []string{timeStr}
	if s := strings.TrimSpace(item.Source); s != "" {
		metaParts = append(metaParts, s)
	}
	metaLine := html.EscapeString(strings.Join(metaParts, " · "))

	detailHTML := ""
	if d := strings.TrimSpace(item.Detail); d != "" {
		escaped := html.EscapeString(d)
		escaped = strings.ReplaceAll(escaped, "\r\n", "\n")
		escaped = strings.ReplaceAll(escaped, "\n", "<br/>")
		detailHTML = fmt.Sprintf(
			`<div style="margin-top:14px;font-size:14px;line-height:1.65;color:#1f2937;word-break:break-word;">%s</div>`,
			escaped,
		)
	}

	linkHTML := ""
	if publicURL != "" {
		linkHTML = fmt.Sprintf(
			`<div style="margin-top:18px;"><a href="%s" style="display:inline-block;padding:7px 14px;border-radius:6px;background:%s;color:#ffffff;text-decoration:none;font-size:13px;font-weight:500;">打开 Link Hub 查看</a></div>`,
			html.EscapeString(publicURL),
			accent,
		)
	}

	body := fmt.Sprintf(
		`<div style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,'PingFang SC','Microsoft YaHei',sans-serif;max-width:600px;margin:0 auto;padding:16px;color:#111827;">`+
			`<div style="border:1px solid #e5e7eb;border-top:3px solid %s;border-radius:10px;padding:18px 20px;background:#ffffff;">`+
			`<div style="font-size:12px;color:%s;font-weight:600;letter-spacing:0.3px;">Link Hub · %s</div>`+
			`<h2 style="margin:6px 0 0;font-size:17px;line-height:1.4;color:#111827;">%s</h2>`+
			`<div style="margin-top:6px;font-size:12px;color:#6b7280;">%s</div>`+
			`%s%s`+
			`</div>`+
			`</div>`,
		accent,
		accent,
		badge,
		html.EscapeString(item.Title),
		metaLine,
		detailHTML,
		linkHTML,
	)
	return subject, body
}
