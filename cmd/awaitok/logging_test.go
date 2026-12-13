package main_test

import (
	"awaitok/examples/local/executor"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func records(t *testing.T, data string, diagnostics bool, secrets ...string) []obj {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(data, secret) {
			t.Fatal("sensitive value in logs")
		}
	}
	if data == "" {
		return nil
	}
	var events []obj
	for line := range strings.SplitSeq(strings.TrimSuffix(data, "\n"), "\n") {
		var event obj
		check(t, json.Unmarshal([]byte(line), &event))
		stamp, _ := event["time"].(string)
		_, err := time.Parse(time.RFC3339Nano, stamp)
		check(t, err)
		component, _ := event["component"].(string)
		name, _ := event["event"].(string)
		level := event["level"]
		if !strings.HasSuffix(stamp, "Z") || component == "" || name == "" || diagnostics && level != "WARN" && level != "ERROR" || !diagnostics && level != "INFO" && level != "DEBUG" {
			t.Fatal(event)
		}
		events = append(events, event)
	}
	return events
}

func TestStartupLog(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "awaitok")
	check(t, exec.Command("go", "build", "-o", exe, ".").Run())
	cmd := exec.Command(exe, "serve", "file:private-DSN?key=private-key")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil || len(out) != 0 {
		t.Fatal("expected failure only on stderr")
	}
	events := records(t, stderr.String(), true, "private-DSN", "private-key")
	if len(events) != 1 || events[0]["event"] != "service_failed" || events[0]["level"] != "ERROR" {
		t.Fatal(events)
	}
}

func TestServiceLogs(t *testing.T) {
	for _, debug := range []bool{false, true} {
		t.Setenv("TZ", "Pacific/Honolulu")
		t.Setenv("AWAITOK_LOG_LEVEL", map[bool]string{true: "debug"}[debug])
		s, receiver := serveNotes(t, func(_ *executor.Executor, w http.ResponseWriter, r *http.Request) {
			http.Error(w, "private-response", 500)
		}, func(dir string, d obj) {
			d["actions"].([]any)[0].(obj)["max_attempts"] = 1
		})
		const proposal = `{"request_id":"private-request","connection":"local","payload":{"title":"private-title","content":"private-body"}}`
		id := s.pendingID(t, "demo", proposal)
		path := "/actions/" + id
		token := s.token(t, "human", "demo", nil)
		edit := decisionForm(t, s.page(t, token, path, nil, "", 200), "edit")
		edit.Set("edit:/title", "private-edit")
		s.page(t, token, path+"/decision", edit, origin, 303)
		if s.pendingID(t, "demo", proposal) != id {
			t.Fatal("new action on replay")
		}
		form := decisionForm(t, s.page(t, token, path, nil, "", 200), "approve")
		s.page(t, token, path+"/decision", form, origin, 303)
		expectDelivery(t, s, id, "exhausted")
		notes, err := receiver.Notes()
		check(t, err)
		if len(notes) != 0 {
			t.Fatal("unexpected effect")
		}
		check(t, s.cmd.Process.Signal(os.Interrupt))
		check(t, s.cmd.Wait())
		<-s.drained
		secrets := []string{token, "synthetic-local", "demo", "org-shared", s.target, "/notes", "private-title", "private-body", "private-response", "private-edit", "private-request", issuer}
		stdout := records(t, s.stdout.String(), false, secrets...)
		stderr := records(t, s.stderr.String(), true, secrets...)
		if stdout[0]["event"] != "startup" || stdout[len(stdout)-1]["event"] != "shutdown" {
			t.Fatal(stdout)
		}
		seen := map[string]int{}
		hasDebug := false
		for _, e := range append(stdout, stderr...) {
			if e["level"] == "DEBUG" {
				hasDebug = true
			}
			name := e["event"].(string)
			seen[name]++
			switch name {
			case "proposal_created", "review_edited", "proposal_replayed", "review_decided", "delivery_attempt", "delivery_result":
				wantRevision := float64(2)
				if name == "proposal_created" {
					wantRevision = 1
				}
				if e["action_id"] != id || e["revision"] != wantRevision {
					t.Fatal(e)
				}
				if strings.HasPrefix(name, "delivery") && e["attempt"] != float64(1) {
					t.Fatal(e)
				}
			}
		}
		for _, name := range []string{"proposal_created", "review_edited", "proposal_replayed", "review_decided", "delivery_attempt", "delivery_result"} {
			if seen[name] != 1 {
				t.Fatal(seen)
			}
		}
		if debug != hasDebug || len(stderr) != 1 || stderr[0]["event"] != "delivery_result" || stderr[0]["status"] != "exhausted" || stderr[0]["level"] != "WARN" {
			t.Fatal(stdout, stderr)
		}
	}
}

func TestWorkerFailureLog(t *testing.T) {
	eventsReceived := fakeCollector(t, false)
	t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -tags=reviewclock")
	var clock string
	s := launch(t, func(dir string, _ obj) {
		clock = filepath.Join(dir, "review.clock")
		check(t, os.WriteFile(clock, []byte("2030-01-01T00:00:00Z"), 0600))
	})
	check(t, os.WriteFile(clock+".tmp", []byte("private-panic-value"), 0600))
	check(t, os.Rename(clock+".tmp", clock))
	timer := time.AfterFunc(5*time.Second, func() { s.cmd.Process.Kill() })
	defer timer.Stop()
	if s.cmd.Wait() == nil {
		t.Fatal("worker failure should stop service")
	}
	<-s.drained
	records(t, s.stdout.String(), false, "private-panic-value")
	events := records(t, s.stderr.String(), true, "private-panic-value")
	if len(events) != 1 || events[0]["event"] != "service_failed" {
		t.Fatal(events)
	}
	expectEvent(t, eventsReceived, "retention", "recovered panic")
	if len(eventsReceived) != 0 {
		t.Fatal("duplicate panic event")
	}
}

func TestCLIDiagnostics(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "awaitok")
	check(t, exec.Command("go", "build", "-o", exe, ".").Run())
	check(t, exec.Command(exe, "init", dir).Run())
	check(t, os.WriteFile(filepath.Join(dir, "payload.json"), []byte(`{"private-input":"private-body","private-input":"private-payload"}`), 0600))
	for _, args := range [][]string{{"validate", "file:private-DSN?key=private-key"}, {"evaluate", "--type", "note.create", "--role", "operator", "--payload", "payload.json"}, {"evaluate", "--private-flag"}} {
		cmd := exec.Command(exe, args...)
		cmd.Dir = dir
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err == nil || len(out) != 0 || stderr.Len() == 0 || strings.Contains(stderr.String(), "private-") {
			t.Fatal("expected sanitized CLI failure only on stderr")
		}
	}
}

func TestProposalFailureLog(t *testing.T) {
	s := launch(t)
	if !s.submit(t, "demo", `{"connection":"local","payload":{"title":"private-title","content":{"private-field":"private-body"}}}`).IsError {
		t.Fatal("expected invalid payload")
	}
	check(t, s.cmd.Process.Signal(os.Interrupt))
	check(t, s.cmd.Wait())
	<-s.drained
	records(t, s.stdout.String(), false, "private-")
	events := records(t, s.stderr.String(), true, "private-")
	if len(events) != 1 || events[0]["event"] != "proposal_invalid" || events[0]["level"] != "WARN" {
		t.Fatal(events)
	}
}
