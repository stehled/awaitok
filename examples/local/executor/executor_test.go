package executor_test

import (
	"awaitok/examples/local/executor"
	"awaitok/pkg/webhook"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func localBinding() executor.Binding {
	return executor.Binding{ConnectionID: "team", AccountID: "org", Auth: webhook.Credential{Mode: "signature"}, Operations: []string{"note.create"}}
}

func TestAuthenticateBeforeRecording(t *testing.T) {
	sk, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	server := httptest.NewUnstartedServer(nil)
	target := "http://" + server.Listener.Addr().String() + "/notes"
	verifier := webhook.Verifier{Profile: webhook.MLDSA44, TargetURI: target, Keys: map[string]*mldsa.PublicKey{"local": sk.PublicKey()}, Now: func() time.Time { return now }}
	path := filepath.Join(t.TempDir(), "notes.db")
	openReceiver := func() *executor.Executor {
		receiver, err := executor.Open(path, verifier, localBinding())
		if err != nil {
			t.Fatal(err)
		}
		return receiver
	}
	receiver := openReceiver()
	server.Config.Handler = receiver
	server.Start()
	defer server.Close()
	defer receiver.Close()

	const key = "5562f85c-1d3c-4c36-801b-fd3e2f6d0488.2"
	body := fmt.Sprintf(`{"action_id":"5562f85c-1d3c-4c36-801b-fd3e2f6d0488","revision":2,"type":"note.create","connection_id":"team","destination":%q,"payload":{"title":"Hi","content":"Test"}}`, target)
	altered := strings.Replace(body, "Test", "Rest", 1)
	signed := func(id string, created time.Time, data, k string) *http.Request {
		req, err := webhook.NewRequest(t.Context(), target, k, []byte(data), id, sk, created)
		if err != nil {
			t.Fatal(err)
		}
		return req
	}
	valid := func() *http.Request { return signed("local", now, body, key) }
	send := func(name string, req *http.Request, status int) {
		t.Helper()
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != status {
			t.Errorf("%s returned %d, want %d", name, res.StatusCode, status)
		}
	}
	for _, recompute := range []bool{false, true} {
		req := valid()
		req.Body = io.NopCloser(strings.NewReader(altered))
		if recompute {
			hash := sha256.Sum256([]byte(altered))
			req.Header.Set("Content-Digest", "sha-256=:"+base64.StdEncoding.EncodeToString(hash[:])+":")
		}
		send("altered byte", req, 401)
	}
	req := valid()
	req.URL.Path = "/other"
	req.Header.Set("X-Forwarded-Uri", "/notes")
	send("changed target", req, 401)
	send("expired", signed("local", now.Add(-time.Minute), body, key), 401)
	send("unknown key", signed("other", now, body, key), 401)
	send("wrong revision", signed("local", now, body, key+"1"), 401)
	if notes, err := receiver.Notes(); err != nil || len(notes) != 0 {
		t.Fatalf("saved unauthenticated notes %v %v", notes, err)
	}

	send("accepted", valid(), 201)
	send("replayed", valid(), 200)
	send("conflict", signed("local", now, altered, key), 409)
	server.Close()
	if err := receiver.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := openReceiver()
	defer reopened.Close()
	notes, err := reopened.Notes()
	if err != nil || len(notes) != 1 || notes[0].Title != "Hi" || notes[0].Content != "Test" {
		t.Fatalf("saved notes %v %v", notes, err)
	}
}

func TestHybridRejectsEachInvalidMemberBeforeExecution(t *testing.T) {
	ml, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	pub, ed, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	server := httptest.NewUnstartedServer(nil)
	target := "http://" + server.Listener.Addr().String() + "/notes"
	signer := webhook.Signer{Profile: "hybrid", MLDSAKeyID: "ml", MLDSAKey: ml, Ed25519KeyID: "ed", Ed25519Key: ed}
	v := webhook.Verifier{Profile: "hybrid", TargetURI: target, Keys: map[string]*mldsa.PublicKey{"ml": ml.PublicKey()}, Ed25519Keys: map[string]ed25519.PublicKey{"ed": pub}, Now: func() time.Time { return now }}
	receiver, err := executor.Open(filepath.Join(t.TempDir(), "notes.db"), v, localBinding())
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	server.Config.Handler = receiver
	server.Start()
	defer server.Close()
	data := fmt.Sprintf(`{"action_id":"5562f85c-1d3c-4c36-801b-fd3e2f6d0488","revision":2,"type":"note.create","connection_id":"team","destination":%q,"payload":{"title":"Hi","content":"Test"}}`, target)
	signed := func(at time.Time) *http.Request {
		r, err := signer.NewRequest(t.Context(), target, "5562f85c-1d3c-4c36-801b-fd3e2f6d0488.2", []byte(data), at)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	send := func(r *http.Request, status int) {
		t.Helper()
		res, err := server.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != status {
			t.Errorf("status %d, want %d", res.StatusCode, status)
		}
	}
	expired := signed(now.Add(-time.Minute))
	for i := range 2 {
		for _, change := range []string{"strip", "corrupt", "expire", "components"} {
			t.Run(fmt.Sprintf("%s/%d", change, i), func(t *testing.T) {
				r := signed(now)
				for _, name := range []string{"Signature", "Signature-Input"} {
					parts := strings.Split(r.Header.Get(name), ", ")
					switch change {
					case "strip":
						parts = []string{parts[1-i]}
					case "expire":
						parts[i] = strings.Split(expired.Header.Get(name), ", ")[i]
					case "components":
						parts[i] = strings.Replace(parts[i], "@target-uri", "@authority", 1)
					case "corrupt":
						if name == "Signature" {
							b := []byte(parts[i])
							b[6] = 'A'
							if parts[i][6] == 'A' {
								b[6] = 'B'
							}
							parts[i] = string(b)
						}
					}
					r.Header.Set(name, strings.Join(parts, ", "))
				}
				send(r, 401)
			})
		}
	}
	if notes, err := receiver.Notes(); err != nil || len(notes) != 0 {
		t.Fatal(notes, err)
	}
	send(signed(now), 201)
}

func TestSharedEndpoint(t *testing.T) {
	pub, ed, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	server := httptest.NewUnstartedServer(nil)
	target := "http://" + server.Listener.Addr().String() + "/notes"
	signer := webhook.Signer{Profile: webhook.Ed25519, Ed25519KeyID: "ed", Ed25519Key: ed}
	v := webhook.Verifier{Profile: webhook.Ed25519, TargetURI: target, Ed25519Keys: map[string]ed25519.PublicKey{"ed": pub}, Now: func() time.Time { return now }}
	path := filepath.Join(t.TempDir(), "notes.db")
	team := localBinding()
	denied := localBinding()
	denied.ConnectionID = "readonly"
	denied.Operations = []string{"note.read"}
	if duplicate, err := executor.Open(path, v, team, team); err == nil {
		duplicate.Close()
		t.Fatal("accepted ambiguous mapping")
	}
	receiver, err := executor.Open(path, v, team, denied)
	if err != nil {
		t.Fatal(err)
	}
	defer receiver.Close()
	server.Config.Handler = receiver
	server.Start()
	defer server.Close()
	send := func(id, account string, status int) {
		t.Helper()
		data := fmt.Sprintf(`{"action_id":"5562f85c-1d3c-4c36-801b-fd3e2f6d0488","revision":2,"type":"note.create","connection_id":%q,"external_account_id":%q,"destination":%q,"payload":{"title":"Hi"}}`, id, account, target)
		req, err := signer.NewRequest(t.Context(), target, "5562f85c-1d3c-4c36-801b-fd3e2f6d0488.2", []byte(data), now)
		if err != nil {
			t.Fatal(err)
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != status {
			t.Errorf("%s returned %d, want %d", id, res.StatusCode, status)
		}
	}
	send("unknown", "alice", 403)
	send("team", "alice", 403)
	send("readonly", "org", 403)
	send("", "org", 403)
	if notes, err := receiver.Notes(); err != nil || len(notes) != 0 {
		t.Fatal(notes, err)
	}
	send("team", "org", 201)
	send("team", "org", 200)
	if notes, err := receiver.Notes(); err != nil || len(notes) != 1 || notes[0].AccountID != "org" {
		t.Fatal(notes, err)
	}
}

func TestTenantCredentials(t *testing.T) {
	sk, err := mldsa.GenerateKey(mldsa.MLDSA44())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	server := httptest.NewUnstartedServer(nil)
	target := "http://" + server.Listener.Addr().String() + "/notes"
	v := webhook.Verifier{Profile: webhook.MLDSA44, TargetURI: target, Keys: map[string]*mldsa.PublicKey{"local": sk.PublicKey()}, Now: func() time.Time { return now }}
	dir := t.TempDir()
	path := filepath.Join(dir, "notes.db")
	write := func(name, value string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(value+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	alice := executor.Binding{ConnectionID: "mine", AccountID: "alice", Operations: []string{"note.create"}, Auth: webhook.Credential{Mode: "bearer", SecretFile: write("alice", "first")}}
	team := localBinding()
	team.Auth = webhook.Credential{Mode: "api_key", Header: "X-Notes-API-Key", SecretFile: write("team", "shared")}
	bob := executor.Binding{ConnectionID: "bobs", AccountID: "bob", Operations: alice.Operations, Auth: webhook.Credential{Mode: "bearer", SecretFile: write("bob", "other")}}
	ambiguous := bob
	ambiguous.Auth = alice.Auth
	if duplicate, err := executor.Open(path, v, alice, ambiguous); err == nil {
		duplicate.Close()
		t.Fatal("same token bound to different accounts")
	}
	open := func() *executor.Executor {
		r, err := executor.Open(path, v, alice, bob, team)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	receiver := open()
	defer func() { receiver.Close() }()
	var current atomic.Pointer[executor.Executor]
	current.Store(receiver)
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { current.Load().ServeHTTP(w, r) })
	server.Start()
	defer server.Close()
	send := func(id string, rev int, auth webhook.Credential, status int) {
		t.Helper()
		data := fmt.Sprintf(`{"action_id":"5562f85c-1d3c-4c36-801b-fd3e2f6d0488","revision":%d,"type":"note.create","connection_id":%q,"destination":%q,"payload":{"title":%q}}`, rev, id, target, id)
		req, err := webhook.NewRequest(t.Context(), target, fmt.Sprintf("5562f85c-1d3c-4c36-801b-fd3e2f6d0488.%d", rev), []byte(data), "local", sk, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := auth.Apply(req.Header); err != nil {
			t.Fatal(err)
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != status {
			t.Errorf("%s returned %d, want %d", id, res.StatusCode, status)
		}
	}
	send("mine", 1, bob.Auth, 403)
	send("mine", 1, webhook.Credential{Mode: "signature"}, 403)
	send("team", 2, alice.Auth, 403)
	send("mine", 1, alice.Auth, 201)
	send("team", 2, team.Auth, 201)
	if err := receiver.Close(); err != nil {
		t.Fatal(err)
	}
	write("alice", "rotated")
	receiver = open()
	current.Store(receiver)
	send("mine", 1, webhook.Credential{Mode: "bearer", SecretFile: write("retired", "first")}, 403)
	send("mine", 1, alice.Auth, 200)
	send("team", 2, team.Auth, 200)
	if notes, err := receiver.Notes(); err != nil || len(notes) != 2 || notes[0].AccountID != "alice" || notes[0].Title != "mine" || notes[1].AccountID != "org" || notes[1].Title != "team" {
		t.Fatal(notes, err)
	}
}
