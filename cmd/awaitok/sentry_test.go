package main_test

import (
	"awaitok/examples/local/executor"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Never inherit an operator's reporting destination in subprocess tests.
func TestMain(m *testing.M) {
	os.Unsetenv("SENTRY_DSN")
	os.Exit(m.Run())
}

func TestSentryConfiguration(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "awaitok")
	check(t, exec.Command("go", "build", "-o", exe, ".").Run())
	for _, dsn := range []string{"private-invalid", "https://private-key@/123", "https://host/123", "https://private-key@host/x", "https://private-key@host:99999/12", "https://private-key@host/12?extra"} {
		t.Setenv("SENTRY_DSN", dsn)
		out, err := exec.Command(exe, "serve", "missing").CombinedOutput()
		if err == nil || !strings.Contains(string(out), "invalid SENTRY_DSN") || strings.Contains(string(out), "private-") {
			t.Fatal(string(out))
		}
		check(t, exec.Command(exe, "version").Run())
	}
}

func fakeCollector(t *testing.T, stall bool) chan string {
	t.Helper()
	events := make(chan string, 16)
	release := make(chan struct{})
	collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.RequestURI() != "/prefix/api/123/envelope/" || r.Header.Get("X-Sentry-Auth") != "Sentry sentry_version=7, sentry_key=synthetic" {
			t.Error("wrong envelope transport")
		}
		b, _ := io.ReadAll(r.Body)
		select {
		case events <- string(b):
		default:
			t.Error("too many events")
		}
		if stall {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
	}))
	t.Cleanup(collector.Close)
	t.Cleanup(func() { close(release) })
	t.Setenv("SENTRY_DSN", strings.Replace(collector.URL, "://", "://synthetic:private-password@", 1)+"/prefix/123")
	return events
}

func expectEvent(t *testing.T, events chan string, component, message string) {
	t.Helper()
	select {
	case raw := <-events:
		lines := strings.Split(strings.TrimSpace(raw), "\n")
		if len(lines) != 3 || strings.Contains(raw, "private-") {
			t.Fatal("unexpected envelope")
		}
		var header, item, event obj
		check(t, json.Unmarshal([]byte(lines[0]), &header))
		check(t, json.Unmarshal([]byte(lines[1]), &item))
		check(t, json.Unmarshal([]byte(lines[2]), &event))
		tags, _ := event["tags"].(obj)
		if len(header) != 1 || len(item) != 1 || item["type"] != "event" || len(event) != 7 || len(tags) != 1 || tags["component"] != component || event["release"] != "awaitok@dev" || event["level"] != "error" || event["message"] != message || event["platform"] != "go" || event["timestamp"] == nil || header["event_id"] == nil || header["event_id"] != event["event_id"] {
			t.Fatal("unexpected event fields")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing event")
	}
}

func TestSentryUnavailable(t *testing.T) {
	events := fakeCollector(t, true)
	s, receiver := serveNotes(t, func(e *executor.Executor, w http.ResponseWriter, r *http.Request) { e.ServeHTTP(w, r) })
	check(t, exec.Command(s.cmd.Path, "version").Run())
	if exec.Command(s.cmd.Path, "validate", "missing").Run() == nil {
		t.Fatal("expected invalid deployment")
	}
	decideDelivery(t, s, "local", "reject")
	db, err := sql.Open("sqlite", filepath.Join(s.cmd.Dir, "awaitok.db")+"?_pragma=busy_timeout(5000)")
	check(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TRIGGER inject_failure BEFORE INSERT ON actions BEGIN SELECT RAISE(ABORT,'private-error'); END")
	check(t, err)
	if !s.submit(t, "demo", `{"connection":"local","payload":{"title":"private-title","content":"private-body"}}`).IsError {
		t.Fatal("expected write failure")
	}
	_, err = db.Exec("DROP TRIGGER inject_failure")
	check(t, err)
	expectEvent(t, events, "proposal", "unexpected failure")
	id, _ := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, id, "delivered")
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 {
		t.Fatal("missing delivery")
	}
	check(t, s.cmd.Process.Signal(os.Interrupt))
	timer := time.AfterFunc(2*time.Second, func() { s.cmd.Process.Kill() })
	defer timer.Stop()
	check(t, s.cmd.Wait())
	<-s.drained
	if len(events) != 0 || !strings.Contains(s.stderr.String(), "proposal_failed") {
		t.Fatal("unexpected reporting or missing logs")
	}
	records(t, s.stderr.String(), true, "private-")
}

func TestSentryReview(t *testing.T) {
	events := fakeCollector(t, false)
	s := launch(t, func(_ string, d obj) {
		d["actions"].([]any)[0].(obj)["rules"] = []obj{{"id": "deny", "decision": "reject", "conditions": []obj{{"path": "/title", "op": "eq", "value": "forbidden"}}}}
	})
	s.submit(t, "demo", `{"connection":"local","payload":{"title":"forbidden","content":"private-body"}}`)
	id := s.pendingID(t, "demo", `{"connection":"local","payload":{"title":"private-title","content":"private-body"}}`)
	token := s.token(t, "human", "demo", nil)
	path := "/actions/" + id
	form := decisionForm(t, s.page(t, token, path, nil, "", 200), "approve")
	db, err := sql.Open("sqlite", filepath.Join(s.cmd.Dir, "awaitok.db")+"?_pragma=busy_timeout(5000)")
	check(t, err)
	defer db.Close()
	_, err = db.Exec("CREATE TRIGGER inject_failure BEFORE UPDATE ON actions BEGIN SELECT RAISE(ABORT,'private-error'); END")
	check(t, err)
	s.page(t, token, path+"/decision", form, origin, 500)
	expectEvent(t, events, "review", "unexpected failure")
}
