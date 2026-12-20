package main_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditSurvivesReplay(t *testing.T) {
	s, receiver, hashes := noteReceiver(t)
	id := s.pendingID(t, "demo", original)
	path := "/actions/" + id
	user := s.token(t, "human", "demo", nil)
	page := s.page(t, user, path+"?edit=1", nil, "", 200)
	if !strings.Contains(page, `name="edit:/title"`) {
		t.Fatal("missing title editor")
	}
	edit := decisionForm(t, page, "edit")
	edit.Set("edit:/title", "")
	if problem := s.page(t, user, path+"/decision", edit, origin, 422); !strings.Contains(problem, "/title") {
		t.Fatal(problem)
	}
	edit.Set("edit:/title", "Updated <title>")
	s.page(t, user, path+"/decision", edit, origin, 303)
	s.page(t, user, path+"/decision", decisionForm(t, page, "approve"), origin, 409)
	check(t, s.cmd.Process.Signal(os.Interrupt))
	check(t, s.cmd.Wait())
	s = serveFixture(t, s.cmd.Dir, s.key)
	if s.pendingID(t, "demo", original) != id {
		t.Fatal("lost original request")
	}
	changed := strings.Replace(original, "Hi", "Updated <title>", 1)
	if conflict := s.submit(t, "demo", changed); conflict.StructuredContent.Code != "request_id_conflict" {
		t.Fatal(conflict)
	}
	next := s.page(t, user, path, nil, "", 200)
	for _, want := range []string{"Revision 2", "Changes since revision 1", "Hi", "Updated &lt;title&gt;", "Hello", strings.Split(strings.Split(page, "Due ")[1], "<")[0]} {
		if !strings.Contains(next, want) {
			t.Fatalf("missing %q", want)
		}
	}
	approve := decisionForm(t, next, "approve")
	approve.Set("hash", edit.Get("hash"))
	s.page(t, user, path+"/decision", approve, origin, 409)
	s.page(t, user, path+"/decision", decisionForm(t, next, "approve"), origin, 303)
	if got := s.submit(t, "demo", original).StructuredContent; got.ID != id || got.Status != "approved" {
		t.Fatal(got)
	}
	expectDelivery(t, s, id, "delivered")
	if len(hashes) != 1 || <-hashes != decisionForm(t, next, "approve").Get("hash") {
		t.Fatal("expected one delivery of the reviewed bytes")
	}
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 || notes[0].AccountID != "org-shared" || notes[0].Title != "Updated <title>" || notes[0].Content != "Hello" {
		t.Fatal(notes)
	}
}

func TestExactEditPaths(t *testing.T) {
	s := launch(t, func(dir string, d obj) {
		path := filepath.Join(dir, "note.create.json")
		data, err := os.ReadFile(path)
		check(t, err)
		var contract obj
		check(t, json.Unmarshal(data, &contract))
		props := contract["inputSchema"].(obj)["properties"].(obj)
		props["active"] = obj{"type": "boolean"}
		props["mode"] = obj{"type": "string", "enum": []string{"plain", "A&B"}}
		props["optional"] = obj{"type": "boolean"}
		props["tags"] = obj{"type": "array", "items": obj{"type": "object", "properties": obj{"a/b": obj{"type": "integer"}, "locked": obj{"type": "string"}}, "additionalProperties": false}}
		data, err = json.Marshal(contract)
		check(t, err)
		check(t, os.WriteFile(path, data, 0600))
		a := d["actions"].([]any)[0].(obj)
		a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(data))
		a["edit_paths"] = []string{"/tags/0/a~1b", "/mode", "/active", "/optional"}
	})
	path := proposeReview(t, s, `{"title":"Hi","content":"Body","mode":"A&B","active":true,"tags":[{"a/b":1,"locked":"Keep me"}]}`)
	user := s.token(t, "human", "demo", nil)
	page := s.page(t, user, path+"?edit=1", nil, "", 200)
	for _, want := range []string{
		`inputmode="numeric" name="edit:/tags/0/a~1b" value="1"`,
		`<select name="edit:/mode">`, `value="A&amp;B" selected`,
		`<select name="edit:/active">`, `value="true" selected`,
		`<textarea rows="3" name="edit:/optional">`,
	} {
		if !strings.Contains(page, want) {
			t.Fatalf("missing editor markup %q in %s", want, page)
		}
	}
	invalid := decisionForm(t, page, "edit")
	invalid.Set("edit:/mode", "unlisted")
	s.page(t, user, path+"/decision", invalid, origin, 422)
	for _, key := range []string{"/tags", "/tags/0", "/tags/0/locked", "/tags/1/a~1b", "/title", "/connection_id"} {
		form := decisionForm(t, page, "edit")
		form.Set("edit:"+key, `{"locked":"changed"}`)
		form.Set("edit:/tags/0/a~1b", "2")
		s.page(t, user, path+"/decision", form, origin, 422)
	}
	edit := decisionForm(t, page, "edit")
	edit.Set("edit:/tags/0/a~1b", "9007199254740993")
	edit.Set("edit:/active", "false")
	edit.Set("edit:/mode", "plain")
	edit.Set("edit:/optional", "")
	s.page(t, user, path+"/decision", edit, origin, 303)
	next := s.page(t, user, path+"?edit=1", nil, "", 200)
	if !strings.Contains(next, `value="false" selected`) || !strings.Contains(next, `value="plain" selected`) || !strings.Contains(next, "Keep me") || !strings.Contains(next, "9007199254740993") {
		t.Fatal(next)
	}
}

