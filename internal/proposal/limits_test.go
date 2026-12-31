package proposal

import (
	"awaitok/internal/catalog"
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// heldBody reports the first read and then blocks, like a stalled client.
type heldBody struct {
	started chan struct{}
	io.Reader
}

func (b *heldBody) Read(p []byte) (int, error) {
	if b.started != nil {
		close(b.started)
		b.started = nil
	}
	return b.Reader.Read(p)
}

// hold serves r until the returned function ends its body.
func hold(t *testing.T, h http.Handler, r *http.Request) func() {
	t.Helper()
	body, end := io.Pipe()
	started, done := make(chan struct{}), make(chan struct{})
	r.Body = io.NopCloser(&heldBody{started, body})
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), r)
	}()
	select {
	case <-started:
	case <-done:
		t.Fatal("request ended before reading its body")
	}
	return func() {
		_ = end.Close()
		<-done
	}
}

func TestRequestsPerUser(t *testing.T) {
	x := newFlowFixture(t)
	x.d.Access.MCP.Requests, x.d.Access.MCP.RequestsPerUser = 3, 2
	h := Handler(x.d, x.Store, nil, func(r *http.Request) (catalog.Principal, error) {
		return catalog.Principal{Issuer: "demo", Subject: r.Header.Get("Subject")}, nil
	})
	request := func(subject, body string) *http.Request {
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
		r.Header.Set("Subject", subject)
		r.Header.Set("Accept", "application/json, text/event-stream")
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("MCP-Protocol-Version", "2025-11-25")
		return r
	}
	list := func(subject string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, request(subject, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if w.Code != want {
			t.Fatalf("%s: %d %s", subject, w.Code, w.Body)
		}
	}
	first, second := hold(t, h, request("slow", "")), hold(t, h, request("slow", ""))
	list("slow", 429)
	list("other", 200)
	first()
	list("slow", 200)
	second()
}

func TestToolSubscriptionEnds(t *testing.T) {
	x := newFlowFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, "POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":7,"method":"subscriptions/listen","params":{"notifications":{"toolsListChanged":true},"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"},"io.modelcontextprotocol/clientCapabilities":{}}}}`))
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("MCP-Protocol-Version", "2026-07-28")
	r.Header.Set("Mcp-Method", "subscriptions/listen")
	w := httptest.NewRecorder()
	Handler(x.d, x.Store, nil, x.verify).ServeHTTP(w, r)
	if ctx.Err() != nil || w.Code != 200 || !strings.Contains(w.Body.String(), `"resultType":"complete"`) {
		t.Fatal(ctx.Err(), w.Code, w.Body)
	}
}

func TestExpensiveNumbersRejected(t *testing.T) {
	x := newFlowFixture(t)
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"propose_note_create","arguments":{"connection":"personal","payload":{"title":1e1000000}}}}`))
	w := httptest.NewRecorder()
	Handler(x.d, x.Store, nil, x.verify).ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal(w.Code, w.Body)
	}
}

