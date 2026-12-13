package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var discordID = regexp.MustCompile(`^[0-9]{1,20}$`)

type DiscordResult struct {
	MessageID  string
	RetryAfter string
	RateLimit  time.Duration
	Deleted    bool
}

func Discord(ctx context.Context, target string, event Event, template, message string) DiscordResult {
	if strings.TrimSpace(template) == "" {
		template = "{{.Event}} · {{.Type}} · {{.ReviewURL}}"
	}
	content := strings.NewReplacer("{{.Event}}", event.Event, "{{.Type}}", event.Type, "{{.ActionID}}", event.ActionID, "{{.ExpiresAt}}", event.ExpiresAt, "{{.ReviewURL}}", event.ReviewURL).Replace(template)
	if runes := []rune(content); len(runes) > 2000 {
		content = string(runes[:2000])
	}
	body, _ := json.Marshal(map[string]any{"content": content, "flags": 4, "allowed_mentions": map[string]any{"parse": []string{}}})
	u, err := url.Parse(target)
	if err != nil {
		return DiscordResult{}
	}
	q := u.Query()
	method := http.MethodPost
	if message == "" {
		q.Set("wait", "true")
	} else {
		method = http.MethodPatch
		u = u.JoinPath("messages", message)
		q.Del("wait")
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return DiscordResult{}
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return DiscordResult{}
	}
	defer resp.Body.Close()
	var reply struct {
		ID         string
		Code       int
		RetryAfter float64 `json:"retry_after"`
	}
	result := DiscordResult{RetryAfter: resp.Header.Get("Retry-After")}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply) == nil {
		if resp.StatusCode == 200 && discordID.MatchString(reply.ID) && (message == "" || reply.ID == message) {
			return DiscordResult{MessageID: reply.ID}
		}
		if resp.StatusCode == 429 && reply.RetryAfter > 0 {
			result.RateLimit = time.Duration(min(reply.RetryAfter, float64(math.MaxInt64/int64(time.Second))) * float64(time.Second))
		}
		// A missing webhook or proxy 404 does not establish message deletion.
		if message != "" && resp.StatusCode == 404 && reply.Code == 10008 {
			return DiscordResult{Deleted: true}
		}
	}
	return result
}
