package main_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEvaluate(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "awaitok")
	check(t, exec.Command("go", "build", "-o", bin, ".").Run())
	run := func(success bool, args ...string) string {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if (err == nil) != success {
			t.Fatalf("%v: %s (%v)", args, out, err)
		}
		return string(out)
	}
	run(true, "init")
	read := func(name string) obj {
		b, e := os.ReadFile(filepath.Join(dir, name))
		check(t, e)
		var o obj
		check(t, json.Unmarshal(b, &o))
		return o
	}
	write := func(name string, v any) []byte {
		b, e := json.Marshal(v)
		check(t, e)
		check(t, os.WriteFile(filepath.Join(dir, name), b, 0600))
		return b
	}
	d := read("deployment.json")
	a := d["actions"].([]any)[0].(obj)
	c := read("note.create.json")
	c["inputSchema"].(obj)["properties"].(obj)["amount"] = obj{"type": "integer"}
	a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(write("note.create.json", c)))
	cond := obj{"path": "/amount", "op": "lte", "value": 9007199254740992}
	rule := obj{"id": "small", "decision": "approve", "role": "operator", "conditions": []obj{cond}}
	a["rules"] = []obj{rule}
	write("deployment.json", d)
	for _, tc := range []struct {
		n        int
		decision string
	}{{9007199254740992, "approve"}, {9007199254740993, "manual"}} {
		write("payload.json", obj{"title": "Test", "content": "Body", "amount": tc.n})
		out := run(true, "evaluate", "--type", "note.create", "--role", "operator", "--payload", "payload.json")
		if !strings.Contains(out, `"decision":"`+tc.decision+`"`) || !strings.Contains(out, "small") {
			t.Fatal(out)
		}
	}
	c["inputSchema"].(obj)["properties"].(obj)["amount"] = obj{"type": "number"}
	a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(write("note.create.json", c)))
	write("deployment.json", d)
	write("payload.json", obj{"title": "Test", "content": "Body", "amount": json.Number("1e10000000")})
	run(false, "evaluate", "--type", "note.create", "--role", "operator", "--payload", "payload.json")
	write("payload.json", obj{"title": "Test", "content": "Body", "amount": json.Number("1e400")})
	if out := run(true, "evaluate", "--type", "note.create", "--role", "operator", "--payload", "payload.json"); !strings.Contains(out, `"decision":"manual"`) {
		t.Fatal(out)
	}
	if _, err := os.Stat(filepath.Join(dir, "awaitok.db")); !os.IsNotExist(err) {
		t.Fatal("simulation created a database")
	}
	for _, bad := range []obj{
		{"path": "/unknown", "op": "eq", "value": "1"},
		{"path": "/amount", "op": "eq", "value": "1"},
		{"path": "/amount", "op": "in", "value": []any{1, "1"}},
		{"path": "/title", "op": "lte", "value": "hello"},
	} {
		rule["conditions"] = []obj{bad}
		write("deployment.json", d)
		run(false, "validate")
	}
	delete(rule, "conditions")
	delete(rule, "role")
	write("deployment.json", d)
	run(false, "validate")
	grant := obj{"id": "grant", "decision": "approve", "role": "operator"}
	for _, op := range []string{"neq", "not_in", "in", "gt", "gte", "lt", "lte", "eq"} {
		var value any = 10
		if op == "in" || op == "not_in" {
			value = []int{9, 10}
		}
		guard := obj{"id": "first", "decision": "reject", "conditions": []obj{{"path": "/amount", "op": op, "value": value}}}
		manual := obj{"id": "pause", "decision": "manual", "conditions": []obj{{"path": "/title", "op": "in", "value": []string{"Test"}}}}
		for _, rules := range [][]obj{{grant, manual, guard, {"id": "second", "decision": "reject", "conditions": guard["conditions"]}}, {guard, manual, grant}} {
			a["rules"] = rules
			write("deployment.json", d)
			payload := obj{"title": "Test", "content": "Body"}
			for _, n := range []int{0, 10} {
				want := "blocked"
				if n != 0 {
					payload["amount"] = n
					want = "reject"
					if op == "neq" || op == "not_in" || op == "gt" || op == "lt" {
						want = "manual"
					}
				}
				write("payload.json", payload)
				out := run(true, "evaluate", "--type", "note.create", "--role", "operator", "--payload", "payload.json")
				if !strings.Contains(out, `"decision":"`+want+`"`) || want == "reject" && !strings.Contains(out, `"rule_id":"first"`) {
					t.Fatalf("%s: %s", op, out)
				}
			}
		}
	}
}

