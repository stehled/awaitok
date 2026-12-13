package main_test

import (
	"awaitok/examples/local/executor"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const day = 24 * time.Hour

func retentionClock(t *testing.T) (func(string, obj), func(time.Duration)) {
	t.Setenv("GOFLAGS", os.Getenv("GOFLAGS")+" -tags=reviewclock")
	var path string
	set := func(offset time.Duration) {
		at := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC).Add(offset)
		check(t, os.WriteFile(path+".tmp", []byte(at.Format(time.RFC3339Nano)), 0600))
		check(t, os.Rename(path+".tmp", path))
	}
	return func(dir string, _ obj) { path = filepath.Join(dir, "review.clock"); set(0) }, set
}

func retentionPage(t *testing.T, s *service, path, want, absent string) string {
	t.Helper()
	user := s.token(t, "human", "demo", nil)
	deadline := time.Now().Add(2 * time.Second)
	for {
		p := s.page(t, user, path, nil, "", 200)
		if strings.Contains(p, want) && !strings.Contains(p, absent) {
			return p
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected %q without %q in %s", want, absent, p)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestRetentionCompleted(t *testing.T) {
	setup, set := retentionClock(t)
	s := launch(t, setup)
	id := s.pendingID(t, "demo", original)
	user := s.token(t, "human", "demo", nil)
	path := "/actions/" + id
	decide := func(op string) {
		f := decisionForm(t, s.page(t, user, path, nil, "", 200), op)
		if op == "edit" {
			f.Set("edit:/title", "Revised")
		}
		s.page(t, user, path+"/decision", f, origin, 303)
	}
	decide("edit")
	set(time.Second)
	decide("reject")
	history := "/history/" + id
	set(30*day + time.Second - time.Millisecond)
	retentionPage(t, s, history, "Revised", "purged")
	set(30*day + time.Second)
	retentionPage(t, s, history, "purged", "Hello")
	retentionPage(t, s, path, "purged", "Revised")
	if got := s.submit(t, "demo", original).StructuredContent; got.ID != id || got.Status != "rejected" {
		t.Fatal(got)
	}
	if got := s.submit(t, "demo", strings.Replace(original, "Hello", "changed", 1)).StructuredContent; got.Status != float64(409) {
		t.Fatal(got)
	}

	set(365 * day)
	retentionPage(t, s, history, "rejected · Revision", "proposed · Revision")
	if got := s.submit(t, "demo", original).StructuredContent; got.ID != id {
		t.Fatal(got)
	}
	set(365*day + time.Second)
	retentionPage(t, s, history, id, "rejected · Revision")
	if got := s.pendingID(t, "demo", original); got == id {
		t.Fatal("expired replay key")
	}
}

func TestRetentionRetry(t *testing.T) {
	setup, set := retentionClock(t)
	s := launch(t, setup, func(_ string, d obj) { d["actions"].([]any)[0].(obj)["max_attempts"] = 1 })
	id, _ := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, id, "exhausted")
	path := "/delivery/" + id
	user := s.token(t, "human", "demo", nil)
	set(89 * day)
	form := retryForm(t, s.page(t, user, path, nil, "", 200))
	s.page(t, user, path+"/retry", form, origin, 303)
	expectDelivery(t, s, id, "exhausted")
	set(90*day - time.Millisecond)
	form = retryForm(t, s.page(t, user, path, nil, "", 200))
	set(90 * day)
	s.page(t, user, path+"/retry", form, origin, 403)
	retentionPage(t, s, path, "unknown", "Resume delivery")
	retentionPage(t, s, "/history/"+id, "purged", "Hello")
	expectDelivery(t, s, id, "unknown")
}

func TestRetentionOverrides(t *testing.T) {
	setup, set := retentionClock(t)
	s := launch(t, setup, func(_ string, d obj) {
		d["retention"] = obj{"payload_days": 3, "audit_days": 1, "idempotency_days": 2, "unresolved_delivery_days": 1}
		a := d["actions"].([]any)[0].(obj)
		a["retention"] = obj{"payload_days": 1}
		a["approval_ttl_seconds"] = 3 * 86400
		a["max_attempts"] = 1
	})
	id := s.pendingID(t, "demo", original)
	path := "/actions/" + id
	delivered, _ := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, delivered, "exhausted")
	set(day)
	expectDelivery(t, s, delivered, "unknown")
	retentionPage(t, s, "/history/"+id, id, "proposed · Revision")
	set(2 * day)
	if s.pendingID(t, "demo", original) != id {
		t.Fatal("lost active key")
	}
	retentionPage(t, s, path, "Hello", "purged")
	set(4 * day)
	retentionPage(t, s, path, "purged", "Hello")
	if got := s.submit(t, "demo", original).StructuredContent; got.ID != id || got.Status != "expired" {
		t.Fatal(got)
	}
	set(5 * day)
	retentionPage(t, s, path, "purged", "Hello")
	if got := s.pendingID(t, "demo", original); got == id {
		t.Fatal("expired replay key")
	}
}

