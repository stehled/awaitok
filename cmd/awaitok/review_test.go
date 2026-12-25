package main_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

const origin = "https://ui.example.org"

func proposeReview(t *testing.T, s *service, payload string) string {
	t.Helper()
	result := request(t, s.mcp, "mcp.example.org", s.token(t, "agent", "demo", nil), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"propose_note_create","arguments":{"connection":"local","payload":`+payload+`}}}`, 200)
	_, rest, _ := strings.Cut(result, `"action_id":"`)
	id, _, _ := strings.Cut(rest, `"`)
	if uuid.Validate(id) != nil || !strings.Contains(result, `"review_url":"`+origin+"/actions/"+id+`"`) {
		t.Fatal(result)
	}
	return "/actions/" + id
}

func (s *service) browser(token, path string, form url.Values, from string) (int, string, error) {
	method := "GET"
	if form != nil {
		method = "POST"
	}
	req, err := http.NewRequest(method, "http://"+s.ui+path, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, "", err
	}
	req.Host = "ui.example.org"
	req.Header.Set("Cf-Access-Jwt-Assertion", token)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if from != "" {
		req.Header.Set("Origin", from)
	}
	client := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data), err
}

func (s *service) page(t *testing.T, token, path string, form url.Values, from string, want int) string {
	t.Helper()
	code, body, err := s.browser(token, path, form, from)
	check(t, err)
	if code != want {
		t.Fatalf("%s returned %d, want %d: %s", path, code, want, body)
	}
	return body
}

func TestReviewDetail(t *testing.T) {
	s := launch(t, func(dir string, d obj) {
		d["aliases"] = obj{issuer: obj{"demo": "Eva & Co"}, "other": obj{"demo": "Wrong issuer"}}
		file := filepath.Join(dir, "note.create.json")
		data, err := os.ReadFile(file)
		check(t, err)
		var contract obj
		check(t, json.Unmarshal(data, &contract))
		contract["inputSchema"].(obj)["properties"].(obj)["tags"] = obj{"title": "Note labels", "type": "array", "items": obj{"type": "object", "properties": obj{"tag": obj{"title": "Tag name", "type": "string"}}, "additionalProperties": false}}
		data, err = json.Marshal(contract)
		check(t, err)
		check(t, os.WriteFile(file, data, 0600))
		d["actions"].([]any)[0].(obj)["sha256"] = fmt.Sprintf("%x", sha256.Sum256(data))
	})
	path := proposeReview(t, s, `{"title":"Hi","content":"<script>alert(1)</script>","tags":[{"tag":"blue"}]}`)
	user := s.token(t, "human", "demo", nil)
	viewer := s.token(t, "human", "viewer", nil)
	s.page(t, viewer, "/", nil, "", 403)
	s.page(t, viewer, path, nil, "", 403)
	inbox := s.page(t, user, "/", nil, "", 200)
	if !strings.Contains(inbox, "Eva &amp; Co") || strings.Contains(inbox, "Wrong issuer") || !strings.Contains(inbox, "&lt;script&gt;") || strings.Contains(inbox, "<script>") {
		t.Fatal("missing alias or unsafe preview", inbox)
	}
	_, rest, ok := strings.Cut(inbox, `rel="stylesheet" href="`)
	if !ok {
		t.Fatal("missing embedded stylesheet")
	}
	css, _, _ := strings.Cut(rest, `"`)
	s.page(t, user, css, nil, "", 200)
	s.page(t, s.token(t, "agent", "demo", nil), css, nil, "", 401)
	s.page(t, user, "/assets/templates/pages/action.html", nil, "", 404)
	if !strings.Contains(inbox, path) {
		t.Fatal("missing review link")
	}
	page := s.page(t, user, path, nil, "", 200)
	for _, want := range []string{"Eva &amp; Co", "Subject · <bdi>demo</bdi>", "viewport", s.target, "Note labels", "Tag name", "blue", "&lt;script&gt;", "<pre>"} {
		if !strings.Contains(page, want) || strings.Contains(page, "<script>") {
			t.Fatalf("missing %q or unsafe payload: %s", want, page)
		}
	}
}