func TestPolicyDecisions(t *testing.T) {
	events := make(chan notice, 10)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { captureNotice(t, events, r) }))
	defer server.Close()
	file := notificationURL(t, server.URL)

	s, receiver, _ := noteReceiver(t)
	s = restartReview(t, s, func(d obj) {
		d["notifications"] = obj{"team": obj{"provider": "webhook", "url_file": file, "events": []string{"action.pending", "action.approved", "action.rejected", "delivery.delivered"}}}
		d["actions"].([]any)[0].(obj)["rules"] = []obj{
			{"id": "trusted", "decision": "approve", "identity": obj{"issuer": issuer, "subject": "demo"}},
			{"id": "private-threshold", "decision": "reject", "conditions": []obj{{"path": "/title", "op": "eq", "value": "forbidden"}}, "public_message": "Choose another title"},
		}
	})
	got := s.submit(t, "demo", original).StructuredContent
	if got.Status != "approved" {
		t.Fatal(got)
	}
	expectDelivery(t, s, got.ID, "delivered")
	if replay := s.submit(t, "demo", original).StructuredContent; replay != got {
		t.Fatal(replay)
	}
	verifyNotice := func(id, event, seq string) {
		t.Helper()
		n := receiveNotice(t, events)
		if n.Body["action_id"] != id || n.Body["event"] != event || n.Header.Get("AwaitOK-Sequence") != seq || len(n.Body) != 5 {
			t.Fatal(n)
		}
	}
	verifyNotice(got.ID, "action.approved", "1")
	verifyNotice(got.ID, "delivery.delivered", "2")
	history := s.page(t, s.token(t, "human", "demo", nil), "/history/"+got.ID, nil, "", 200)
	if strings.Count(history, "Rule · trusted") != 1 || !strings.Contains(history, "approved · Revision 1") {
		t.Fatal(history)
	}
	token := s.token(t, "agent", "demo", nil)
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"propose_note_create","arguments":{"connection":"local","request_id":"blocked","payload":{"title":"forbidden","content":"Body"}}}}`
	for i := 0; i < 3; i++ {
		body := request(t, s.mcp, "mcp.example.org", token, call, 200)
		for _, want := range []string{"policy_rejected", "Choose another title", `"status":"rejected"`} {
			if !strings.Contains(body, want) {
				t.Fatal(body)
			}
		}
		if strings.Contains(body, "private-threshold") || strings.Contains(body, "forbidden") {
			t.Fatal(body)
		}
		if i == 1 {
			_, rest, _ := strings.Cut(body, `"action_id":"`)
			id, _, _ := strings.Cut(rest, `"`)
			verifyNotice(id, "action.rejected", "1")
			history := s.page(t, s.token(t, "human", "demo", nil), "/history/"+id, nil, "", 200)
			if strings.Count(history, "Rule · private-threshold") != 1 || !strings.Contains(history, "rejected · Revision 1") {
				t.Fatal(history)
			}
			call = fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_action","arguments":{"action_id":%q}}}`, id)
		}
	}
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 || notes[0].Title != "Hi" {
		t.Fatal(notes)
	}
}