func TestRetentionInFlight(t *testing.T) {
	setup, set := retentionClock(t)
	var attempts atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	s, receiver := serveNotes(t, func(e *executor.Executor, w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		e.ServeHTTP(w, r)
	}, setup, func(_ string, d obj) {
		a := d["actions"].([]any)[0].(obj)
		a["timeout_seconds"] = 10
		a["max_attempts"] = 1
		a["retention"] = obj{"audit_days": 1}
	})
	id, _ := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, id, "exhausted")
	set(89 * day)
	user := s.token(t, "human", "demo", nil)
	path := "/delivery/" + id
	form := retryForm(t, s.page(t, user, path, nil, "", 200))
	s.page(t, user, path+"/retry", form, origin, 303)
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("no retry")
	}
	set(90 * day)
	retentionPage(t, s, "/history/"+id, id, "resumed")
	retentionPage(t, s, "/actions/"+id, "Hello", "purged")
	close(release)
	expectDelivery(t, s, id, "delivered")
	set(120*day - time.Millisecond)
	retentionPage(t, s, "/actions/"+id, "Hello", "purged")
	set(120 * day)
	retentionPage(t, s, "/actions/"+id, "purged", "Hello")
	retentionPage(t, s, "/history/"+id, "purged", "Hello")
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 || notes[0].Content != "Hello" {
		t.Fatal(notes)
	}
}

func TestRetentionRetryAfter(t *testing.T) {
	setup, set := retentionClock(t)
	var n atomic.Int32
	s, _ := serveNotes(t, func(_ *executor.Executor, w http.ResponseWriter, _ *http.Request) {
		if n.Add(1) > 2 {
			w.Header().Set("Retry-After", "172800")
		}
		w.WriteHeader(503)
	}, setup)
	id, _ := decideDelivery(t, s, "local", "approve")
	expectDelivery(t, s, id, "exhausted")
	set(89 * day)
	user := s.token(t, "human", "demo", nil)
	path := "/delivery/" + id
	form := retryForm(t, s.page(t, user, path, nil, "", 200))
	s.page(t, user, path+"/retry", form, origin, 303)
	expectDelivery(t, s, id, "exhausted")
	retentionPage(t, s, path, "Resume delivery", "Next attempt")
	set(90 * day)
	expectDelivery(t, s, id, "unknown")
}

func TestRetentionUnbound(t *testing.T) {
	setup, set := retentionClock(t)
	s := launch(t, setup, unboundFixture(t))
	const id = "5f2d4cdf-6317-4043-b23c-1f3b60d0bd71"
	expectDelivery(t, s, id, "suspended")
	set(89 * day)
	s = restartReview(t, s, func(_ obj) {})
	set(90 * day)
	expectDelivery(t, s, id, "unknown")
	user := s.token(t, "human", "demo", nil)
	for _, section := range []string{"/actions/", "/history/", "/delivery/"} {
		s.page(t, user, section+id, nil, "", 403)
	}
}