func decisionForm(t *testing.T, page, decision string) url.Values {
	t.Helper()
	form := url.Values{"decision": {decision}}
	for _, name := range []string{"revision", "hash", "csrf"} {
		_, tail, _ := strings.Cut(page, `name="`+name+`" value="`)
		value, _, _ := strings.Cut(tail, `"`)
		if value == "" {
			t.Fatalf("missing %s in %s", name, page)
		}
		form.Set(name, value)
	}
	return form
}

func expectReviewState(t *testing.T, s *service, path, status string) {
	t.Helper()
	id := strings.TrimPrefix(path, "/actions/")
	raw := request(t, s.mcp, "mcp.example.org", s.token(t, "agent", "demo", nil), fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_action","arguments":{"action_id":%q}}}`, id), 200)
	if !strings.Contains(raw, `"status":"`+status+`"`) {
		t.Fatal(raw)
	}
}

func TestReviewApproval(t *testing.T) {
	s := launch(t)
	path := proposeReview(t, s, `{"title":"Hi","content":"Body"}`)
	user := s.token(t, "human", "demo", nil)
	page := s.page(t, user, path, nil, "", 200)
	form := decisionForm(t, page, "approve")
	submit := path + "/decision"
	s.page(t, user, submit, nil, "", 405)
	s.page(t, user, submit, form, "", 403)
	s.page(t, user, submit, form, "https://wrong.example.org", 403)
	s.page(t, s.token(t, "agent", "demo", nil), submit, form, origin, 401)
	s.page(t, s.token(t, "human", "demo", obj{"jti": "second"}), submit, form, origin, 403)
	s.page(t, user, submit, url.Values{"decision": {"approve"}}, origin, 403)
	for _, key := range []string{"hash", "revision"} {
		bad := decisionForm(t, page, "approve")
		bad.Set(key, "2")
		s.page(t, user, submit, bad, origin, 409)
	}
	expectReviewState(t, s, path, "pending")
	results := make(chan int, 2)
	for range 2 {
		go func() {
			code, _, err := s.browser(user, submit, form, origin)
			if err != nil {
				t.Error(err)
			}
			results <- code
		}()
	}
	if a, b := <-results, <-results; !(a == 303 && b == 409 || b == 303 && a == 409) {
		t.Fatalf("approval responses %d, %d", a, b)
	}
	expectReviewState(t, s, path, "approved")
	if strings.Contains(s.page(t, user, "/", nil, "", 200), path) {
		t.Fatal("approved action remains in inbox")
	}
}

func TestReviewReject(t *testing.T) {
	s := launch(t)
	path := proposeReview(t, s, `{"title":"Hi","content":"Body"}`)
	user := s.token(t, "human", "other", nil)
	form := decisionForm(t, s.page(t, user, path, nil, "", 200), "reject")
	s.page(t, user, path+"/decision", form, origin, 303)
	expectReviewState(t, s, path, "rejected")
	form.Set("decision", "approve")
	s.page(t, user, path+"/decision", form, origin, 409)
}

func TestReviewUntrustedSchemaAndEdits(t *testing.T) {
	const hostile = `"></textarea></option><img src=x onerror="alert(1)"><script>alert(2)</script>`
	s := launch(t, func(dir string, d obj) {
		file := filepath.Join(dir, "note.create.json")
		data, err := os.ReadFile(file)
		check(t, err)
		var contract obj
		check(t, json.Unmarshal(data, &contract))
		schema := contract["inputSchema"].(obj)
		schema["title"] = hostile
		props := schema["properties"].(obj)
		props["title"].(obj)["description"] = hostile
		props["content"] = obj{"type": "string", "title": hostile, "enum": []string{"Hello", hostile}}
		data, err = json.Marshal(contract)
		check(t, err)
		check(t, os.WriteFile(file, data, 0600))
		a := d["actions"].([]any)[0].(obj)
		a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(data))
		a["edit_paths"] = []string{"/title", "/content"}
	})
	body, err := json.Marshal(obj{"title": hostile, "content": "Hello"})
	check(t, err)
	path := proposeReview(t, s, string(body))
	user := s.token(t, "human", "demo", nil)
	page := s.page(t, user, path+"?edit=1", nil, "", 200)
	if !strings.Contains(page, "&lt;/option&gt;") || !strings.Contains(page, "<select") {
		t.Fatal("missing escaped enum")
	}
	form := decisionForm(t, page, "edit")
	form.Set("edit:/title", hostile+" draft")
	form.Set("edit:/content", "invalid")
	failed := s.page(t, user, path+"/decision", form, origin, 422)
	for _, want := range []string{"draft</textarea>", `aria-invalid="true"`, "Revision not saved", "Discard edits"} {
		if !strings.Contains(failed, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Contains(failed, `value="approve"`) {
		t.Fatal("failed edit offered approval")
	}
	form.Set("edit:/content", hostile)
	s.page(t, user, path+"/decision", form, origin, 303)
	inbox := s.page(t, user, "/", nil, "", 200)
	if !strings.Contains(inbox, " draft</bdi>") || strings.Contains(inbox, ">Hello</bdi>") || strings.Contains(inbox, "<img") {
		t.Fatal("expected current escaped preview", inbox)
	}
	updated := s.page(t, user, path, nil, "", 200)
	history := s.page(t, user, strings.Replace(path, "/actions/", "/history/", 1), nil, "", 200)
	for index, html := range []string{page, failed, updated, history} {
		// Browser CI replays these synthetic responses against the demo assets.
		if dir := os.Getenv("AWAITOK_BROWSER_FIXTURES"); dir != "" {
			check(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("page%d.html", index)), []byte(html), 0600))
		}
		if strings.Contains(html, "<img") || strings.Contains(html, "<script>") || strings.Count(html, "<script") != 1 || !strings.Contains(html, `<script defer src="/assets/`) {
			t.Fatal("unexpected markup from untrusted input")
		}
	}
}

