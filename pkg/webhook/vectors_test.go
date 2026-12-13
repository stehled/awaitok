package webhook_test

import (
	"awaitok/pkg/webhook"
	"bytes"
	"crypto/ed25519"
	"crypto/mldsa"
	"encoding/json"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestPortableVectors(t *testing.T) {
	for _, profile := range []string{"ml-dsa-44", "ed25519", "hybrid"} {
		t.Run(profile, func(t *testing.T) {
			raw, err := os.ReadFile("../../testdata/signatures/" + profile + "/vectors.json")
			if err != nil {
				t.Fatal(err)
			}
			var suite struct {
				Profile string
				Target  string
				Method  string
				Keys    map[string][]byte
				Cases   []struct {
					Name    string
					Now     int64
					Headers map[string]string
					Body    []byte
					Accept  bool
				}
			}
			if err := json.Unmarshal(raw, &suite); err != nil || suite.Profile != profile {
				t.Fatal(err)
			}
			v := webhook.Verifier{Profile: profile, TargetURI: suite.Target}
			if profile != "ed25519" {
				pk, err := mldsa.NewPublicKey(mldsa.MLDSA44(), suite.Keys["test-ml"])
				if err != nil {
					t.Fatal(err)
				}
				v.Keys = map[string]*mldsa.PublicKey{"test-ml": pk}
			}
			if profile != "ml-dsa-44" {
				v.Ed25519Keys = map[string]ed25519.PublicKey{"test-ed": suite.Keys["test-ed"]}
			}
			results := map[string]bool{}
			for _, c := range suite.Cases {
				r, err := http.NewRequest(suite.Method, suite.Target, bytes.NewReader(c.Body))
				if err != nil {
					t.Fatal(err)
				}
				for k, h := range c.Headers {
					r.Header.Set(k, h)
				}
				v.Now = func() time.Time { return time.Unix(c.Now, 0) }
				e, key, err := v.Verify(r)
				if (err == nil) != c.Accept || c.Accept && (key != r.Header.Get("Idempotency-Key") || e.ConnectionID != "local" || e.ExternalAccountID != "test" || e.SignatureProfile != profile) {
					t.Errorf("%s: %v, want accept=%v", c.Name, err, c.Accept)
				}
				results[c.Name] = c.Accept
			}
			required := []string{"valid", "altered", "expired", "unknown key", "invalid signature"}
			if profile == "hybrid" {
				required = append(required, "missing ml-dsa-44", "missing ed25519")
			}
			for _, name := range required {
				if pass, ok := results[name]; !ok || pass != (name == "valid") {
					t.Error(name)
				}
			}
		})
	}
}
