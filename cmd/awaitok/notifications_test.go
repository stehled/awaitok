package main_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type notice struct {
	Header http.Header
	Body   map[string]string
}

func captureNotice(t *testing.T, events chan notice, r *http.Request) {
	var body map[string]string
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Error(err)
	}
	events <- notice{r.Header, body}
}

func receiveNotice(t *testing.T, events chan notice) notice {
	t.Helper()
	select {
	case n := <-events:
		return n
	case <-time.After(4 * time.Second):
		t.Fatal("missing notification")
	}
	return notice{}
}

func notificationURL(t *testing.T, target string) string {
	path := filepath.Join(t.TempDir(), "webhook")
	check(t, os.WriteFile(path, []byte(target+"\n"), 0600))
	return path
}

func TestNotifications(t *testing.T) {
	events := make(chan notice, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("wrong webhook format")
		}
		captureNotice(t, events, r)
	}))
	defer srv.Close()
	s := launch(t, sharedReview)
	decideDelivery(t, s, "local", "reject")
	file := notificationURL(t, srv.URL+"/secret")
	s = restartReview(t, s, func(d obj) { d["notifications"] = obj{"team": obj{"provider": "webhook", "url_file": file}} })
	id := s.pendingID(t, "demo", original)
	if s.pendingID(t, "demo", original) != id {
		t.Fatal("replay changed ID")
	}
	n := receiveNotice(t, events)
	if n.Header.Get("AwaitOK-Event-ID") == "" || n.Header.Get("AwaitOK-Sequence") != "1" || n.Header.Get("AwaitOK-Version") != "1" ||
		len(n.Body) != 5 || n.Body["event"] != "action.pending" || n.Body["action_id"] != id || n.Body["type"] != "note.create" || n.Body["review_url"] != origin+"/actions/"+id {
		t.Fatal(n)
	}
	_, err := time.Parse(time.RFC3339, n.Body["expires_at"])
	check(t, err)
	token := s.token(t, "human", "demo", nil)
	path := "/actions/" + id
	s.page(t, token, path+"/decision", decisionForm(t, s.page(t, token, path, nil, "", 200), "reject"), origin, 303)
	next, _ := decideDelivery(t, s, "local", "reject")
	if got := receiveNotice(t, events); got.Body["action_id"] != next || got.Body["event"] != "action.pending" {
		t.Fatal(got)
	}
}

func TestNotificationOutage(t *testing.T) {
	events := make(chan notice, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(503)
		captureNotice(t, events, r)
	}))
	defer srv.Close()
	s, receiver, _ := noteReceiver(t)
	file := notificationURL(t, srv.URL)
	s = restartReview(t, s, func(d obj) { d["notifications"] = obj{"team": obj{"provider": "webhook", "url_file": file}} })
	id := s.pendingID(t, "demo", original)
	first := receiveNotice(t, events)
	start := time.Now()
	token := s.token(t, "human", "demo", nil)
	path := "/actions/" + id
	s.page(t, token, path+"/decision", decisionForm(t, s.page(t, token, path, nil, "", 200), "approve"), origin, 303)
	expectDelivery(t, s, id, "delivered")
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 {
		t.Fatal(notes)
	}
	s = restartReview(t, s, func(obj) {})
	if s.submit(t, "demo", original).StructuredContent.ID != id {
		t.Fatal("replay changed ID")
	}
	second := receiveNotice(t, events)
	if time.Since(start) < 1800*time.Millisecond || second.Header.Get("AwaitOK-Event-ID") != first.Header.Get("AwaitOK-Event-ID") || second.Body["action_id"] != id {
		t.Fatal(second)
	}
}

