package main_test

import (
	"awaitok/examples/local/executor"
	"awaitok/pkg/webhook"
	"crypto/ed25519"
	"crypto/mldsa"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestExecutorConformance(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "awaitok")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	payload := filepath.Join(dir, "example.json")
	if err := os.WriteFile(payload, []byte(`{"title":"probe","content":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(target string, extra ...string) (string, error) {
		out, err := exec.Command(bin, append([]string{"test-executor", "--url", target, "--contract", "../../examples/config/note.create.json", "--payload", payload}, extra...)...).CombinedOutput()
		return string(out), err
	}
	for _, profile := range []string{"ml-dsa-44", "ed25519", "hybrid"} {
		t.Run(profile, func(t *testing.T) {
			mux := http.NewServeMux()
			srv := httptest.NewServer(mux)
			defer srv.Close()
			raw, err := os.ReadFile("../../testdata/signatures/" + profile + "/vectors.json")
			var fixture struct{ Keys map[string][]byte }
			if err != nil || json.Unmarshal(raw, &fixture) != nil {
				t.Fatal("missing test keys")
			}
			target := srv.URL + "/notes"
			v := webhook.Verifier{Profile: profile, TargetURI: target, Ed25519Keys: map[string]ed25519.PublicKey{"test-ed": fixture.Keys["test-ed"]}}
			if profile != "ed25519" {
				pk, err := mldsa.NewPublicKey(mldsa.MLDSA44(), fixture.Keys["test-ml"])
				if err != nil {
					t.Fatal(err)
				}
				v.Keys = map[string]*mldsa.PublicKey{"test-ml": pk}
			}
			receiver, err := executor.Open(filepath.Join(t.TempDir(), "notes.db"), v, executor.Binding{
				ConnectionID: "local", AccountID: "test", Operations: []string{"note.create"},
				Auth: webhook.Credential{Mode: "signature"},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer receiver.Close()
			mux.Handle("/notes", receiver)
			out, err := run(target, "--profile", profile, "--external-account-id", "test")
			if err != nil || !strings.Contains(out, "single effect: unverified") {
				t.Fatal(out, err)
			}
			for _, name := range []string{"valid", "duplicate", "altered", "expired", "invalid signature"} {
				if !strings.Contains(out, "PASS "+name) {
					t.Fatal(out)
				}
			}
			if profile == "hybrid" && !strings.Contains(out, "PASS invalid ed25519") {
				t.Fatal(out)
			}
			if notes, err := receiver.Notes(); err != nil || len(notes) != 1 || notes[0].Title != "probe" || notes[0].AccountID != "test" {
				t.Fatal(notes, err)
			}
		})
	}
	t.Run("incompatible responses and redirects fail CI", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/follow" {
				t.Error("followed redirect")
			}
			if r.URL.Path == "/redirect" {
				http.Redirect(w, r, "/follow", 307)
			}
		}))
		defer server.Close()
		for _, path := range []string{"", "/redirect"} {
			out, err := run(server.URL + path)
			if err == nil || !strings.Contains(out, "FAIL invalid signature") {
				t.Fatal(out, err)
			}
		}
	})
	t.Run("reject destinations before dialing", func(t *testing.T) {
		for _, uri := range []string{"http://192.0.2.1:0", "http://localhost:0", "http://127.0.0.1@localhost:0", "http://[::1]:0/#fragment"} {
			if out, err := run(uri); err == nil || !strings.Contains(out, "loopback") {
				t.Fatal(uri, out, err)
			}
		}
	})
}
