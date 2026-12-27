package webhook_test

import (
	"awaitok/pkg/webhook"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

// AwaitOK validates with the Go code before approval. Every SDK must reach the
// same verdict, or an executor would reject an approved payload.
func TestPayloadFormats(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/contracts/formats.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Format, Value string
		Valid         bool
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	s, v := profiles(t, "formats")
	s.Profile, v.Profile, v.Now = webhook.Ed25519, webhook.Ed25519, nil
	var deliveries [][]any
	for _, c := range cases {
		contract := fmt.Appendf(nil, `{"version":1,"type":"note.create","description":"Test","inputSchema":{"type":"object","properties":{"value":{"type":"string","format":%q}},"required":["value"],"additionalProperties":false}}`, c.Format)
		payload, err := json.Marshal(map[string]string{"value": c.Value})
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(webhook.Envelope{ActionID: "5562f85c-1d3c-4c36-801b-fd3e2f6d0488", Revision: 1, Type: "note.create", SignatureProfile: s.Profile,
			AuthMode: "signature", ConnectionID: "notes", Destination: target, Payload: payload, ContractSHA256: fmt.Sprintf("%x", sha256.Sum256(contract))})
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.NewRequest(t.Context(), target, "5562f85c-1d3c-4c36-801b-fd3e2f6d0488.1", body, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		var headers [][2]string
		for k, values := range r.Header {
			headers = append(headers, [2]string{k, values[0]})
		}
		trust := webhook.Trust{Verifier: v, Connection: "notes", Results: "none", Contract: contract}
		if _, _, err := trust.Verify(r); (err == nil) != c.Valid {
			t.Errorf("%s %q: expected valid=%v, got %v", c.Format, c.Value, c.Valid, err)
		}
		native := map[string]any{"target": target, "connection": "notes", "profile": s.Profile, "account": "", "results": "none", "contract": contract, "ed25519": map[string][]byte{s.Ed25519KeyID: s.Ed25519Key[32:]}}
		deliveries = append(deliveries, []any{[]any{native, "POST", target, headers, body}, c.Valid, c.Format + " " + c.Value})
	}
	if os.Getenv("AWAITOK_NATIVE_SDK") != "1" {
		return
	}
	input, err := json.Marshal(deliveries)
	if err != nil {
		t.Fatal(err)
	}
	for lang, script := range map[string]string{"python3": "check-formats.py", "node": "check-formats.cjs"} {
		cmd := exec.CommandContext(t.Context(), lang, "scripts/tooling/"+script)
		cmd.Dir = "../.."
		cmd.Stdin = bytes.NewReader(input)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %v %s", lang, err, output)
		}
	}
}
