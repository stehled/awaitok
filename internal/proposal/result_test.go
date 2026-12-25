package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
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
	for _, outcome := range []string{"succeeded", "failed", "soft_then_success", "soft_exhausted"} {
		t.Run(outcome, func(t *testing.T) { checkExecutionResult(t, outcome) })
	}
}
func checkExecutionResult(t *testing.T, outcome string) {
	soft := outcome == "soft_then_success" || outcome == "soft_exhausted"
	exhaust := outcome == "soft_exhausted"
	if soft {
		outcome = "succeeded"
	}
	opposite := "succeeded"
	if outcome == "succeeded" {
		opposite = "failed"
	}
	received := make(chan map[string]string, 2)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if r.Header.Get("AwaitOK-Event-ID") != body["action_id"]+".1" {
			t.Error("wrong notification ID")
		}
		received <- body
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	d, err := catalog.Load("../../examples/config/accounts.json")
	if err != nil {
		t.Fatal(err)
	}
	s, _ := reviewFixture(t)
	if err = s.ConfigureRetention(d); err != nil {
		t.Fatal(err)
	}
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
	n := catalog.Notification{Provider: "webhook", URL: endpoint.URL, Types: []string{a.Type}, Events: []string{"execution.failed", "execution.succeeded"}, Connections: []string{"personal"}, Proposer: &owner, TimeoutSeconds: 3, MaxAttempts: 3}
	other := n
	other.Proposer = &catalog.Principal{Issuer: owner.Issuer, Subject: "different"}
	otherIssuer := n
	otherIssuer.Proposer = &catalog.Principal{Issuer: "different", Subject: owner.Subject}
	team := n
	team.Connections = []string{"team"}
	d.Notifications = map[string]catalog.Notification{"workflow": n, "other": other, "issuer": otherIssuer, "team": team}
	if err = s.ConfigureNotifications(d); err != nil {
		t.Fatal(err)
	}
	st, err := s.propose(ctx, owner, []string{"operator"}, a, "personal", c, map[string]any{"title": "note", "content": "test"}, "")
	if err != nil {
		t.Fatal(err)
	}
	v, _, err := s.claim(ctx, d, actionsByType(d), "[]", "{}")
	if err != nil {
		t.Fatal(err)
	}
	h := s.Results(d)
	send := func(id, outcome string, want int, message ...string) {
		t.Helper()
		signer := webhook.Signer{Profile: webhook.Ed25519, Ed25519KeyID: id, Ed25519Key: sk}
		r, err := signer.NewResultRequest(ctx, c.ResultURL, v.Envelope, outcome, now, message...)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
	}
	send("old", outcome, 409)
	if err = s.finishAttempt(ctx, v, 1, "delivered", 0, 200); err != nil {
		t.Fatal(err)
	}
	if soft {
		first := v
		if first.Envelope.ExecutionID == "" {
			t.Fatal("missing execution id")
		}
		send("old", "soft_fail", 201)
		send("old", "soft_fail", 200)
		send("old", "succeeded", 409)
		st, err = s.lookup(ctx, owner, st.ID)
		if err != nil || st.DeliveryStatus != "retrying" || st.ExecutionStatus != "" {
			t.Fatal(st, err)
		}
		var attempts int
		var due int64
		if err = s.db.QueryRow("SELECT attempts,next_attempt_at FROM outbox").Scan(&attempts, &due); err != nil || attempts != 1 || due <= 0 {
			t.Fatal(attempts, due, err)
		}
		if _, err = s.db.Exec("UPDATE outbox SET next_attempt_at=0"); err != nil {
			t.Fatal(err)
		}
		var attempt int
		v, attempt, err = s.claim(ctx, d, actionsByType(d), "[]", "{}")
		if err != nil || attempt != 2 || v.Envelope.ExecutionID == first.Envelope.ExecutionID || v.Hash != first.Hash {
			t.Fatal("incorrect soft retry", attempt, err)
		}
		second := v
		if err = s.finishAttempt(ctx, v, attempt, "retrying", 0, 503); err != nil {
			t.Fatal(err)
		}
		v, attempt, err = s.claim(ctx, d, actionsByType(d), "[]", "{}")
		if err != nil || attempt != 3 || v.Envelope.ExecutionID != second.Envelope.ExecutionID {
			t.Fatal("transport retry changed execution", attempt, err)
		}
		if err = s.finishAttempt(ctx, v, attempt, "delivered", 0, 201); err != nil {
			t.Fatal(err)
		}
		current := v
		v = first
		send("new", "soft_fail", 200)
		send("new", "failed", 409)
		v = current
		if exhaust {
			send("new", "soft_fail", 201)
			send("new", "soft_fail", 200)
			st, err = s.lookup(ctx, owner, st.ID)
			if err != nil || st.DeliveryStatus != "exhausted" || st.ExecutionStatus != "" {
				t.Fatal(st, err)
			}
			return
		}
	}
	if outcome == "failed" {
		send("old", "hard_fail", 201, "Card declined")
		var note string
		if err = s.db.QueryRow("SELECT m.message FROM execution_messages m JOIN audit a ON a.id=m.audit_id WHERE a.event='execution_failed'").Scan(&note); err != nil || note != "Card declined" {
			t.Fatal(note, err)
		}
		send("old", "soft_fail", 409)
	} else {
		send("old", outcome, 201)
	}
	send("new", outcome, 200)
	send("new", opposite, 409)
	clock = now.Add(11 * time.Second)
	send("old", outcome, 401)
	send("new", outcome, 200)
	st, err = s.lookup(ctx, owner, st.ID)
	if err != nil || st.ExecutionStatus != outcome || st.DeliveryStatus != "delivered" {
		t.Fatal(st, err)
	}
	var count int
	if err = s.db.QueryRow("SELECT count(*) FROM notifications").Scan(&count); err != nil || count != 1 {
		t.Fatal("expected exactly one matching notification", count, err)
	}
	// A broader filter must not claim a pending event from the previous route.
	broad := n
	broad.Proposer = nil
	d.Notifications["workflow"] = broad
	if err = s.ConfigureNotifications(d); err != nil {
		t.Fatal(err)
	}
	if _, err = s.claimNotification(ctx, d.Access.UI.Host, "workflow", broad); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("rerouted queued event", err)
	}
	d.Notifications["workflow"] = n
	if err = s.ConfigureNotifications(d); err != nil {
		t.Fatal(err)
	}
	worker, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- s.publish(worker, d.Access.UI.Host, "workflow", n) }()
	defer func() {
		stop()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	}()
	select {
	case event := <-received:
		if event["action_id"] != st.ID || event["event"] != "execution."+outcome || len(event) != 5 {
			t.Fatal(event)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing workflow webhook")
	}
	if err = s.db.QueryRow("SELECT count(*) FROM audit WHERE event=?", "execution_"+outcome).Scan(&count); err != nil || count != 1 {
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
