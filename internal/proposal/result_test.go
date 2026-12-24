package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"context"
	"crypto/ed25519"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDestinationGate(t *testing.T) {
	now := time.Now()
	g := destinationGate{policy: catalog.DeliveryPolicy{Parallel: 2, Failures: 2, Cooldown: 30}}
	g.active = 2
	if g.ready(now) {
		t.Fatal("exceeded limit")
	}
	g.finish(now, false)
	if !g.ready(now) {
		t.Fatal("opened early")
	}
	g.finish(now, false)
	if g.ready(now) || !g.ready(now.Add(30*time.Second)) {
		t.Fatal("incorrect cooldown")
	}
	g.active++
	if g.ready(now.Add(31 * time.Second)) {
		t.Fatal("second probe admitted")
	}
	g.finish(now.Add(31*time.Second), true)
	if !g.ready(now.Add(32*time.Second)) || g.failures != 0 {
		t.Fatal("probe did not restore delivery")
	}
}
func TestExecutionResult(t *testing.T) {
	d, err := catalog.Load("../../examples/config/accounts.json")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := reviewFixture(t)
	ctx := t.Context()
	pub, sk, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	clock := now
	c := d.Connections["personal"]
	c.ResultURL = "https://results.example.org/v1/results/personal"
	c.ExecutorAuth = catalog.ExecutorAuth{Mode: "signature", Fingerprint: "trusted", Verifier: webhook.Verifier{Profile: webhook.Ed25519, Ed25519Keys: map[string]ed25519.PublicKey{"old": pub, "new": pub}, KeyWindows: map[string]webhook.KeyWindow{"old": {NotAfter: now.Unix() + 10}, "new": {NotBefore: now.Unix()}}, Now: func() time.Time { return clock }}}
	d.Connections["personal"] = c
	a := d.Actions[0]
	a.Rules = []catalog.Rule{{ID: "allow", Role: "operator", Decision: "approve"}}
	d.Actions[0] = a
	owner := d.Roles["operator"][0]
	st, err := s.propose(ctx, owner, []string{"operator"}, a, "personal", c, map[string]any{"title": "note", "content": "test"}, "")
	if err != nil {
		t.Fatal(err)
	}
	v, err := loadDetail(ctx, s.db, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := s.Results(d)
	send := func(id, outcome string, want int) {
		t.Helper()
		signer := webhook.Signer{Profile: webhook.Ed25519, Ed25519KeyID: id, Ed25519Key: sk}
		r, err := signer.NewResultRequest(ctx, c.ResultURL, v.Envelope, outcome, now)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
	}
	send("old", "failed", 409)
	if _, err = s.db.Exec("UPDATE outbox SET delivery_status='delivered'"); err != nil {
		t.Fatal(err)
	}
	send("old", "failed", 201)
	send("new", "failed", 200)
	send("new", "succeeded", 409)
	clock = now.Add(11 * time.Second)
	send("old", "failed", 401)
	send("new", "failed", 200)
	st, err = s.lookup(ctx, owner, st.ID)
	if err != nil || st.ExecutionStatus != "failed" || st.DeliveryStatus != "delivered" {
		t.Fatal(st, err)
	}
	var count int
	if err = s.db.QueryRow("SELECT count(*) FROM audit WHERE event='execution_failed'").Scan(&count); err != nil || count != 1 {
		t.Fatal(count, err)
	}
}

func TestParallelDestinations(t *testing.T) {
	s, _ := reviewFixture(t)
	d, err := catalog.Load("../../examples/config/accounts.json")
	if err != nil {
		t.Fatal(err)
	}
	_, sk, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := make(chan string, 4)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- r.URL.Path
		if r.URL.Path == "/slow" {
			<-release
		}
		w.WriteHeader(201)
	}))
	defer server.Close()
	a := d.Actions[0]
	a.Rules = []catalog.Rule{{ID: "ok", Role: "operator", Decision: "approve"}}
	d.Actions[0] = a
	for _, id := range a.Connections {
		c := d.Connections[id]
		c.Auth = webhook.Credential{Mode: "signature"}
		c.Destination = server.URL + "/slow"
		if id == "archive" {
			c.Destination = server.URL + "/fast"
		}
		c.SignatureProfile = webhook.Ed25519
		d.Connections[id] = c
		_, err = s.propose(t.Context(), d.Roles["operator"][0], []string{"operator"}, a, id, c, map[string]any{"title": "test", "content": "test"}, "")
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- s.Deliver(ctx, t.Context(), d, map[string]webhook.Signer{webhook.Ed25519: {Profile: webhook.Ed25519, Ed25519KeyID: "key", Ed25519Key: sk}})
	}()
	defer func() {
		cancel()
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	seen := map[string]bool{}
	for range 2 {
		select {
		case name := <-calls:
			seen[name] = true
		case <-time.After(4 * time.Second):
			t.Fatal("unrelated destination blocked")
		}
	}
	if !seen["/fast"] || !seen["/slow"] {
		t.Fatal(seen)
	}
	select {
	case name := <-calls:
		t.Fatal("limit bypassed", name)
	case <-time.After(200 * time.Millisecond):
	}
}
