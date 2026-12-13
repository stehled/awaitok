package main_test

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOriginalDeadline(t *testing.T) {
	t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -tags=reviewclock")
	var clock string
	setTime := func(at string) {
		check(t, os.WriteFile(clock+".tmp", []byte("2030-01-01T00:00:"+at+"Z"), 0600))
		check(t, os.Rename(clock+".tmp", clock))
	}
	s := launch(t, func(dir string, d obj) {
		clock = filepath.Join(dir, "review.clock")
		setTime("00")
		d["actions"].([]any)[0].(obj)["approval_ttl_seconds"] = 10
	})
	user := s.token(t, "human", "demo", nil)
	path := "/actions/" + s.pendingID(t, "demo", original)
	page := func() string { return s.page(t, user, path, nil, "", 200) }
	setTime("09.999")
	edit := decisionForm(t, page(), "edit")
	edit.Set("edit:/title", "Last edit")
	s.page(t, user, path+"/decision", edit, origin, 303)
	latest := page()
	setTime("10")
	// The history page can be the first read after the deadline, before cleanup.
	history := "/history/" + strings.TrimPrefix(path, "/actions/")
	if !strings.Contains(s.page(t, user, history, nil, "", 200), "expired") {
		t.Fatal("history showed overdue action as open")
	}
	if p := page(); !strings.Contains(p, "expired") || strings.Contains(p, "<form") {
		t.Fatal("overdue detail still open")
	}
	if strings.Contains(s.page(t, user, "/", nil, "", 200), path) {
		t.Fatal("overdue action in inbox")
	}
	for _, op := range []string{"edit", "approve", "reject"} {
		f := decisionForm(t, latest, op)
		if op == "edit" {
			f.Set("edit:/title", "Late edit")
		}
		s.page(t, user, path+"/decision", f, origin, 409)
	}
	expectReviewState(t, s, path, "expired")
	if replay := s.submit(t, "demo", original).StructuredContent; replay.Status != "expired" || "/actions/"+replay.ID != path {
		t.Fatal(replay)
	}
	if p := page(); !strings.Contains(p, "expired") || strings.Contains(p, "<form") || !strings.Contains(p, "Revision 2") {
		t.Fatal(p)
	}
	if strings.Contains(s.page(t, user, "/", nil, "", 200), path) {
		t.Fatal("expired action in inbox")
	}
}

func TestReviewAfterDeploymentChange(t *testing.T) {
	s := launch(t)
	propose := func() string { return proposeReview(t, s, `{"title":"Test","content":"Body"}`) }
	path := propose()
	former := s.token(t, "human", "other", nil)
	form := decisionForm(t, s.page(t, former, path, nil, "", 200), "approve")
	s = restartReview(t, s, func(d obj) {
		d["roles"].(obj)["operator"] = []obj{{"issuer": issuer, "subject": "demo"}}
	})
	s.page(t, former, path, nil, "", 403)
	s.page(t, former, path+"/decision", form, origin, 403)
	current := s.token(t, "human", "demo", nil)
	expectReviewState(t, s, path, "pending")
	decisionForm(t, s.page(t, current, path, nil, "", 200), "approve")

	for _, change := range []func(obj){
		func(a obj) { a["edit_paths"] = []string{"/title"} },
		func(a obj) {
			contract := filepath.Join(s.cmd.Dir, "note.create.json")
			b, err := os.ReadFile(contract)
			check(t, err)
			b = append(b, '\n')
			check(t, os.WriteFile(contract, b, 0600))
			a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(b))
		},
	} {
		s = restartReview(t, s, func(d obj) { change(d["actions"].([]any)[0].(obj)) })
		expectReviewState(t, s, path, "blocked")
		p := s.page(t, current, path, nil, "", 200)
		if !strings.Contains(p, "new proposal") || strings.Contains(p, "<form") {
			t.Fatalf("expected a read-only request for a new proposal")
		}
		path = propose()
		decisionForm(t, s.page(t, current, path, nil, "", 200), "approve")
	}
}
