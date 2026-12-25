package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// ResultAccess permits one outcome for one execution. Never log the token.
type ResultAccess struct {
	Token   string `json:"-"`
	Expires int64
}

var resultToken = regexp.MustCompile("^akr_[A-Za-z0-9_-]{43}$")

func (g ResultAccess) valid(now int64) bool {
	return resultToken.MatchString(g.Token) && g.Expires > now && g.Expires <= now+86400
}

// ValidOutcome reports whether an executor may report this result.
func ValidOutcome(s string) bool {
	return s == "succeeded" || s == "failed" || s == "hard_fail" || s == "soft_fail"
}

// MaxResultMessage limits an executor's note in characters.
const MaxResultMessage = 1000

// ResultMessage normalizes a note for the reviewer. It drops control
// characters and shortens long text, so a verbose error never costs the result.
func ResultMessage(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s))
	if chars := []rune(s); len(chars) > MaxResultMessage {
		s = string(chars[:MaxResultMessage-1]) + "…"
	}
	return s
}

// The optional message explains the outcome to people reading History.
func resultBody(outcome string, message []string) map[string]string {
	body := map[string]string{"outcome": outcome}
	if note := ResultMessage(strings.Join(message, "\n")); note != "" {
		body["message"] = note
	}
	return body
}

// NewBearerResultRequest uses a locally configured HTTPS callback URL.
// Use a client with redirects disabled. Never put secrets in the message.
func (e Envelope) NewBearerResultRequest(ctx context.Context, target, outcome string, now time.Time, message ...string) (*http.Request, error) {
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" || u.User != nil || e.ConnectionID == "" || target != "https://"+u.Host+"/v1/results/"+e.ConnectionID || !executionID.MatchString(e.ExecutionID) || !e.ResultAccess.valid(now.Unix()) || !ValidOutcome(outcome) {
		return nil, invalid
	}
	raw, err := json.Marshal(resultBody(outcome, message))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.ResultAccess.Token)
	req.Header.Set(executionHeader, e.ExecutionID)
	return req, nil
}

// NewResultRequest signs the outcome of one execution independently of the
// transport acknowledgement. Use the executor key and a locally pinned URL.
func (s Signer) NewResultRequest(ctx context.Context, target string, original Envelope, outcome string, now time.Time, message ...string) (*http.Request, error) {
	if !executionID.MatchString(original.ExecutionID) || !ValidOutcome(outcome) || original.ActionID == "" || original.Revision < 1 || original.ConnectionID == "" || original.ConfigSHA256 == "" {
		return nil, invalid
	}
	payload, _ := json.Marshal(outcome)
	if body := resultBody(outcome, message); body["message"] != "" {
		payload, _ = json.Marshal(body)
	}
	result := Envelope{Type: "awaitok.result.v1", ActionID: original.ActionID, Revision: original.Revision, Destination: target, ConnectionID: original.ConnectionID, ConfigSHA256: original.ConfigSHA256, Payload: payload}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return s.NewExecutionRequest(ctx, target, fmt.Sprintf("%s.%d", original.ActionID, original.Revision), raw, now, FileAccess{}, original.ExecutionID)
}
