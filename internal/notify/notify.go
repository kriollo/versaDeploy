// Package notify sends events to the webhook and the mail addresses of deploy.yml's
// notifications block.
package notify

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/user/versaDeploy/internal/config"
)

// Send posts text to a Slack, Teams, Discord or Telegram webhook, with extra as
// additional fields. The error never holds the URL: it carries the webhook's token.
func Send(webhookURL, chatID, text string, extra map[string]any) error {
	payload := map[string]any{}
	for k, v := range extra {
		payload[k] = v
	}
	// "text" is rendered by Slack and Teams webhooks, "content" by Discord, Telegram.
	// Telegram's limit is 4096, Discord's 2000 for content
	payload["text"], payload["content"] = cut(text, 3900), cut(text, 1900)
	if chatID != "" { // Telegram sendMessage; other fields are ignored there
		payload["chat_id"] = chatID
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	// No redirects: the payload (with remote error output) goes only to the URL configured.
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Post(webhookURL, "application/json", bytes.NewReader(body))
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("the webhook answered %d", resp.StatusCode)
	}
	return nil
}

func cut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// Mail sends text by SMTP: TLS from the start on port 465, STARTTLS otherwise. The
// password is never sent in clear (net/smtp refuses), except to localhost.
func Mail(e *config.EmailConfig, text string) error {
	if err := e.Validate(); err != nil {
		return err
	}
	from, err := mail.ParseAddress(e.From)
	if err != nil {
		return err
	}
	var to []string
	for _, a := range e.To {
		p, err := mail.ParseAddress(a)
		if err != nil {
			return err
		}
		to = append(to, p.Address)
	}
	subject, _, _ := strings.Cut(text, "\n")
	var msg bytes.Buffer
	for _, h := range [][2]string{{"From", from.String()}, {"To", strings.Join(to, ", ")}, {"Subject", mime.QEncoding.Encode("utf-8", cut(subject, 150))},
		{"Date", time.Now().Format(time.RFC1123Z)}, {"Message-ID", fmt.Sprintf("<%d.versa@%s>", time.Now().UnixNano(), from.Address[strings.LastIndexByte(from.Address, '@')+1:])},
		{"MIME-Version", "1.0"}, {"Content-Type", "text/plain; charset=utf-8"}, {"Content-Transfer-Encoding", "quoted-printable"}, {"Auto-Submitted", "auto-generated"}} {
		fmt.Fprintf(&msg, "%s: %s\r\n", h[0], h[1])
	}
	msg.WriteString("\r\n")
	q := quotedprintable.NewWriter(&msg)
	_, _ = io.WriteString(q, text+"\n\n-- \nversaDeploy\n") // to a buffer
	_ = q.Close()

	addr := net.JoinHostPort(e.Host, strconv.Itoa(e.Port))
	tc := &tls.Config{ServerName: e.Host, MinVersion: tls.VersionTLS12}
	d := &net.Dialer{Timeout: 15 * time.Second}
	var conn net.Conn
	if e.Port == 465 {
		conn, err = tls.DialWithDialer(d, "tcp", addr, tc)
	} else {
		conn, err = d.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	c, err := smtp.NewClient(conn, e.Host)
	if err != nil {
		return fmt.Errorf("mail: %w", err)
	}
	steps := []func() error{
		func() error {
			if e.Port == 465 {
				return nil
			}
			if ok, _ := c.Extension("STARTTLS"); ok {
				return c.StartTLS(tc)
			}
			if ip := net.ParseIP(e.Host); e.Host == "localhost" || ip != nil && ip.IsLoopback() {
				return nil // the server's own mail service
			}
			return errors.New("the server doesn't offer STARTTLS: the message would travel in clear (use port 465 or 587)")
		},
		func() error {
			if e.User == "" {
				return nil
			}
			return c.Auth(smtp.PlainAuth("", e.User, e.Password, e.Host))
		},
		func() error { return c.Mail(from.Address) },
		func() error {
			for _, a := range to {
				if err := c.Rcpt(a); err != nil {
					return err
				}
			}
			return nil
		},
		func() error {
			w, err := c.Data()
			if err != nil {
				return err
			}
			if _, err := w.Write(msg.Bytes()); err != nil {
				return err
			}
			return w.Close()
		},
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return fmt.Errorf("mail: %w", err)
		}
	}
	_ = c.Quit() // already accepted
	return nil
}
