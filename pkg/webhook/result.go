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
	if !ValidOutcome(outcome) {
		return nil, invalid
	}
	return e.bearerReport(ctx, target, resultBody(outcome, message), now)
}

// httpsTarget requires a canonical URL with exactly this path.
func httpsTarget(target, path string) bool {
	u, err := url.Parse(target)
	return err == nil && u.Hostname() != "" && u.User == nil && target == "https://"+u.Host+path
}

func (e Envelope) resultTarget(target string) bool {
	return e.ConnectionID != "" && httpsTarget(target, "/v1/results/"+e.ConnectionID)
}

func (e Envelope) bearerReport(ctx context.Context, target string, body any, now time.Time) (*http.Request, error) {
	if !e.resultTarget(target) || !executionID.MatchString(e.ExecutionID) || !e.ResultAccess.valid(now.Unix()) {
		return nil, invalid
	}
	raw, err := json.Marshal(body)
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
	if !ValidOutcome(outcome) {
		return nil, invalid
	}
	payload, _ := json.Marshal(outcome)
	if body := resultBody(outcome, message); body["message"] != "" {
		payload, _ = json.Marshal(body)
	}
	return s.signedReport(ctx, target, original, payload, now)
}

func (s Signer) signedReport(ctx context.Context, target string, original Envelope, payload json.RawMessage, now time.Time) (*http.Request, error) {
	if !executionID.MatchString(original.ExecutionID) || original.ActionID == "" || original.Revision < 1 || original.ConnectionID == "" || original.ConfigSHA256 == "" {
		return nil, invalid
	}
	result := Envelope{Type: "awaitok.result.v1", ActionID: original.ActionID, Revision: original.Revision, Destination: target, ConnectionID: original.ConnectionID, ConfigSHA256: original.ConfigSHA256, Payload: payload}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return s.NewExecutionRequest(ctx, target, fmt.Sprintf("%s.%d", original.ActionID, original.Revision), raw, now, FileAccess{}, original.ExecutionID)
}

// NewBearerOutputRequest reports successful execution and its contract-defined output.
func (e Envelope) NewBearerOutputRequest(ctx context.Context, target string, output any, now time.Time) (*http.Request, error) {
	return e.bearerReport(ctx, target, map[string]any{"outcome": "succeeded", "output": output}, now)
}

// NewOutputRequest signs a successful execution with its contract-defined output.
func (s Signer) NewOutputRequest(ctx context.Context, target string, original Envelope, output any, now time.Time) (*http.Request, error) {
	payload, err := json.Marshal(map[string]any{"outcome": "succeeded", "output": output})
	if err != nil {
		return nil, err
	}
	return s.signedReport(ctx, target, original, payload, now)
}

// OutputUpload reserves one generated file for a declared output path.
type OutputUpload struct {
	Path        string `json:"path"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	Size        int64  `json:"size"`
}

func (e Envelope) NewBearerUploadRequest(ctx context.Context, target string, upload OutputUpload, now time.Time) (*http.Request, error) {
	return e.bearerReport(ctx, target, map[string]any{"upload": upload}, now)
}

func (s Signer) NewUploadRequest(ctx context.Context, target string, original Envelope, upload OutputUpload, now time.Time) (*http.Request, error) {
	payload, err := json.Marshal(map[string]any{"upload": upload})
	if err != nil {
		return nil, err
	}
	return s.signedReport(ctx, target, original, payload, now)
}
