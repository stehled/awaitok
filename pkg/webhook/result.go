package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"time"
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

// NewBearerResultRequest uses a locally configured HTTPS callback URL.
// Use a client with redirects disabled.
func (e Envelope) NewBearerResultRequest(ctx context.Context, target, outcome string, now time.Time) (*http.Request, error) {
	u, err := url.Parse(target)
	if err != nil || u.Hostname() == "" || u.User != nil || e.ConnectionID == "" || target != "https://"+u.Host+"/v1/results/"+e.ConnectionID || !executionID.MatchString(e.ExecutionID) || !e.ResultAccess.valid(now.Unix()) || !ValidOutcome(outcome) {
		return nil, invalid
	}
	raw, err := json.Marshal(map[string]string{"outcome": outcome})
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
func (s Signer) NewResultRequest(ctx context.Context, target string, original Envelope, outcome string, now time.Time) (*http.Request, error) {
	if !executionID.MatchString(original.ExecutionID) || !ValidOutcome(outcome) || original.ActionID == "" || original.Revision < 1 || original.ConnectionID == "" || original.ConfigSHA256 == "" {
		return nil, invalid
	}
	payload, _ := json.Marshal(outcome)
	result := Envelope{Type: "awaitok.result.v1", ActionID: original.ActionID, Revision: original.Revision, Destination: target, ConnectionID: original.ConnectionID, ConfigSHA256: original.ConfigSHA256, Payload: payload}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return s.NewExecutionRequest(ctx, target, fmt.Sprintf("%s.%d", original.ActionID, original.Revision), raw, now, FileAccess{}, original.ExecutionID)
}
