package main_test

import (
	"awaitok/examples/local/executor"
	"awaitok/pkg/webhook"
	"bytes"
	"crypto/mldsa"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func decideDelivery(t *testing.T, s *service, connection, decision string) (string, string) {
	t.Helper()
	id := s.pendingID(t, "demo", fmt.Sprintf(`{"connection":%q,"payload":{"title":"Hi","content":"Hello"}}`, connection))
	path := "/actions/" + id
	token := s.token(t, "human", "demo", nil)
	form := decisionForm(t, s.page(t, token, path, nil, "", 200), decision)
	s.page(t, token, path+"/decision", form, origin, 303)
	return id, form.Get("hash")
}

func expectDelivery(t *testing.T, s *service, id, want string) {
	t.Helper()
	token := s.token(t, "agent", "demo", nil)
	for deadline := time.Now().Add(4 * time.Second); ; time.Sleep(25 * time.Millisecond) {
		raw := request(t, s.mcp, "mcp.example.org", token, fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_action","arguments":{"action_id":%q}}}`, id), 200)
		if strings.Contains(raw, `"status":"approved"`) && strings.Contains(raw, `"delivery_status":"`+want+`"`) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected approved and %s, got %s", want, raw)
		}
	}
}

func serveNotes(t *testing.T, handler func(*executor.Executor, http.ResponseWriter, *http.Request), customize ...func(string, obj)) (*service, *executor.Executor) {
	t.Helper()
	return serveTrustedNotes(t, handler, nil, customize...)
}

func serveTrustedNotes(t *testing.T, handler func(*executor.Executor, http.ResponseWriter, *http.Request), prepare func(string, map[string]*mldsa.PublicKey), customize ...func(string, obj)) (*service, *executor.Executor) {
	t.Helper()
	var receiver *executor.Executor
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler(receiver, w, r)
	}))
	target := "http://" + server.Listener.Addr().String() + "/notes"
	s := launch(t, sharedReview, func(dir string, d obj) {
		a := d["actions"].([]any)[0].(obj)
		a["timeout_seconds"] = 1
		a["max_attempts"] = 2
		pub, err := os.ReadFile(filepath.Join(dir, "ml.pub"))
		check(t, err)
		key, err := mldsa.NewPublicKey(mldsa.MLDSA44(), pub)
		check(t, err)
		v := webhook.Verifier{Profile: webhook.MLDSA44, Keys: map[string]*mldsa.PublicKey{"local": key}, TargetURI: target}
		if prepare != nil {
			prepare(dir, v.Keys)
		}
		var bindings []executor.Binding
		for _, id := range []string{"local", "private"} {
			c := d["connections"].(obj)[id].(obj)
			c["destination"] = target
			secret := filepath.Join(dir, id+".token")
			check(t, os.WriteFile(secret, []byte("synthetic-"+id), 0600))
			c["auth"] = obj{"mode": "bearer", "secret_file": secret}
			bindings = append(bindings, executor.Binding{ConnectionID: id, AccountID: c["external_account_id"].(string), Operations: []string{"note.create"}, Auth: webhook.Credential{Mode: "bearer", SecretFile: secret}})
		}
		receiver, err = executor.Open(filepath.Join(dir, "notes.db"), v, bindings...)
		check(t, err)
		t.Cleanup(func() { receiver.Close() })
		for _, setup := range customize {
			setup(dir, d)
		}
		server.Start()
		t.Cleanup(server.Close)
	})
	return s, receiver
}