func TestNotificationFilters(t *testing.T) {
	events := make(chan notice, 10)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/team" {
			t.Error("redirect followed")
			return
		}
		captureNotice(t, events, r)
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(307)
	}))
	defer srv.Close()
	s, _, _ := noteReceiver(t)
	file := notificationURL(t, srv.URL+"/team")
	discord := make(chan string, 8)
	endpoint := discordFake(t, func(w http.ResponseWriter, r *http.Request, body string) {
		discord <- body
		fmt.Fprint(w, `{"id":"987"}`)
	})
	s = restartReview(t, s, func(d obj) {
		actions := d["actions"].([]any)
		other := maps.Clone(actions[0].(obj))
		body, err := os.ReadFile(filepath.Join(s.cmd.Dir, other["contract"].(string)))
		check(t, err)
		body = bytes.ReplaceAll(body, []byte("note.create"), []byte("note.update"))
		check(t, os.WriteFile(filepath.Join(s.cmd.Dir, "update.json"), body, 0600))
		other["contract"], other["type"], other["sha256"] = "update.json", "note.update", fmt.Sprintf("%x", sha256.Sum256(body))
		d["actions"] = append(actions, other)
		d["notifications"] = obj{"team": obj{"provider": "webhook", "url_file": file, "types": []string{"note.create"}, "events": []string{"action.pending", "action.approved", "delivery.delivered"}, "max_attempts": 1, "mode": "append"},
			"channel": obj{"provider": "discord", "url_file": endpoint, "types": []string{"note.create"}, "mode": "append", "events": []string{"action.pending"}}}
	})
	reply := request(t, s.mcp, "mcp.example.org", s.token(t, "agent", "demo", nil), `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"propose_note_update","arguments":`+original+`}}`, 200)
	if !strings.Contains(reply, `"status":"pending"`) {
		t.Fatal(reply)
	}
	id, _ := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, id, "delivered")
	nextDiscord(t, discord, "action.pending · note.create · "+origin+"/actions/"+id)
	for i, event := range []string{"action.pending", "action.approved", "delivery.delivered"} {
		got := receiveNotice(t, events)
		if got.Body["action_id"] != id || got.Body["event"] != event || got.Header.Get("AwaitOK-Sequence") != fmt.Sprint(i+1) {
			t.Fatal(got)
		}
	}
}

func TestNotificationValidation(t *testing.T) {
	s := launch(t)
	dir := s.cmd.Dir
	data, err := os.ReadFile(filepath.Join(dir, "deployment.json"))
	check(t, err)
	var d obj
	check(t, json.Unmarshal(data, &d))
	const secret = "synthetic-url-secret"
	n := obj{"provider": "webhook", "url_file": notificationURL(t, "https://example.invalid/"+secret)}
	d["notifications"] = obj{"team": n}
	validate := func(ok bool) {
		t.Helper()
		data, err := json.Marshal(d)
		check(t, err)
		path := filepath.Join(dir, "test.json")
		check(t, os.WriteFile(path, data, 0600))
		out, err := exec.Command(filepath.Join(dir, "awaitok"), "validate", path).CombinedOutput()
		if (err == nil) != ok || bytes.Contains(out, []byte(secret)) {
			t.Fatalf("validate: %s (%v)", out, err)
		}
	}
	for _, template := range []string{"{{.Payload}}", "{{.Type.Name}}", "{{env \"PATH\"}}", "{{.Event | printf}}", "{{.ConnectionID}}", "{{.ActionID"} {
		n["templates"] = obj{"action.pending": template}
		validate(false)
	}
	n["templates"] = obj{"action.pending": "{{.Event}} {{.ActionID}} {{.Type}} {{.ReviewURL}} {{.ExpiresAt}}"}
	validate(true)
	n["mode"] = "update"
	validate(false)
	delete(n, "mode")
	n["events"] = []string{"execution.succeeded", "execution.failed", "delivery.unknown"}
	n["proposer"] = obj{"issuer": "https://id.example.org", "subject": "demo"}
	n["connections"] = []string{"local"}
	validate(true)
	n["connections"] = []string{"missing"}
	validate(false)
	delete(n, "connections")
	n["provider"] = "discord"
	validate(false)
	n["provider"] = "webhook"
	n["url_file"] = notificationURL(t, "http://example.invalid/"+secret)
	validate(false)
}
