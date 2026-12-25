package main_test

import (
	"awaitok/examples/local/executor"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func operationRoles(_ string, d obj) {
	for _, name := range []string{"auditor", "responder", "typeOnly", "connectionOnly", "proposer", "approver"} {
		d["roles"].(obj)[name] = []obj{{"issuer": issuer, "subject": name}}
	}
	a := d["actions"].([]any)[0].(obj)
	a["max_attempts"] = 1
	a["grants"] = obj{"propose": []string{"operator", "proposer"}, "approve": []string{"operator", "approver"}, "history": []string{"auditor", "typeOnly"}, "retry": []string{"responder", "typeOnly"}}
	d["connections"].(obj)["local"].(obj)["grants"] = obj{"use": []string{"operator", "proposer"}, "approve": []string{"operator", "approver"}, "history": []string{"auditor", "connectionOnly"}, "retry": []string{"responder", "connectionOnly"}}
}

func TestOperationHistory(t *testing.T) {
	s := launch(t, operationRoles)
	id, hash := decideDelivery(t, s, "local", "reject")
	s.page(t, s.token(t, "human", "approver", nil), "/actions/"+id, nil, "", 403)
	path := "/history/" + id
	for _, name := range []string{"typeOnly", "connectionOnly", "proposer", "approver", "viewer"} {
		user := s.token(t, "human", name, nil)
		s.page(t, user, "/history", nil, "", 403)
		s.page(t, user, path, nil, "", 403)
	}
	// A retry grant alone reveals nothing about an action without a delivery.
	responder := s.token(t, "human", "responder", nil)
	if list := s.page(t, responder, "/history", nil, "", 200); strings.Contains(list, id) || strings.Contains(list, "rejected") {
		t.Fatal(list)
	}
	s.page(t, responder, path, nil, "", 403)
	auditor := s.token(t, "human", "auditor", nil)
	if !strings.Contains(s.page(t, auditor, "/history", nil, "", 200), path) {
		t.Fatal("missing history link")
	}
	page := s.page(t, auditor, path, nil, "", 200)
	for _, want := range []string{"rejected", "demo", "Revision 1", hash, "Contract", "Configuration", "Hello"} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing %s in %s", want, page)
		}
	}
}

func retryForm(t *testing.T, page string) url.Values {
	t.Helper()
	_, tail, _ := strings.Cut(page, `name="csrf" value="`)
	token, _, _ := strings.Cut(tail, `"`)
	if token == "" {
		t.Fatal("missing retry control", page)
	}
	return url.Values{"csrf": {token}}
}

func TestOperationRetry(t *testing.T) {
	s := launch(t, operationRoles)
	id, hash := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, id, "exhausted")
	path := "/history/" + id
	user := s.token(t, "human", "responder", nil)
	if !strings.Contains(s.page(t, user, "/history?status=approved&execution=exhausted", nil, "", 200), path) {
		t.Fatal("missing failed delivery")
	}
	if strings.Contains(s.page(t, user, "/history?execution=delivered", nil, "", 200), path) {
		t.Fatal("execution filter ignored")
	}
	page := s.page(t, user, path, nil, "", 200)
	for _, secret := range []string{"Hello", hash, "demo", s.target} {
		if strings.Contains(page, secret) {
			t.Fatalf("exposed %s in %s", secret, page)
		}
	}
	if !strings.Contains(page, "exhausted") || !strings.Contains(page, "HTTP 404") {
		t.Fatal(page)
	}
	form := retryForm(t, page)
	for _, name := range []string{"auditor", "typeOnly", "connectionOnly", "proposer", "approver", "viewer"} {
		denied := s.token(t, "human", name, nil)
		if name != "auditor" {
			s.page(t, denied, "/history", nil, "", 403)
			s.page(t, denied, path, nil, "", 403)
		}
		s.page(t, denied, path+"/retry", form, origin, 403)
	}
	auditor := s.token(t, "human", "auditor", nil)
	before := s.page(t, auditor, path, nil, "", 200)
	if strings.Contains(before, "/retry") || strings.Contains(before, "delivery retried") {
		t.Fatal(before)
	}
	s.page(t, user, path+"/retry", form, "", 403)
	s.page(t, user, path+"/retry", url.Values{"csrf": {"forged"}}, origin, 403)
	s.page(t, user, path+"/retry", url.Values{"csrf": form["csrf"], "destination": {"other"}}, origin, 403)
	s.page(t, user, path+"/retry", form, origin, 303)
	expectDelivery(t, s, id, "exhausted")
	s.page(t, user, path+"/retry", form, origin, 403)
	after := s.page(t, auditor, path, nil, "", 200)
	if strings.Count(after, "delivery retried") != 1 || !strings.Contains(after, "responder") || strings.Count(after, "HTTP 404") != 2 {
		t.Fatal(after)
	}
}

func TestOperationTargetRecovery(t *testing.T) {
	keys := make(chan string, 5)
	s, receiver := serveNotes(t, func(e *executor.Executor, w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get("Idempotency-Key")
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, r)
		if len(keys) <= 2 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(rec.Code)
	})
	id, _ := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, id, "exhausted")
	target := s.target
	changed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("rerouted approved work") }))
	t.Cleanup(changed.Close)
	s = restartReview(t, s, func(d obj) { d["connections"].(obj)["local"].(obj)["destination"] = changed.URL + "/notes" })
	expectDelivery(t, s, id, "suspended")
	path := "/history/" + id
	user := s.token(t, "human", "demo", nil)
	page := s.page(t, user, path, nil, "", 200)
	if strings.Contains(page, "Retry delivery") || !strings.Contains(page, "fresh human approval") {
		t.Fatal(page)
	}
	s.page(t, user, path+"/retry", url.Values{"csrf": {"forged"}}, origin, 403)
	s = restartReview(t, s, func(d obj) { d["connections"].(obj)["local"].(obj)["destination"] = target })
	expectDelivery(t, s, id, "suspended")
	user = s.token(t, "human", "demo", nil)
	form := retryForm(t, s.page(t, user, path, nil, "", 200))
	s.page(t, user, path+"/retry", form, origin, 303)
	expectDelivery(t, s, id, "delivered")
	if len(keys) != 3 || <-keys != id+".1" || <-keys != id+".1" || <-keys != id+".1" {
		t.Fatal("unexpected attempts or changed delivery key")
	}
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 || notes[0].Content != "Hello" {
		t.Fatal(notes)
	}
}

func TestOperationPrivateConnection(t *testing.T) {
	s := launch(t, sharedReview, func(_ string, d obj) { d["actions"].([]any)[0].(obj)["max_attempts"] = 1 })
	local, _ := decideDelivery(t, s, "local", "approve")
	private, _ := decideDelivery(t, s, "private", "approve")
	expectDelivery(t, s, private, "exhausted")
	user := s.token(t, "human", "demo", nil)
	list := s.page(t, user, "/history", nil, "", 200)
	if !strings.Contains(list, local) || strings.Contains(list, private) {
		t.Fatal(list)
	}
	s.page(t, user, "/history/"+private, nil, "", 403)
	s.page(t, user, "/delivery", nil, "", 404)
	form := retryForm(t, s.page(t, user, "/history/"+local, nil, "", 200))
	s.page(t, user, "/history/"+private+"/retry", form, origin, 403)
}