func TestPolicyCorrection(t *testing.T) {
	t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -tags=reviewclock")
	var clock string
	s := launch(t, func(dir string, d obj) {
		clock = filepath.Join(dir, "review.clock")
		check(t, os.WriteFile(clock, []byte("2030-01-01T00:00:00Z"), 0600))
		file := filepath.Join(dir, "note.create.json")
		b, e := os.ReadFile(file)
		check(t, e)
		var c obj
		check(t, json.Unmarshal(b, &c))
		c["inputSchema"].(obj)["required"] = []string{"title"}
		b, e = json.Marshal(c)
		check(t, e)
		check(t, os.WriteFile(file, b, 0600))
		a := d["actions"].([]any)[0].(obj)
		a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(b))
		a["rules"] = []obj{
			{"id": "grant", "decision": "approve", "role": "operator"},
			{"id": "missing-category", "decision": "reject", "identity": obj{"issuer": issuer, "subject": "demo"}, "conditions": []obj{{"path": "/content", "op": "not_in", "value": []string{"safe"}}}},
		}
	})
	user := s.token(t, "human", "other", nil)
	for _, op := range []string{"reject", "edit"} {
		path := proposeReview(t, s, `{"title":"Test"}`)
		expectReviewState(t, s, path, "blocked")
		page := s.page(t, user, path, nil, "", 200)
		if !strings.Contains(page, "missing-category") || strings.Contains(page, `value="approve"`) {
			t.Fatal(page)
		}
		s.page(t, user, path+"/decision", decisionForm(t, page, "approve"), origin, 409)
		form := decisionForm(t, page, op)
		if op == "reject" {
			s.page(t, user, path+"/decision", form, origin, 303)
			expectReviewState(t, s, path, "rejected")
			continue
		}
		form.Set("edit:/title", "Changed")
		s.page(t, user, path+"/decision", form, origin, 422)
		form.Set("edit:/content", `"bad"`)
		s.page(t, user, path+"/decision", form, origin, 422)
		form.Set("edit:/content", `"safe"`)
		s.page(t, user, path+"/decision", form, origin, 303)
		expectReviewState(t, s, path, "pending")
		s.page(t, user, path+"/decision", decisionForm(t, page, "approve"), origin, 409)
		page = s.page(t, user, path, nil, "", 200)
		form = decisionForm(t, page, "edit")
		form.Set("edit:/content", "bad")
		s.page(t, user, path+"/decision", form, origin, 422)
		s.page(t, user, path+"/decision", decisionForm(t, page, "approve"), origin, 303)
		expectReviewState(t, s, path, "approved")
	}

	path := proposeReview(t, s, `{"title":"Test"}`)
	check(t, os.WriteFile(clock+".tmp", []byte("2030-01-01T01:00:00Z"), 0600))
	check(t, os.Rename(clock+".tmp", clock))
	expectReviewState(t, s, path, "expired")
	path = proposeReview(t, s, `{"title":"Test"}`)
	var rules any
	s = restartReview(t, s, func(d obj) { a := d["actions"].([]any)[0].(obj); rules = a["rules"]; a["rules"] = []obj{} })
	s = restartReview(t, s, func(d obj) { d["actions"].([]any)[0].(obj)["rules"] = rules })
	if page := s.page(t, user, path, nil, "", 200); strings.Contains(page, "<form") || !strings.Contains(page, "new proposal") {
		t.Fatal(page)
	}
}

func TestPolicyRechecksOriginalProposer(t *testing.T) {
	s := launch(t, func(_ string, d obj) {
		d["actions"].([]any)[0].(obj)["rules"] = []obj{{"id": "restricted", "decision": "reject", "role": "viewer"}}
	})
	path := proposeReview(t, s, `{"title":"Test","content":"Body"}`)
	s = restartReview(t, s, func(d obj) { d["roles"].(obj)["viewer"] = []obj{{"issuer": issuer, "subject": "demo"}} })
	user := s.token(t, "human", "other", nil)
	page := s.page(t, user, path, nil, "", 200)
	s.page(t, user, path+"/decision", decisionForm(t, page, "approve"), origin, 409)
	expectReviewState(t, s, path, "pending")
}