func TestDeliveryLostAcknowledgment(t *testing.T) {
	type receipt struct {
		code                  int
		key, signature, input string
		at                    time.Time
	}
	receipts := make(chan receipt, 4)
	var nextKey string
	s, receiver := serveTrustedNotes(t, func(e *executor.Executor, w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		forged := r.Clone(r.Context())
		forged.Body = io.NopCloser(bytes.NewReader(bytes.Replace(body, []byte("Edited"), []byte("Forged"), 1)))
		denied := httptest.NewRecorder()
		e.ServeHTTP(denied, forged)
		if denied.Code != 401 {
			t.Errorf("tampered delivery returned %d", denied.Code)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, r)
		receipts <- receipt{rec.Code, r.Header.Get("Idempotency-Key"), r.Header.Get("Signature"), r.Header.Get("Signature-Input"), time.Now()}
		if rec.Code == 201 {
			// The receiver committed, but the sender restarts before seeing a response.
			<-r.Context().Done()
			return
		}
		w.WriteHeader(rec.Code)
	}, func(dir string, keys map[string]*mldsa.PublicKey) {
		nextKey = filepath.Join(dir, "rotated")
		check(t, exec.Command(filepath.Join(dir, "awaitok"), "keygen", nextKey, nextKey+".pub").Run())
		pub, err := os.ReadFile(nextKey + ".pub")
		check(t, err)
		keys["rotated"], err = mldsa.NewPublicKey(mldsa.MLDSA44(), pub)
		check(t, err)
	})
	id := s.pendingID(t, "demo", original)
	path := "/actions/" + id
	token := s.token(t, "human", "demo", nil)
	page := s.page(t, token, path, nil, "", 200)
	stale := decisionForm(t, page, "approve")
	s.page(t, s.token(t, "agent", "demo", nil), path+"/decision", stale, origin, 401)
	edit := decisionForm(t, page, "edit")
	edit.Set("edit:/title", "Edited")
	s.page(t, token, path+"/decision", edit, origin, 303)
	s.page(t, token, path+"/decision", stale, origin, 409)
	if s.pendingID(t, "demo", original) != id {
		t.Fatal("replay created another action")
	}
	conflict := s.submit(t, "demo", strings.Replace(original, "Hi", "Edited", 1))
	if !conflict.IsError || conflict.StructuredContent.Status != float64(409) {
		t.Fatal(conflict)
	}
	approval := decisionForm(t, s.page(t, token, path, nil, "", 200), "approve")
	s.page(t, token, path+"/decision", approval, origin, 303)
	var first receipt
	select {
	case first = <-receipts:
	case <-time.After(4 * time.Second):
		t.Fatal("missing initial delivery")
	}
	if first.code != 201 || first.key != id+".2" {
		t.Fatal(first.code, first.key)
	}
	s = restartReview(t, s, func(d obj) { d["signing_key_id"] = "rotated"; d["signing_key_file"] = nextKey })
	if replay := s.submit(t, "demo", original).StructuredContent; replay.ID != id || replay.Status != "approved" {
		t.Fatal(replay)
	}
	expectDelivery(t, s, id, "delivered")
	if len(receipts) != 1 {
		t.Fatalf("expected one replay, got %d", len(receipts))
	}
	second := <-receipts
	if !strings.Contains(first.input, `keyid="local"`) || !strings.Contains(second.input, `keyid="rotated"`) {
		t.Fatalf("unexpected key rotation %s to %s", first.input, second.input)
	}
	if second.code != 200 || second.key != first.key || second.signature == first.signature || second.at.Sub(first.at) < 900*time.Millisecond {
		t.Fatalf("incorrect replay: %d %s after %s", second.code, second.key, second.at.Sub(first.at))
	}
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 || notes[0] != (executor.Note{AccountID: "org-shared", Title: "Edited", Content: "Hello"}) {
		t.Fatal(notes)
	}
}

func noteReceiver(t *testing.T) (*service, *executor.Executor, chan string) {
	t.Helper()
	hashes := make(chan string, 8)
	s, receiver := serveNotes(t, func(receiver *executor.Executor, w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		hashes <- fmt.Sprintf("%x", sha256.Sum256(body))
		r.Body = io.NopCloser(bytes.NewReader(body))
		receiver.ServeHTTP(w, r)
	})
	return s, receiver, hashes
}
func TestDeliveryApprovedNotes(t *testing.T) {
	s, receiver, hashes := noteReceiver(t)
	decideDelivery(t, s, "local", "reject")
	for i, connection := range []string{"local", "private"} {
		id, hash := decideDelivery(t, s, connection, "approve")
		expectDelivery(t, s, id, "delivered")
		select {
		case got := <-hashes:
			if got != hash {
				t.Fatalf("received %s, approved %s", got, hash)
			}
		default:
			t.Fatal("missing webhook")
		}
		s = restartReview(t, s, func(obj) {})
		expectDelivery(t, s, id, "delivered")
		notes, err := receiver.Notes()
		check(t, err)
		if len(notes) != i+1 || notes[i] != (executor.Note{AccountID: []string{"org-shared", "example-private"}[i], Title: "Hi", Content: "Hello"}) {
			t.Fatal(notes)
		}
	}

	// Substitute a valid token for the other account after the receiver
	// has pinned each credential. Neither account may gain a note.
	check(t, os.WriteFile(filepath.Join(s.cmd.Dir, "local.token"), []byte("synthetic-private"), 0600))
	id, hash := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, id, "exhausted")
	if len(hashes) != 2 || <-hashes != hash || <-hashes != hash {
		t.Fatal("wrong-account delivery missing or changed")
	}
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 2 {
		t.Fatal(notes)
	}
}

