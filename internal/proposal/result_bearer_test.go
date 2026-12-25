package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBearerResult(t *testing.T) {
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
	signer := webhook.Signer{Profile: webhook.Ed25519, Ed25519KeyID: "demo", Ed25519Key: sk}
	delivered := make(chan webhook.Envelope, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verifier := webhook.Verifier{Profile: webhook.Ed25519, TargetURI: "http://" + r.Host + "/job", Ed25519Keys: map[string]ed25519.PublicKey{"demo": pub}}
		got, _, err := verifier.Verify(r)
		if err != nil {
			t.Error(err)
			w.WriteHeader(401)
			return
		}
		delivered <- got
		w.WriteHeader(201)
	}))
	defer server.Close()
	c := d.Connections["personal"]
	c.SignatureProfile = webhook.Ed25519
	c.Destination = server.URL + "/job"
	c.ResultURL = "https://results.example.org/v1/results/personal"
	c.ExecutorAuth.Mode = "bearer"
	c.ResultTokenTTL = 3600
	d.Connections["personal"] = c
	other := c
	other.ResultURL = "https://results.example.org/v1/results/team"
	d.Connections["team"] = other
	a := d.Actions[0]
	a.Rules = []catalog.Rule{{ID: "ok", Role: "operator", Decision: "approve"}}
	d.Actions[0] = a
	owner := d.Roles["operator"][0]
	st, err := s.propose(ctx, owner, []string{"operator"}, a, "personal", c, map[string]any{"title": "t", "content": "body"}, "")
	if err != nil {
		t.Fatal(err)
	}
	h := s.Results(d)
	deliver := func() webhook.Envelope {
		t.Helper()
		v, attempt, err := s.claim(ctx, d, actionsByType(d), "[]", "{}")
		if err != nil {
			t.Fatal(err)
		}
		code, _ := s.send(ctx, server.Client(), v, c, signer, time.Second*3)
		if code != 201 {
			t.Fatal(code)
		}
		if err = s.finishAttempt(ctx, v, attempt, "delivered", 0, code); err != nil {
			t.Fatal(err)
		}
		e := <-delivered
		raw, err := json.Marshal(e)
		if err != nil || !strings.HasPrefix(e.ResultAccess.Token, "akr_") || strings.Contains(string(raw), e.ResultAccess.Token) {
			t.Fatal("missing or exposed result token")
		}
		return e
	}
	c.ResultTimeout = 10
	d.Connections["personal"] = c
	d.Notifications = map[string]catalog.Notification{"ops": {Events: []string{"execution.overdue"}, Types: []string{a.Type}}}
	if err = s.ConfigureNotifications(d); err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigureRetention(d); err != nil {
		t.Fatal(err)
	}
	first := deliver()
	// The acknowledgment alone must not count as execution.
	page := func(path, expected string) {
		t.Helper()
		review, err := Review(d, s, func(*http.Request) (catalog.Principal, error) { return owner, nil })
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		review.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), expected) || strings.Contains(w.Body.String(), `data-state="executed"`) {
			t.Fatal(path, w.Code, w.Body.String())
		}
	}
	page("/history?execution=delivered", st.ID)
	page("/history/"+st.ID, "Waiting for it to confirm execution")
	page("/history?execution=executed", "No actions to show")
	if err = s.ConfigureRetention(d); err != nil {
		t.Fatal(err)
	}
	if err = s.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if metrics, err := s.Metrics(ctx); err != nil || !strings.Contains(metrics, "awaitok_executions_overdue 0") {
		t.Fatal(metrics, err)
	}
	if _, err = s.db.Exec("UPDATE result_deadlines SET due=due-11000"); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = s.cleanup(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var notices int
	if err = s.db.QueryRow("SELECT count(*) FROM notifications WHERE event='execution.overdue'").Scan(&notices); err != nil || notices != 1 {
		t.Fatal(notices, err)
	}
	if m, err := s.Metrics(ctx); err != nil || !strings.Contains(m, "awaitok_executions_overdue 1") {
		t.Fatal(m, err)
	}

	review, err := Review(d, s, func(*http.Request) (catalog.Principal, error) { return owner, nil })
	if err != nil {
		t.Fatal(err)
	}
	checkPage := func(path, expected string) {
		t.Helper()
		w := httptest.NewRecorder()
		review.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || !strings.Contains(w.Body.String(), expected) {
			t.Fatalf("%s status %d missing %s", path, w.Code, expected)
		}
	}
	checkPage("/history?status=approved&execution=overdue", st.ID)
	checkPage("/history/"+st.ID, "no execution result arrived in time")
	checkPage("/history/"+st.ID, "Delivery · HTTP 201")
	if current, err := s.lookup(ctx, owner, st.ID); err != nil || current.DeliveryStatus != "delivered" || current.ExecutionStatus != "" {
		t.Fatal(current, err)
	}
	send := func(e webhook.Envelope, outcome string, change func(*http.Request), expected int) {
		t.Helper()
		r, err := e.NewBearerResultRequest(ctx, c.ResultURL, outcome, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if change != nil {
			change(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != expected {
			t.Fatalf("got %d want %d", w.Code, expected)
		}
	}
	send(first, "succeeded", func(r *http.Request) { r.Header.Del("Authorization") }, 401)
	send(first, "succeeded", func(r *http.Request) { r.Header.Add("Authorization", r.Header.Get("Authorization")) }, 401)
	send(first, "succeeded", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+newToken("akd_")) }, 401)
	send(first, "succeeded", func(r *http.Request) { r.URL.Path = "/v1/results/team" }, 401)
	send(first, "succeeded", func(r *http.Request) { r.Header.Set("AwaitOK-Execution-ID", newToken("ake_")) }, 401)
	signed := c
	signed.ExecutorAuth.Mode = "signature"
	d.Connections["personal"] = signed
	send(first, "succeeded", nil, 401)
	d.Connections["personal"] = c
	report := func(body string) func(*http.Request) {
		return func(r *http.Request) { r.Body = io.NopCloser(strings.NewReader(body)) }
	}
	send(first, "soft_fail", report(`{"outcome":"soft_fail","detail":"x"}`), 400)
	send(first, "soft_fail", report(`{"outcome":"soft_fail","message":1}`), 400)
	send(first, "soft_fail", report(`{"outcome":"soft_fail","message":"a","message":"b"}`), 400)
	send(first, "soft_fail", report(`{"message":"no outcome"}`), 400)
	send(first, "soft_fail", report(`{"outcome":"soft_fail","message":"Rate <limited>\u0000`+strings.Repeat("é", 2000)+`"}`), 201)
	send(first, "soft_fail", report(`{"outcome":"soft_fail","message":"changed later"}`), 200)
	checkPage("/history/"+st.ID, "Rate &lt;limited&gt;é")
	var note string
	if err = s.db.QueryRow("SELECT message FROM execution_messages").Scan(&note); err != nil || len([]rune(note)) != webhook.MaxResultMessage || !strings.HasSuffix(note, "é…") {
		t.Fatal(note, err)
	}
	auditors := d.Actions[0].Grants["history"]
	delete(d.Actions[0].Grants, "history")
	w := httptest.NewRecorder()
	review.ServeHTTP(w, httptest.NewRequest("GET", "/history/"+st.ID, nil))
	if w.Code != 200 || strings.Contains(w.Body.String(), "Rate") {
		t.Fatal("retry grant exposed the message", w.Code)
	}
	d.Actions[0].Grants["history"] = auditors
	if _, err = s.db.Exec("UPDATE outbox SET next_attempt_at=0"); err != nil {
		t.Fatal(err)
	}
	second := deliver()
	if first.ExecutionID == second.ExecutionID || first.ResultAccess.Token == second.ResultAccess.Token {
		t.Fatal("reused old grant")
	}
	send(first, "succeeded", nil, 409)
	send(second, "succeeded", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+first.ResultAccess.Token) }, 401)
	send(second, "succeeded", nil, 201)
	send(second, "succeeded", nil, 200)
	send(second, "hard_fail", nil, 409)
	checkPage("/history?execution=executed", st.ID)
	checkPage("/history/"+st.ID, `data-state="executed"`)
	checkPage("/history?execution=overdue", "No actions to show")
	if m, err := s.Metrics(ctx); err != nil || !strings.Contains(m, "awaitok_executions_overdue 0") {
		t.Fatal(m, err)
	}
	st, err = s.lookup(ctx, owner, st.ID)
	if err != nil || st.ExecutionStatus != "succeeded" {
		t.Fatal(st, err)
	}
	if _, err = s.db.Exec("UPDATE result_grants SET expires=0"); err != nil {
		t.Fatal(err)
	}
	send(second, "succeeded", nil, 401)
	if err = s.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRow("SELECT count(*) FROM result_grants").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
