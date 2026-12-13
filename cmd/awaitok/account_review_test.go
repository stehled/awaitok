package main_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sharedReview(dir string, d obj) {
	accountChoices(dir, d)
	a := d["actions"].([]any)[0].(obj)
	a["grants"].(obj)["propose"] = []string{"personal"}
	c := d["connections"].(obj)["local"].(obj)
	c["label"] = "Team <Operations>"
	c["external_account_id"] = "org-shared"
	c["grants"].(obj)["approve"] = []string{"operator"}
}

func TestSharedAccountReview(t *testing.T) {
	s := launch(t, sharedReview)
	path := "/actions/" + s.pendingID(t, "demo", original)
	private := "/actions/" + s.pendingID(t, "demo", strings.ReplaceAll(strings.Replace(original, "local", "private", 1), "retry", "personal"))
	manager := s.token(t, "human", "other", nil)
	inbox := s.page(t, manager, "/", nil, "", 200)
	if !strings.Contains(inbox, path) || strings.Contains(inbox, private) {
		t.Fatal(inbox)
	}
	s.page(t, manager, private, nil, "", 403)
	if !s.submit(t, "other", original).IsError {
		t.Fatal("manager may not propose")
	}
	page := s.page(t, manager, path, nil, "", 200)
	for _, want := range []string{"Team &lt;Operations&gt;", ">local<", "org-shared", s.target} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing %s in %s", want, page)
		}
	}
	form := decisionForm(t, page, "approve")
	s.page(t, manager, private+"/decision", form, origin, 403)
	s.page(t, manager, path+"/decision", form, origin, 303)
	replay := s.submit(t, "demo", original).StructuredContent
	if "/actions/"+replay.ID != path || replay.Status != "approved" {
		t.Fatal(replay)
	}
}

func TestReviewRejectsAccountEdits(t *testing.T) {
	s := launch(t, sharedReview)
	path := "/actions/" + s.pendingID(t, "demo", original)
	manager := s.token(t, "human", "other", nil)
	page := s.page(t, manager, path, nil, "", 200)
	for _, key := range []string{"connection", "connection_id", "external_account_id", "destination", "payload"} {
		form := decisionForm(t, page, "approve")
		form.Set(key, "private")
		s.page(t, manager, path+"/decision", form, origin, 400)
	}
	expectReviewState(t, s, path, "pending")
}

func restartReview(t *testing.T, s *service, change func(obj)) *service {
	t.Helper()
	check(t, s.cmd.Process.Signal(os.Interrupt))
	check(t, s.cmd.Wait())
	file := filepath.Join(s.cmd.Dir, "deployment.json")
	data, err := os.ReadFile(file)
	check(t, err)
	var d obj
	check(t, json.Unmarshal(data, &d))
	change(d)
	data, err = json.Marshal(d)
	check(t, err)
	check(t, os.WriteFile(file, data, 0600))
	return serveFixture(t, s.cmd.Dir, s.key)
}

func TestReviewBindingChanges(t *testing.T) {
	var secret string
	s := launch(t, sharedReview, func(dir string, d obj) {
		ed := filepath.Join(dir, "ed")
		check(t, exec.Command(filepath.Join(dir, "awaitok"), "keygen", "--alg", "ed25519", ed, ed+".pub").Run())
		d["ed25519_key_file"] = ed
		secret = filepath.Join(dir, "secret")
		check(t, os.WriteFile(secret, []byte("synthetic-token"), 0600))
	})
	for _, change := range []obj{
		{"label": "New team"},
		{"external_account_id": "new-account"},
		{"destination": "http://127.0.0.1:8083/notes"},
		{"auth": obj{"mode": "bearer", "secret_file": secret}},
		{"signature_profile": "hybrid"},
	} {
		path := proposeReview(t, s, `{"title":"Test","content":"Body"}`)
		s = restartReview(t, s, func(d obj) {
			for k, v := range change {
				d["connections"].(obj)["local"].(obj)[k] = v
			}
		})
		expectReviewState(t, s, path, "blocked")
		page := s.page(t, s.token(t, "human", "other", nil), path, nil, "", 200)
		if strings.Contains(page, "<form") || strings.Contains(page, "synthetic-token") || strings.Contains(page, secret) {
			t.Fatal(page)
		}
	}
}

func TestReviewRevokedConnectionGrant(t *testing.T) {
	s := launch(t, sharedReview)
	path := "/actions/" + s.pendingID(t, "demo", original)
	proposer := s.token(t, "human", "demo", nil)
	form := decisionForm(t, s.page(t, proposer, path, nil, "", 200), "approve")
	s = restartReview(t, s, func(d obj) {
		d["roles"].(obj)["manager"] = []obj{{"issuer": issuer, "subject": "other"}}
		d["connections"].(obj)["local"].(obj)["grants"].(obj)["approve"] = []string{"manager"}
		d["connections"].(obj)["private"].(obj)["label"] = "Unrelated change"
	})
	if strings.Contains(s.page(t, proposer, "/", nil, "", 200), path) {
		t.Fatal("revoked action still in inbox")
	}
	s.page(t, proposer, path, nil, "", 403)
	s.page(t, proposer, path+"/decision", form, origin, 403)
	expectReviewState(t, s, path, "pending")
	manager := s.token(t, "human", "other", nil)
	form = decisionForm(t, s.page(t, manager, path, nil, "", 200), "approve")
	s.page(t, manager, path+"/decision", form, origin, 303)
	expectReviewState(t, s, path, "approved")
}
