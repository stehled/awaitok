package webhook_test

import (
	"awaitok/pkg/webhook"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTrustAuthorizesOneBinding(t *testing.T) {
	for _, profile := range []string{webhook.Ed25519, webhook.MLDSA44, webhook.Hybrid} {
		t.Run(profile, func(t *testing.T) {
			s, v := profiles(t, "trust")
			s.Profile, v.Profile, v.Now = profile, profile, nil
			contract, err := os.ReadFile("../../examples/config/note.create.json")
			if err != nil {
				t.Fatal(err)
			}
			secret := filepath.Join(t.TempDir(), "secret")
			if err := os.WriteFile(secret, []byte("fixture\n"), 0600); err != nil {
				t.Fatal(err)
			}
			apiKey, err := webhook.Credential{Mode: "api_key", Header: "X-Notes-Api-Key", SecretFile: secret}.Pin()
			if err != nil {
				t.Fatal(err)
			}
			expires := time.Now().Unix() + 60
			type delivery struct {
				e         webhook.Envelope
				access    webhook.FileAccess
				execution string
				grant     webhook.ResultAccess
				header    http.Header
				body      func([]byte) []byte
			}
			for name, tc := range map[string]struct {
				change func(*webhook.Trust, *delivery)
				ok     bool
			}{
				"valid":           {func(*webhook.Trust, *delivery) {}, true},
				"connection":      {func(t *webhook.Trust, _ *delivery) { t.Connection = "other" }, false},
				"no connection":   {func(t *webhook.Trust, d *delivery) { t.Connection, d.e.ConnectionID = "", "" }, false},
				"account":         {func(t *webhook.Trust, _ *delivery) { t.Account = "other" }, false},
				"missing account": {func(_ *webhook.Trust, d *delivery) { d.e.ExternalAccountID = "" }, false},
				"no account":      {func(t *webhook.Trust, d *delivery) { t.Account, d.e.ExternalAccountID = "", "" }, true},
				"contract":        {func(t *webhook.Trust, _ *delivery) { t.Contract = append(bytes.Clone(contract), ' ') }, false},
				"type":            {func(_ *webhook.Trust, d *delivery) { d.e.Type = "note.delete" }, false},
				"payload":         {func(_ *webhook.Trust, d *delivery) { d.e.Payload = json.RawMessage(`{"title":1}`) }, false},
				"duplicate name": {func(_ *webhook.Trust, d *delivery) {
					d.body = func(b []byte) []byte {
						return bytes.Replace(b, []byte(`"title":"a"`), []byte(`"title":"b","title":"a"`), 1)
					}
				}, false},
				"signed profile":     {func(_ *webhook.Trust, d *delivery) { d.e.SignatureProfile = "other" }, false},
				"no result mode":     {func(t *webhook.Trust, _ *delivery) { t.Results = "" }, false},
				"unexpected results": {func(t *webhook.Trust, _ *delivery) { t.Results = "none" }, false},
				"missing grant":      {func(t *webhook.Trust, _ *delivery) { t.Results = "bearer" }, false},
				"unexpected grant": {func(_ *webhook.Trust, d *delivery) {
					d.grant = webhook.ResultAccess{Token: "akr_" + strings.Repeat("r", 43), Expires: expires}
				}, false},
				"bearer results": {func(t *webhook.Trust, d *delivery) {
					t.Results = "bearer"
					d.grant = webhook.ResultAccess{Token: "akr_" + strings.Repeat("r", 43), Expires: expires}
				}, true},
				"no results": {func(t *webhook.Trust, d *delivery) { t.Results, d.execution = "none", "" }, true},
				"files off": {func(_ *webhook.Trust, d *delivery) {
					d.e.Files = []webhook.File{{ID: "6f0b976d-b00e-40be-b88f-63bc2dfa0029", Filename: "a", ContentType: "text/plain", Size: 1, SHA256: strings.Repeat("a", 64)}}
					d.access = webhook.FileAccess{Token: "akd_" + strings.Repeat("a", 43), Expires: expires}
				}, false},
				"unexpected credential": {func(_ *webhook.Trust, d *delivery) { d.header.Set("Authorization", "Bearer x") }, false},
				"missing credential": {func(t *webhook.Trust, d *delivery) {
					t.Credential, d.e.AuthMode, d.e.AuthHeader = apiKey, "api_key", "X-Notes-Api-Key"
				}, false},
				"credential mode": {func(t *webhook.Trust, d *delivery) {
					t.Credential = apiKey
					d.header.Set("X-Notes-Api-Key", "fixture")
				}, false},
				"credential": {func(t *webhook.Trust, d *delivery) {
					t.Credential, d.e.AuthMode, d.e.AuthHeader = apiKey, "api_key", "X-Notes-Api-Key"
					d.header.Set("X-Notes-Api-Key", "fixture")
				}, true},
			} {
				t.Run(name, func(t *testing.T) {
					trust := webhook.Trust{Verifier: v, Connection: "notes", Account: "acct", Results: "signature", Contract: contract}
					d := delivery{execution: "ake_" + strings.Repeat("e", 43), header: http.Header{}, e: webhook.Envelope{
						ActionID: "5562f85c-1d3c-4c36-801b-fd3e2f6d0488", Revision: 1, Type: "note.create", SignatureProfile: profile,
						AuthMode: "signature", ConnectionID: "notes", ExternalAccountID: "acct", Destination: target,
						Payload: json.RawMessage(`{"title":"a","content":"b"}`), ContractSHA256: fmt.Sprintf("%x", sha256.Sum256(contract)),
					}}
					tc.change(&trust, &d)
					raw, err := json.Marshal(d.e)
					if err != nil {
						t.Fatal(err)
					}
					if d.body != nil {
						raw = d.body(raw)
					}
					r, err := s.NewDeliveryRequest(t.Context(), target, d.e.ActionID+".1", raw, time.Now(), d.access, d.execution, d.grant)
					if err != nil {
						t.Fatal(err)
					}
					for k, values := range d.header {
						r.Header[k] = values
					}
					e, key, err := trust.Verify(r)
					if (err == nil) != tc.ok {
						t.Fatalf("expected accepted=%v, got %v", tc.ok, err)
					}
					if tc.ok && (key != d.e.ActionID+".1" || e.ExecutionID != d.execution || e.ContentDigest == "") || !tc.ok && (key != "" || e.ActionID != "") {
						t.Fatal("unexpected delivery", key, e.ExecutionID)
					}
				})
			}
		})
	}
}

func TestKeyFiles(t *testing.T) {
	s, _ := profiles(t, "files")
	dir := t.TempDir()
	write := func(name string, raw []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	files := webhook.SignerFiles{
		MLDSAKeyID: s.MLDSAKeyID, MLDSAKeyFile: write("ml", s.MLDSAKey.Bytes()),
		Ed25519KeyID: s.Ed25519KeyID, Ed25519KeyFile: write("ed", s.Ed25519Key),
	}
	mlPub, edPub := write("ml.pub", s.MLDSAKey.PublicKey().Bytes()), write("ed.pub", s.Ed25519Key[32:])
	for _, profile := range []string{webhook.Ed25519, webhook.MLDSA44, webhook.Hybrid} {
		files.Profile = profile
		signer, err := webhook.LoadSigner(files)
		if err != nil {
			t.Fatal(err)
		}
		v := webhook.Verifier{TargetURI: target, Profile: profile}
		if err := v.AddKeyFile(webhook.MLDSA44, s.MLDSAKeyID, mlPub); err != nil {
			t.Fatal(err)
		}
		if err := v.AddKeyFile(webhook.Ed25519, s.Ed25519KeyID, edPub); err != nil {
			t.Fatal(err)
		}
		if _, _, err := v.Verify(signed(t, *signer, time.Now())); err != nil {
			t.Fatal(profile, err)
		}
	}
	var v webhook.Verifier
	if v.AddKeyFile(webhook.MLDSA44, "id", edPub) == nil || v.AddKeyFile(webhook.Ed25519, "id", mlPub) == nil ||
		v.AddKeyFile(webhook.Ed25519, "bad id", edPub) == nil || v.AddKeyFile("rsa", "id", edPub) == nil ||
		v.AddKeyFile(webhook.Ed25519, "id", filepath.Join(dir, "missing")) == nil {
		t.Fatal("accepted an invalid public key")
	}
	files.Ed25519KeyFile = edPub
	if _, err := webhook.LoadSigner(files); err == nil {
		t.Fatal("accepted a public key for signing")
	}
	if _, err := webhook.LoadSigner(webhook.SignerFiles{Profile: "rsa"}); err == nil {
		t.Fatal("accepted an unknown profile")
	}
}
