// Package alerts raises alerts (stored for the dashboard) and delivers them to
// email, ntfy, Pushover and Discord.
package alerts

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Message is what a notifier delivers.
type Message struct {
	Type  string
	Title string
	Body  string
	TS    time.Time
}

type Notifier interface {
	Name() string
	Send(ctx context.Context, m Message) error
}

// Channel names, used in routing and the settings API.
const (
	ChanEmail    = "email"
	ChanNtfy     = "ntfy"
	ChanPushover = "pushover"
	ChanDiscord  = "discord"
)

var Channels = []string{ChanEmail, ChanNtfy, ChanPushover, ChanDiscord}

type EmailConfig struct {
	Enabled  bool     `json:"enabled"`
	Host     string   `json:"host"`
	Port     int      `json:"port"` // 465 = implicit TLS, anything else = STARTTLS (required)
	Username string   `json:"username"`
	Password string   `json:"password"`
	From     string   `json:"from"`
	To       []string `json:"to"`
	// AllowTLS12 permits TLS 1.2 for mail servers without TLS 1.3.
	AllowTLS12 bool `json:"allow_tls12"`
}

type NtfyConfig struct {
	Enabled bool   `json:"enabled"`
	Server  string `json:"server"` // default https://ntfy.sh
	Topic   string `json:"topic"`
	Token   string `json:"token"`
}

type PushoverConfig struct {
	Enabled  bool   `json:"enabled"`
	AppToken string `json:"app_token"`
	UserKey  string `json:"user_key"`
}

type DiscordConfig struct {
	Enabled    bool   `json:"enabled"`
	WebhookURL string `json:"webhook_url"`
}

var httpClient = &http.Client{Timeout: 15 * time.Second}

func postCheck(req *http.Request) error {
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return nil
}

// ---- ntfy ----

type ntfy struct{ c NtfyConfig }

func (n ntfy) Name() string { return ChanNtfy }

func (n ntfy) Send(ctx context.Context, m Message) error {
	server := strings.TrimRight(n.c.Server, "/")
	if server == "" {
		server = "https://ntfy.sh"
	}
	if n.c.Topic == "" {
		return fmt.Errorf("ntfy topic is not set")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server+"/"+url.PathEscape(n.c.Topic), strings.NewReader(m.Body))
	if err != nil {
		return err
	}
	req.Header.Set("Title", headerSafe(m.Title))
	req.Header.Set("Tags", tagFor(m.Type))
	if n.c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+n.c.Token)
	}
	return postCheck(req)
}

func tagFor(t string) string {
	switch t {
	case TypeBlocked:
		return "no_entry"
	case TypeNewDevice:
		return "new"
	case TypeUpstreamDown, TypeDisk:
		return "warning"
	}
	return "bell"
}

// ---- Pushover ----

type pushover struct{ c PushoverConfig }

func (p pushover) Name() string { return ChanPushover }

func (p pushover) Send(ctx context.Context, m Message) error {
	form := url.Values{"token": {p.c.AppToken}, "user": {p.c.UserKey}, "title": {truncate(m.Title, 250)}, "message": {truncate(m.Body, 1024)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.pushover.net/1/messages.json", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return postCheck(req)
}

// ---- Discord ----

type discord struct{ c DiscordConfig }

func (d discord) Name() string { return ChanDiscord }

func (d discord) Send(ctx context.Context, m Message) error {
	u, err := url.Parse(d.c.WebhookURL)
	if err != nil || u.Scheme != "https" {
		return fmt.Errorf("discord webhook must be an https URL")
	}
	body, _ := json.Marshal(map[string]any{
		"content": truncate("**"+m.Title+"**\n"+m.Body, 1900),
		// Device names come from the network; never let them ping anyone.
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.c.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return postCheck(req)
}

// ---- email ----

type email struct{ c EmailConfig }

func (e email) Name() string { return ChanEmail }

func (e email) Send(ctx context.Context, m Message) error {
	c := e.c
	if c.Host == "" || c.From == "" || len(c.To) == 0 {
		return fmt.Errorf("email host, from and to are required")
	}
	port := c.Port
	if port == 0 {
		port = 587
	}
	minVer := uint16(tls.VersionTLS13)
	if c.AllowTLS12 {
		minVer = tls.VersionTLS12
	}
	tlsCfg := &tls.Config{ServerName: c.Host, MinVersion: minVer}
	addr := net.JoinHostPort(c.Host, strconv.Itoa(port))
	dialer := &net.Dialer{Timeout: 15 * time.Second}

	var conn net.Conn
	var err error
	if port == 465 {
		conn, err = (&tls.Dialer{NetDialer: dialer, Config: tlsCfg}).DialContext(ctx, "tcp", addr)
	} else {
		conn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return err
	}
	if dl, ok := ctx.Deadline(); ok {
		conn.SetDeadline(dl)
	} else {
		conn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	cl, err := smtp.NewClient(conn, c.Host)
	if err != nil {
		conn.Close()
		return err
	}
	defer cl.Close()
	if port != 465 {
		if ok, _ := cl.Extension("STARTTLS"); !ok {
			return fmt.Errorf("%s does not offer STARTTLS; refusing to send the password in clear text", c.Host)
		}
		if err := cl.StartTLS(tlsCfg); err != nil {
			return err
		}
	}
	if c.Username != "" {
		if err := cl.Auth(smtp.PlainAuth("", c.Username, c.Password, c.Host)); err != nil {
			return err
		}
	}
	if err := cl.Mail(c.From); err != nil {
		return err
	}
	for _, to := range c.To {
		if err := cl.Rcpt(strings.TrimSpace(to)); err != nil {
			return err
		}
	}
	w, err := cl.Data()
	if err != nil {
		return err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", headerSafe(c.From))
	fmt.Fprintf(&b, "To: %s\r\n", headerSafe(strings.Join(c.To, ", ")))
	fmt.Fprintf(&b, "Subject: [krushnet] %s\r\n", headerSafe(m.Title))
	fmt.Fprintf(&b, "Date: %s\r\n", m.TS.Format(time.RFC1123Z))
	b.WriteString("MIME-Version: 1.0\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n")
	b.WriteString(strings.ReplaceAll(m.Body, "\n", "\r\n"))
	b.WriteString("\r\n")
	if _, err := io.WriteString(w, b.String()); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	return cl.Quit()
}

// headerSafe strips CR/LF so values cannot inject extra headers.
func headerSafe(s string) string {
	return strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
