// Package notify exposes only the public event fields to notification providers.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
)

type Event struct {
	Event     string `json:"event"`
	ActionID  string `json:"action_id"`
	Type      string `json:"type"`
	ReviewURL string `json:"review_url"`
	ExpiresAt string `json:"expires_at"`
}

var client = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// Never return transport errors, which may contain the secret URL.
func Send(ctx context.Context, target string, event Event, sequence int) (bool, string) {
	body, err := json.Marshal(event)
	if err != nil {
		return false, ""
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return false, ""
	}
	seq := strconv.Itoa(sequence)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("AwaitOK-Version", "1")
	req.Header.Set("AwaitOK-Event-ID", event.ActionID+"."+seq)
	req.Header.Set("AwaitOK-Sequence", seq)
	resp, err := client.Do(req)
	if err != nil {
		return false, ""
	}
	defer resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300, resp.Header.Get("Retry-After")
}
