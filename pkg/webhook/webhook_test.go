package webhook_test

import (
	"awaitok/pkg/webhook"
	"crypto/ed25519"
	"crypto/mldsa"
	"encoding/base64"
	"io"
	"strings"
	"testing"
	"time"
)

const target = "http://127.0.0.1:8082/notes?mode=demo"
const key = "5562f85c-1d3c-4c36-801b-fd3e2f6d0488.2"
const body = `{"action_id":"5562f85c-1d3c-4c36-801b-fd3e2f6d0488","revision":2,"type":"note.create","destination":"http://127.0.0.1:8082/notes?mode=demo","payload":{"title":"Hi","content":"Test"}}`

func TestSignatureBase(t *testing.T) {
	s, v := profiles(t, "one")
	s.MLDSAKeyID = "local"
	const params = `("@method" "@target-uri" "content-type" "content-digest" "idempotency-key");created=1700000000;expires=1700000060;keyid="local";alg="ml-dsa-44"`
	const edParams = `("@method" "@target-uri" "content-type" "content-digest" "idempotency-key");created=1700000000;expires=1700000060;keyid="ed-one";alg="ed25519"`
	const base = `"@method": POST
"@target-uri": http://127.0.0.1:8082/notes?mode=demo
"content-type": application/json
"content-digest": sha-256=:oieA6+uB/EVX6liGGncvlYxPgk3oTq/SP5SQztlm0oY=:
"idempotency-key": 5562f85c-1d3c-4c36-801b-fd3e2f6d0488.2
"@signature-params": `
	for _, tc := range []struct{ profile, input string }{
		{webhook.MLDSA44, "sig1=" + params},
		{webhook.Ed25519, "sig1=" + edParams},
		{webhook.Hybrid, "sig1=" + params + ", sig2=" + edParams},
	} {
		t.Run(tc.profile, func(t *testing.T) {
			s.Profile = tc.profile
			req := signed(t, s, v.Now())
			if req.Header.Get("Signature-Input") != tc.input {
				t.Fatal("unexpected signature input")
			}
			parts := strings.Split(req.Header.Get("Signature"), ", ")
			decode := func(member string) []byte {
				_, encoded, _ := strings.Cut(member, "=:")
				sig, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(encoded, ":"))
				if err != nil {
					t.Fatal(err)
				}
				return sig
			}
			if tc.profile != webhook.Ed25519 {
				if err := mldsa.Verify(s.MLDSAKey.PublicKey(), []byte(base+params), decode(parts[0]), nil); err != nil {
					t.Fatal(err)
				}
			}
			if tc.profile != webhook.MLDSA44 && !ed25519.Verify(v.Ed25519Keys["ed-one"], []byte(base+edParams), decode(parts[len(parts)-1])) {
				t.Fatal("invalid Ed25519 signature base")
			}
		})
	}
}

func TestVerify(t *testing.T) {
	sk, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	req, err := webhook.NewRequest(t.Context(), target, key, []byte(body), "local", sk, now)
	if err != nil {
		t.Fatal(err)
	}
	v := webhook.Verifier{Profile: webhook.MLDSA44, TargetURI: target, Keys: map[string]*mldsa.PublicKey{"local": sk.PublicKey()}, Now: func() time.Time { return now }}
	got, id, err := v.Verify(req)
	if err != nil || id != key || got.Revision != 2 || got.Type != "note.create" {
		t.Fatalf("invalid result %v %q %v", got, id, err)
	}
}

func TestChangedScheme(t *testing.T) {
	sk, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	req, err := webhook.NewRequest(t.Context(), target, key, []byte(body), "local", sk, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	req.URL.Scheme = "https"
	v := webhook.Verifier{Profile: webhook.MLDSA44, TargetURI: target, Keys: map[string]*mldsa.PublicKey{"local": sk.PublicKey()}}
	if _, _, err := v.Verify(req); err == nil {
		t.Fatal("accepted changed scheme")
	}
}

func TestSignedAccountSelection(t *testing.T) {
	s, v := profiles(t, "one")
	for _, profile := range []string{webhook.MLDSA44, webhook.Ed25519, webhook.Hybrid} {
		s.Profile, v.Profile = profile, profile
		bound := strings.Replace(body, "{", `{"connection_id":"mine","external_account_id":"alice",`, 1)
		req, err := s.NewRequest(t.Context(), target, key, []byte(bound), v.Now())
		if err != nil {
			t.Fatal(err)
		}
		substituted, err := s.NewRequest(t.Context(), target, key, []byte(bound), v.Now())
		if err != nil {
			t.Fatal(err)
		}
		substituted.Body = io.NopCloser(strings.NewReader(strings.Replace(bound, "mine", "team", 1)))
		if _, _, err := v.Verify(substituted); err == nil {
			t.Fatalf("%s accepted substituted connection", profile)
		}
		got, _, err := v.Verify(req)
		if err != nil || got.ConnectionID != "mine" || got.ExternalAccountID != "alice" {
			t.Fatalf("%s lost signed account: %+v %v", profile, got, err)
		}
	}
}

func TestInvalidExternalAccount(t *testing.T) {
	s, v := profiles(t, "one")
	s.Profile, v.Profile = webhook.Ed25519, webhook.Ed25519
	for _, value := range []string{`""`, `null`, `" "`} {
		data := strings.Replace(body, "{", `{"connection_id":"mine","external_account_id":`+value+",", 1)
		req, err := s.NewRequest(t.Context(), target, key, []byte(data), v.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := v.Verify(req); err == nil {
			t.Errorf("treated %s as omitted external account", value)
		}
	}
}
