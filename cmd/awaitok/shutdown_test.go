package main_test

import (
	"awaitok/examples/local/executor"
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Wait for the server to accept the body, then finish it only after the
// listener closes. A hard shutdown loses the response to this request.
func TestDrainAcceptedMCPRequest(t *testing.T) {
	s := launch(t)
	token := s.token(t, "agent", "demo", nil)
	conn, err := net.Dial("tcp", s.mcp)
	check(t, err)
	defer conn.Close()
	deadline := time.Now().Add(3 * time.Second)
	check(t, conn.SetDeadline(deadline))
	_, err = fmt.Fprintf(conn, "POST /mcp HTTP/1.1\r\nHost: mcp.example.org\r\nCf-Access-Jwt-Assertion: %s\r\nAccept: text/event-stream, application/json\r\nContent-Type: application/json\r\nMCP-Protocol-Version: 2025-11-25\r\nExpect: 100-continue\r\nContent-Length: %d\r\nConnection: close\r\n\r\n", token, len(listTools))
	check(t, err)
	reader := bufio.NewReader(conn)
	read := func(status int) string {
		t.Helper()
		resp, err := http.ReadResponse(reader, nil)
		check(t, err)
		defer resp.Body.Close()
		if resp.StatusCode != status {
			t.Fatal(resp.Status)
		}
		body, err := io.ReadAll(resp.Body)
		check(t, err)
		return string(body)
	}
	read(100)
	check(t, s.cmd.Process.Signal(syscall.SIGTERM))
	waitForClosedListener(t, s.mcp, deadline)
	_, err = io.WriteString(conn, listTools)
	check(t, err)
	if !strings.Contains(read(200), "propose_note_create") {
		t.Fatal("missing tool during shutdown")
	}
	check(t, s.cmd.Wait())
}

func waitForClosedListener(t *testing.T, address string, deadline time.Time) {
	t.Helper()
	for {
		probe, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err != nil {
			break
		}
		probe.Close()
		if time.Now().After(deadline) {
			t.Fatal("listener still accepting requests")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDrainExecutorAcknowledgment(t *testing.T) {
	committed := make(chan struct{}, 1)
	release := make(chan struct{})
	s, receiver := serveNotes(t, func(e *executor.Executor, w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, r)
		committed <- struct{}{}
		select {
		case <-release:
			w.WriteHeader(rec.Code)
		case <-r.Context().Done():
		}
	}, func(_ string, d obj) {
		a := d["actions"].([]any)[0].(obj)
		a["timeout_seconds"] = 5
		a["max_attempts"] = 1
	})
	id, _ := decideDelivery(t, s, "local", "approve")
	select {
	case <-committed:
	case <-time.After(3 * time.Second):
		t.Fatal("no delivery")
	}
	check(t, s.cmd.Process.Signal(syscall.SIGTERM))
	waitForClosedListener(t, s.mcp, time.Now().Add(2*time.Second))
	close(release)
	check(t, s.cmd.Wait())
	s = serveFixture(t, s.cmd.Dir, s.key)
	expectDelivery(t, s, id, "delivered")
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 {
		t.Fatalf("got %d notes", len(notes))
	}
}
