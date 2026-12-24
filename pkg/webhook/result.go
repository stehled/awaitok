package webhook

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// NewResultRequest signs the outcome of one execution independently of the
// transport acknowledgement. Use the executor key and a locally pinned URL.
func (s Signer) NewResultRequest(ctx context.Context, target string, original Envelope, outcome string, now time.Time) (*http.Request, error) {
	if !executionID.MatchString(original.ExecutionID) || outcome != "succeeded" && outcome != "failed" && outcome != "soft_fail" && outcome != "hard_fail" || original.ActionID == "" || original.Revision < 1 || original.ConnectionID == "" || original.ConfigSHA256 == "" {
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
