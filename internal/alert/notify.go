package alert

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// Event is one notification: an alert firing, repeating or resolving (or
// a test message).
type Event struct {
	ID       int64     `json:"id"` // alert_events id (0 for tests)
	OrgID    int64     `json:"org_id"`
	RuleID   int64     `json:"rule_id"`
	RuleName string    `json:"rule"`
	Severity string    `json:"severity"`
	Kind     string    `json:"event"` // firing, resolved, reminder, test
	Instance string    `json:"instance"`
	Summary  string    `json:"summary"`
	Value    float64   `json:"value"`
	At       time.Time `json:"at"`
	Since    time.Time `json:"since"` // when the alert started firing
	URL      string    `json:"url,omitempty"`
}

// Title is a one-line headline.
func (e Event) Title() string {
	switch e.Kind {
	case "resolved":
		return fmt.Sprintf("✅ RESOLVED: %s", e.RuleName)
	case "reminder":
		return fmt.Sprintf("🔁 STILL FIRING [%s]: %s", e.Severity, e.RuleName)
	case "test":
		return "🔔 Ulmetry test notification"
	}
	icon := "🔴"
	if e.Severity == "warning" {
		icon = "🟠"
	}
	return fmt.Sprintf("%s FIRING [%s]: %s", icon, e.Severity, e.RuleName)
}

// Text is the plain-text body.
func (e Event) Text() string {
	var b strings.Builder
	b.WriteString(e.Title())
	b.WriteString("\n")
	if e.Summary != "" {
		b.WriteString(e.Summary + "\n")
	}
	switch e.Kind {
	case "resolved":
		if !e.Since.IsZero() {
			fmt.Fprintf(&b, "Was firing for %s.\n", e.At.Sub(e.Since).Round(time.Second))
		}
	case "reminder":
		fmt.Fprintf(&b, "Firing since %s (%s).\n", e.Since.UTC().Format("2006-01-02 15:04 MST"), e.At.Sub(e.Since).Round(time.Minute))
	case "test":
		b.WriteString("If you can read this, the channel works.\n")
	}
	if e.URL != "" {
		b.WriteString(e.URL + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// SMTPConfig is the server's outgoing mail settings (from env vars).
type SMTPConfig struct {
	Host string
	Port int
	User string
	Pass string
	From string
}

// Enabled reports whether email can be sent.
func (s SMTPConfig) Enabled() bool { return s.Host != "" && s.From != "" }

// senders bundles what the notifiers need; fields are overridable in tests.
type senders struct {
	client      *http.Client
	telegramAPI string // https://api.telegram.org
	smtp        SMTPConfig
	sendMail    func(addr string, a smtp.Auth, from string, to []string, msg []byte) error
}

func (s *senders) send(ctx context.Context, kind string, cfg ChannelConfig, e Event) error {
	switch kind {
	case "telegram":
		return s.postJSON(ctx, s.telegramAPI+"/bot"+cfg.BotToken+"/sendMessage",
			map[string]any{"chat_id": cfg.ChatID, "text": e.Text(), "disable_web_page_preview": true}, nil)
	case "slack":
		return s.postJSON(ctx, cfg.WebhookURL, map[string]any{"text": e.Text()}, nil)
	case "discord":
		return s.postJSON(ctx, cfg.WebhookURL, map[string]any{"content": truncate(e.Text(), 1900)}, nil)
	case "webhook":
		body, _ := json.Marshal(e)
		mac := hmac.New(sha256.New, []byte(cfg.Secret))
		mac.Write(body)
		sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		return s.post(ctx, cfg.URL, body, map[string]string{"X-Ulmetry-Signature": sig, "X-Ulmetry-Event": e.Kind})
	case "email":
		return s.email(cfg.To, e)
	}
	return fmt.Errorf("unknown channel kind %q", kind)
}

func (s *senders) postJSON(ctx context.Context, url string, v any, headers map[string]string) error {
	body, _ := json.Marshal(v)
	return s.post(ctx, url, body, headers)
}

func (s *senders) post(ctx context.Context, url string, body []byte, headers map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Ulmetry-Alerts")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		// Don't echo the URL: webhook URLs and bot tokens are secrets.
		var ue interface{ Unwrap() error }
		if errors.As(err, &ue) {
			return fmt.Errorf("request failed: %v", ue.Unwrap())
		}
		return errors.New("request failed")
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

func (s *senders) email(to []string, e Event) error {
	return s.text(to, e.Title(), e.Text())
}

// Send emails a plain-text message (account emails use it: verification,
// password reset, invites).
func (c SMTPConfig) Send(to []string, subject, text string) error {
	s := senders{smtp: c, sendMail: smtp.SendMail}
	return s.text(to, subject, text)
}

func (s *senders) text(to []string, subject, text string) error {
	if !s.smtp.Enabled() {
		return errors.New("email is not configured on this server (set ULM_SMTP_HOST and ULM_SMTP_FROM)")
	}
	var msg bytes.Buffer
	fmt.Fprintf(&msg, "From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: %s\r\nMIME-Version: 1.0\r\n",
		s.smtp.From, strings.Join(to, ", "), mimeHeader(subject), time.Now().Format(time.RFC1123Z))
	msg.WriteString("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: 8bit\r\n\r\n")
	msg.WriteString(strings.ReplaceAll(text, "\n", "\r\n") + "\r\n")

	addr := net.JoinHostPort(s.smtp.Host, strconv.Itoa(s.smtp.Port))
	var auth smtp.Auth
	if s.smtp.User != "" {
		auth = smtp.PlainAuth("", s.smtp.User, s.smtp.Pass, s.smtp.Host)
	}
	if s.smtp.Port == 465 { // implicit TLS ("SMTPS")
		return sendMailTLS(addr, s.smtp.Host, auth, s.smtp.From, to, msg.Bytes())
	}
	// smtp.SendMail upgrades to TLS with STARTTLS when the server offers it.
	return s.sendMail(addr, auth, s.smtp.From, to, msg.Bytes())
}

func sendMailTLS(addr, host string, auth smtp.Auth, from string, to []string, msg []byte) error {
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", addr, &tls.Config{ServerName: host})
	if err != nil {
		return err
	}
	c, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer c.Close()
	if auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, r := range to {
		if err := c.Rcpt(r); err != nil {
			return err
		}
	}
	w, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := w.Write(msg); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return c.Quit()
}

// mimeHeader encodes a header with non-ASCII text (emoji) per RFC 2047.
func mimeHeader(s string) string {
	for _, r := range s {
		if r > 127 {
			return "=?utf-8?b?" + base64Std(s) + "?="
		}
	}
	return s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