func TestTwoApproversOneDecision(t *testing.T) {
	s, receiver, hashes := noteReceiver(t)
	id := s.pendingID(t, "demo", original)
	path := "/actions/" + id
	start := make(chan struct{})
	results := make(chan int, 2)
	for _, subject := range []string{"demo", "other"} {
		user := s.token(t, "human", subject, nil)
		editor := s.page(t, user, path+"?edit=1", nil, "", 200)
		if strings.Contains(editor, `class="decisions"`) || !strings.Contains(editor, "Discard edits") {
			t.Fatal("unsafe edit state")
		}
		page := s.page(t, user, path, nil, "", 200)
		if strings.Contains(page, "<textarea") {
			t.Fatal("draft controls alongside decision")
		}
		form := decisionForm(t, page, "approve")
		go func() {
			<-start
			code, _, err := s.browser(user, path+"/decision", form, origin)
			if err != nil {
				t.Error(err)
			}
			results <- code
		}()
	}
	close(start)
	a, b := <-results, <-results
	if min(a, b) != http.StatusSeeOther || max(a, b) != http.StatusConflict {
		t.Fatal(a, b)
	}
	expectDelivery(t, s, id, "delivered")
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 || len(hashes) != 1 {
		t.Fatal("expected a single effect and delivery")
	}
}

func TestReviewFieldOrder(t *testing.T) {
	s := launch(t, sharedReview)
	path := proposeReview(t, s, `{"title":"First","content":"Second"}`)
	titleFirst := func(want bool) {
		t.Helper()
		page := s.page(t, s.token(t, "human", "demo", nil), path+"?edit=1", nil, "", 200)
		for _, marks := range [][2]string{{"<bdi>title</bdi>", "<bdi>content</bdi>"}, {`name="edit:/title"`, `name="edit:/content"`}} {
			title, content := strings.Index(page, marks[0]), strings.Index(page, marks[1])
			if title < 0 || content < 0 || (title < content) != want {
				t.Fatal(title, content, page)
			}
		}
	}
	reorder := func(order ...string) func(obj) {
		return func(d obj) { d["actions"].([]any)[0].(obj)["field_order"] = order }
	}
	s = restartReview(t, s, reorder("/title", "/content"))
	titleFirst(true)
	s = restartReview(t, s, reorder("/content", "/title"))
	titleFirst(false)
	// Reordering the display must not invalidate an open proposal.
	expectReviewState(t, s, path, "pending")
}
