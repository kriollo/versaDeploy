// Package notify posts events to the webhook of deploy.yml's notifications block.
package notify

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"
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