func TestStalledUploads(t *testing.T) {
	s, _ := reviewFixture(t)
	slow, other := catalog.Principal{Issuer: "demo", Subject: "slow"}, catalog.Principal{Issuer: "demo", Subject: "other"}
	f := catalog.FileSettings{Enabled: true, PublicBaseURL: "https://files.example.org", Storage: 1 << 20, Types: []string{"text/plain"}, Grants: map[string][]string{"upload": {"writer"}}}
	f.Upload.Max, f.Upload.User, f.Upload.TTL, f.Upload.Unattached = 4, 1<<10, 600, 600
	f.Upload.Slots, f.Upload.SlotsPerUser, f.Download.Slots = 2, 1, 1
	d := &catalog.Deployment{Files: f, Roles: map[string][]catalog.Principal{"writer": {slow, other}}}
	if err := s.ConfigureRetention(d); err != nil {
		t.Fatal(err)
	}
	h := s.Files(d)
	put := func(p catalog.Principal) *http.Request {
		t.Helper()
		m := s.reserve(t.Context(), p, f, uploadArgs{Filename: "note.txt", MIME: "text/plain", Size: 4}).StructuredContent.(map[string]any)["upload"].(map[string]any)
		r := httptest.NewRequest("PUT", m["url"].(string), strings.NewReader("text"))
		r.Header.Set("Authorization", "Bearer "+m["token"].(string))
		r.Header.Set("Content-Type", "text/plain")
		r.Header.Set("If-None-Match", "*")
		return r
	}
	serve := func(r *http.Request, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: %d %s", r.Method, w.Code, w.Body)
		}
	}
	release := hold(t, h, put(slow))
	blocked := put(slow)
	serve(blocked, 503)
	serve(put(other), 201)
	releaseOther := hold(t, h, put(other))
	// Every upload slot is taken. A download still reaches its token check.
	serve(httptest.NewRequest("GET", f.PublicBaseURL+"/v1/actions/a/revisions/1/files/b", nil), 404)
	release()
	blocked.Body = io.NopCloser(strings.NewReader("text"))
	serve(blocked, 201) // A busy response does not use up the token.
	releaseOther()
}

// replaceConnection makes the pool open a new connection, as it does after a
// client disconnects during a query.
func (x *flowFixture) replaceConnection() {
	x.t.Helper()
	if _, err := x.db.Exec("PRAGMA cache_size=777"); err != nil {
		x.t.Fatal(err)
	}
	conn, err := x.db.Conn(x.t.Context())
	if err != nil {
		x.t.Fatal(err)
	}
	if err := conn.Raw(func(any) error { return driver.ErrBadConn }); !errors.Is(err, driver.ErrBadConn) {
		x.t.Fatal(err)
	}
	_ = conn.Close()
	if x.number("PRAGMA cache_size") == 777 {
		x.t.Fatal("connection was not replaced")
	}
}

func (x *flowFixture) number(query string) (n int) {
	x.t.Helper()
	if err := x.db.QueryRow(query).Scan(&n); err != nil {
		x.t.Fatal(query, err)
	}
	return
}

func TestPurgeAfterConnectionReplacement(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%v", legacy), func(t *testing.T) {
			x := newFlowFixture(t)
			id := x.call("propose_workflow", diamond(), false)["workflow_id"].(string)
			x.decide(id, "approve")
			e := x.accepted()
			r := httptest.NewRequest("POST", x.d.Connections["personal"].ResultURL, strings.NewReader(`{"outcome":"failed","message":"PURGED-NOTE"}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer "+e.ResultAccess.Token)
			r.Header.Set("AwaitOK-Execution-ID", e.ExecutionID)
			x.report(r, 201)
			x.replaceConnection()
			if x.number("PRAGMA foreign_keys") != 1 || x.number("PRAGMA secure_delete") != 1 || x.number("PRAGMA busy_timeout") != 5000 {
				t.Fatal("new connection lost its settings")
			}
			if legacy {
				// Reproduce the state that earlier versions left behind.
				if _, err := x.db.Exec("PRAGMA foreign_keys=OFF"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := x.db.Exec("UPDATE actions SET completed_at=0 WHERE id=?", e.ActionID); err != nil {
				t.Fatal(err)
			}
			if err := x.cleanup(t.Context()); err != nil {
				t.Fatal(err)
			}
			if legacy {
				if x.number("SELECT count(*) FROM execution_messages") != 1 {
					t.Fatal("fixture left no orphaned message")
				}
				x.restart()
			}
			if n := x.number("SELECT count(*) FROM execution_messages"); n != 0 {
				t.Fatal("purge kept messages:", n)
			}
			if strings.Contains(x.review("/history/"+e.ActionID, nil, 200), "PURGED-NOTE") {
				t.Fatal("History shows a purged message")
			}
			if n := x.number("SELECT count(*) FROM pragma_foreign_key_check"); n != 0 {
				t.Fatal("orphaned rows:", n)
			}
		})
	}
}