func TestApprovalConfirmation(t *testing.T) {
	s := launch(t, func(_ string, d obj) { d["actions"].([]any)[0].(obj)["approval"] = obj{"require_confirmation": true} })
	path := proposeReview(t, s, `{"title":"Hi","content":"Body"}`)
	user := s.token(t, "human", "demo", nil)
	submit := path + "/decision"
	page := s.page(t, user, path, nil, "", 200)
	s.page(t, user, submit, decisionForm(t, page, "approve"), origin, 403)
	open := func(page string) url.Values {
		dialog := s.page(t, user, submit, decisionForm(t, page, "confirm"), origin, 200)
		_, rest, _ := strings.Cut(dialog, `name="confirmation" value="`)
		nonce, _, _ := strings.Cut(rest, `"`)
		if nonce == "" || !strings.Contains(dialog, "Cancel") {
			t.Fatal("missing confirmation")
		}
		form := decisionForm(t, dialog, "approve")
		form.Set("confirmation", nonce)
		return form
	}
	approve := open(page)
	other := s.token(t, "human", "other", nil)
	forged := decisionForm(t, s.page(t, other, path, nil, "", 200), "approve")
	forged.Set("confirmation", approve.Get("confirmation"))
	s.page(t, other, submit, forged, origin, 403)
	approve.Set("decision", "cancel")
	s.page(t, user, submit, approve, origin, 303)
	approve.Set("decision", "approve")
	s.page(t, user, submit, approve, origin, 403)
	stale := open(page)
	edit := decisionForm(t, page, "edit")
	edit.Set("edit:/title", "Changed")
	s.page(t, user, submit, edit, origin, 303)
	s.page(t, user, submit, stale, origin, 409)
	next := s.page(t, user, path, nil, "", 200)
	forged = decisionForm(t, next, "approve")
	forged.Set("confirmation", stale.Get("confirmation"))
	s.page(t, user, submit, forged, origin, 403)
	expectReviewState(t, s, path, "pending")
	s.page(t, user, submit, open(next), origin, 303)
	expectReviewState(t, s, path, "approved")
}

func TestParentPathDoesNotAuthorizeDescendants(t *testing.T) {
	s := launch(t, func(dir string, d obj) {
		path := filepath.Join(dir, "note.create.json")
		data, err := os.ReadFile(path)
		check(t, err)
		var contract obj
		check(t, json.Unmarshal(data, &contract))
		contract["inputSchema"].(obj)["properties"].(obj)["meta"] = obj{"type": "object", "properties": obj{"locked": obj{"type": "string"}}, "additionalProperties": false}
		data, err = json.Marshal(contract)
		check(t, err)
		check(t, os.WriteFile(path, data, 0600))
		a := d["actions"].([]any)[0].(obj)
		a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(data))
		a["edit_paths"] = []string{"/meta"}
	})
	path := proposeReview(t, s, `{"title":"Hi","content":"Body","meta":{"locked":"Keep me"}}`)
	user := s.token(t, "human", "demo", nil)
	page := s.page(t, user, path, nil, "", 200)
	form := decisionForm(t, page, "edit")
	form.Set("edit:/meta", `{"locked":"changed"}`)
	s.page(t, user, path+"/decision", form, origin, 422)
}

func TestEnvelopeLimit(t *testing.T) {
	s := launch(t)
	// Both requests fit the HTTP limit, but each '<' becomes six wire bytes.
	expanded := strings.Repeat("<", 180000)
	result := s.submit(t, "demo", strings.Replace(original, "Hi", expanded, 1))
	if !result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "1 MiB") {
		t.Fatal("expected an envelope size validation error")
	}
	path := "/actions/" + s.pendingID(t, "demo", original)
	user := s.token(t, "human", "demo", nil)
	page := func() string { return s.page(t, user, path, nil, "", 200) }
	edit := decisionForm(t, page(), "edit")
	edit.Set("edit:/title", expanded)
	if !strings.Contains(s.page(t, user, path+"/decision", edit, origin, 422), "1 MiB") {
		t.Fatal("missing size error")
	}
	if !strings.Contains(page(), "Revision 1") {
		t.Fatal("oversized edit changed the revision")
	}
}