func TestDeliveryAcknowledgment(t *testing.T) {
	codes := make(chan int, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/notes" {
			t.Error("followed redirect")
			w.WriteHeader(200)
			return
		}
		select {
		case code := <-codes:
			w.Header().Set("Location", "/elsewhere")
			w.WriteHeader(code)
		default:
			t.Error("unexpected delivery")
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(server.Close)
	s := launch(t, func(_ string, d obj) {
		d["connections"].(obj)["local"].(obj)["destination"] = server.URL + "/notes"
		d["actions"].([]any)[0].(obj)["max_attempts"] = 1
	})
	for _, code := range []int{200, 201, 202, 204, 302, 307, 400, 409, 429, 500} {
		codes <- code
		id, _ := decideDelivery(t, s, "local", "approve")
		want := "exhausted"
		if code == 200 || code == 201 {
			want = "delivered"
		}
		expectDelivery(t, s, id, want)
		if len(codes) > 0 {
			t.Fatalf("no request for %d", code)
		}
	}
}

func TestDeliverySuspendsOnAccountSwitch(t *testing.T) {
	received := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case received <- struct{}{}:
		default:
			t.Error("extra delivery")
		}
		<-release
	}))
	t.Cleanup(server.Close)
	defer close(release)
	s := launch(t, sharedReview, func(_ string, d obj) {
		d["actions"].([]any)[0].(obj)["timeout_seconds"] = 1
		d["connections"].(obj)["local"].(obj)["destination"] = server.URL + "/notes"
	})
	id, _ := decideDelivery(t, s, "local", "approve")
	select {
	case <-received:
	case <-time.After(4 * time.Second):
		t.Fatal("no initial attempt")
	}
	// Interrupt the in-flight delivery, then reassign the same local ID
	// at the same endpoint. The old approval cannot cover the new account.
	s = restartReview(t, s, func(d obj) { d["connections"].(obj)["local"].(obj)["external_account_id"] = "example-private" })
	expectDelivery(t, s, id, "suspended")
	if len(received) != 0 {
		t.Fatal("retried with changed account")
	}
}

func TestDeliveryRetrySchedule(t *testing.T) {
	times := make(chan time.Time, 5)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		times <- time.Now()
		if len(times) == 1 {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(429)
			return
		}
		w.WriteHeader(202)
	}))
	t.Cleanup(server.Close)
	s := launch(t, func(_ string, d obj) {
		d["connections"].(obj)["local"].(obj)["destination"] = server.URL + "/notes"
		a := d["actions"].([]any)[0].(obj)
		a["initial_backoff_seconds"] = 1
		a["max_backoff_seconds"] = 2
		a["max_attempts"] = 3
	})
	id, _ := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, id, "retrying")
	time.Sleep(2 * time.Second)
	s = restartReview(t, s, func(obj) {})
	expectDelivery(t, s, id, "exhausted")
	if len(times) != 3 {
		t.Fatalf("expected 3 attempts, got %d", len(times))
	}
	first, second, third := <-times, <-times, <-times
	if delay := second.Sub(first); delay < 3*time.Second || delay > 4*time.Second {
		t.Errorf("Retry-After delay %v", delay)
	}
	if delay := third.Sub(second); delay < time.Second || delay > 2500*time.Millisecond {
		t.Errorf("second backoff %v", delay)
	}
}

func TestCrashAfterExecutorCommit(t *testing.T) {
	receipts := make(chan string, 4)
	s, receiver := serveNotes(t, func(e *executor.Executor, w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, r)
		receipts <- r.Header.Get("Idempotency-Key")
		if rec.Code == 201 {
			<-r.Context().Done()
			return
		}
		w.WriteHeader(rec.Code)
	})
	id, _ := decideDelivery(t, s, "local", "approve")
	select {
	case key := <-receipts:
		if key != id+".1" {
			t.Fatal(key)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("executor did not receive request")
	}
	check(t, s.cmd.Process.Kill())
	if err := s.cmd.Wait(); err == nil {
		t.Fatal("expected forced termination")
	}
	s = serveFixture(t, s.cmd.Dir, s.key)
	expectDelivery(t, s, id, "delivered")
	if len(receipts) != 1 || <-receipts != id+".1" {
		t.Fatal("missing or inconsistent retry")
	}
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 {
		t.Fatalf("expected one effect, got %d", len(notes))
	}
}

func TestWritesDuringInFlightDelivery(t *testing.T) {
	started := make(chan struct{}, 2)
	resume := make(chan struct{})
	s, receiver := serveNotes(t, func(e *executor.Executor, w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-resume:
			e.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	}, func(_ string, d obj) {
		d["actions"].([]any)[0].(obj)["timeout_seconds"] = 10
	})
	id, _ := decideDelivery(t, s, "local", "approve")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery")
	}
	// The worker must release the only SQLite connection before waiting on HTTP.
	path := proposeReview(t, s, `{"title":"Parallel","content":"Second action"}`)
	token := s.token(t, "human", "demo", nil)
	page := s.page(t, token, path, nil, "", 200)
	s.page(t, token, path+"/decision", decisionForm(t, page, "reject"), origin, 303)
	expectReviewState(t, s, path, "rejected")
	close(resume)
	expectDelivery(t, s, id, "delivered")
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 || len(started) != 0 {
		t.Fatal("unexpected second delivery")
	}
}
