package webhook_test

import (
	"awaitok/pkg/webhook"
	"crypto/ed25519"
	"crypto/mldsa"
	"net/http"
	"testing"
	"time"
)

func profiles(t *testing.T, id string) (webhook.Signer, webhook.Verifier) {
	t.Helper()
	pub, ed, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	ml, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	s := webhook.Signer{MLDSAKeyID: "ml-" + id, MLDSAKey: ml, Ed25519KeyID: "ed-" + id, Ed25519Key: ed}
	v := webhook.Verifier{TargetURI: target, Keys: map[string]*mldsa.PublicKey{s.MLDSAKeyID: ml.PublicKey()}, Ed25519Keys: map[string]ed25519.PublicKey{s.Ed25519KeyID: pub}, Now: func() time.Time { return time.Unix(1700000000, 0) }}
	return s, v
}

func signed(t *testing.T, s webhook.Signer, now time.Time) *http.Request {
	t.Helper()
	r, err := s.NewRequest(t.Context(), target, key, []byte(body), now)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestEd25519Compatibility(t *testing.T) {
	s, v := profiles(t, "one")
	s.Profile, v.Profile = webhook.Ed25519, webhook.Ed25519
	r := signed(t, s, v.Now())
	if _, k, err := v.Verify(r); err != nil || k != key {
		t.Fatalf("ed25519 verification: %q, %v", k, err)
	}
	v.Profile = webhook.MLDSA44
	if _, _, err := v.Verify(signed(t, s, v.Now())); err == nil {
		t.Fatal("accepted substituted algorithm")
	}
}

func TestHybridRejectsSharedKeyMaterial(t *testing.T) {
	s, _ := profiles(t, "one")
	s.Profile = webhook.Hybrid
	s.Ed25519Key = ed25519.NewKeyFromSeed(s.MLDSAKey.Bytes())
	if s.Validate() == nil {
		t.Fatal("hybrid keys must be independent")
	}
}

func TestProfileRotationAndHeaderSizes(t *testing.T) {
	for _, tc := range []struct {
		profile                    string
		inputBytes, signatureBytes int
	}{{webhook.MLDSA44, 149, 3235}, {webhook.Ed25519, 147, 95}, {webhook.Hybrid, 298, 3332}} {
		t.Run(tc.profile, func(t *testing.T) {
			old, v := profiles(t, "old")
			next, trust := profiles(t, "new")
			old.Profile, next.Profile, v.Profile = tc.profile, tc.profile, tc.profile
			check := func(s webhook.Signer, want bool) {
				t.Helper()
				r := signed(t, s, v.Now())
				if len(r.Header.Get("Signature-Input")) != tc.inputBytes || len(r.Header.Get("Signature")) != tc.signatureBytes {
					t.Fatal("unexpected header sizes")
				}
				_, k, err := v.Verify(r)
				if (err == nil) != want || want && k != key {
					t.Fatalf("expected trusted=%v, got %q %v", want, k, err)
				}
			}
			check(next, false)
			v.Keys[next.MLDSAKeyID] = trust.Keys[next.MLDSAKeyID]
			v.Ed25519Keys[next.Ed25519KeyID] = trust.Ed25519Keys[next.Ed25519KeyID]
			check(old, true)
			check(next, true)
			delete(v.Keys, old.MLDSAKeyID)
			delete(v.Ed25519Keys, old.Ed25519KeyID)
			check(old, false)
			check(next, true)
		})
	}
}
