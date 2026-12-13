package main_test

import (
	"awaitok/examples/local/executor"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func discordFake(t *testing.T, respond func(http.ResponseWriter, *http.Request, string)) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body obj
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		mentions, _ := json.Marshal(body["allowed_mentions"])
		content, _ := body["content"].(string)
		if len(body) != 3 || body["flags"] != float64(4) || string(mentions) != `{"parse":[]}` || content == "" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("unsafe Discord body", body)
		}
		if r.Method == "POST" && r.URL.Query().Get("wait") != "true" {
			t.Error("missing wait")
		}
		respond(w, r, content)
	}))
	t.Cleanup(srv.Close)
	return notificationURL(t, srv.URL+"/synthetic-secret")
}

func nextDiscord(t *testing.T, ch chan string, want string) {
	t.Helper()
	select {
	case msg := <-ch:
		if msg != want {
			t.Fatalf("got %q want %q", msg, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("missing %q", want)
	}
}

func TestDiscordAppend(t *testing.T) {
	ch := make(chan string, 8)
	file := discordFake(t, func(w http.ResponseWriter, r *http.Request, body string) {
		ch <- r.Method + " " + body
		fmt.Fprint(w, `{"id":"1234"}`)
	})
	s := launch(t, sharedReview)
	s = restartReview(t, s, func(d obj) {
		d["notifications"] = obj{"team": obj{"provider": "discord", "url_file": file, "mode": "append", "types": []string{"note.create"}, "events": []string{"action.pending", "action.rejected"}, "templates": obj{"action.pending": "@everyone {{.Type}} {{.ActionID}}", "action.rejected": "{{.Event}} {{.ReviewURL}}"}}}
	})
	id, _ := decideDelivery(t, s, "private", "reject")
	nextDiscord(t, ch, "POST @everyone note.create "+id)
	nextDiscord(t, ch, "POST action.rejected "+origin+"/actions/"+id)
}

func TestDiscordUpdate(t *testing.T) {
	ch := make(chan string, 10)
	release := make(chan struct{})
	file := discordFake(t, func(w http.ResponseWriter, r *http.Request, body string) {
		ch <- r.Method + " " + r.URL.Path + " " + body
		if r.Method == "POST" {
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		fmt.Fprint(w, `{"id":"1234567890123456789"}`)
	})
	s, receiver, _ := noteReceiver(t)
	s = restartReview(t, s, func(d obj) {
		d["notifications"] = obj{"team": obj{"provider": "discord", "url_file": file, "mode": "update", "events": []string{"action.pending"}}}
	})
	id := s.pendingID(t, "demo", original)
	suffix := " · note.create · " + origin + "/actions/" + id
	nextDiscord(t, ch, "POST /synthetic-secret action.pending"+suffix)
	token := s.token(t, "human", "demo", nil)
	path := "/actions/" + id
	s.page(t, token, path+"/decision", decisionForm(t, s.page(t, token, path, nil, "", 200), "approve"), origin, 303)
	expectDelivery(t, s, id, "delivered")
	close(release)
	nextDiscord(t, ch, "PATCH /synthetic-secret/messages/1234567890123456789 delivery.delivered"+suffix)
	notes, err := receiver.Notes()
	check(t, err)
	if len(notes) != 1 {
		t.Fatal(notes)
	}
}

func TestDiscordChannels(t *testing.T) {
	deleted, limited := make(chan string, 10), make(chan string, 10)
	var edits atomic.Int32
	destination := func(ch chan string, id string) obj {
		file := discordFake(t, func(w http.ResponseWriter, r *http.Request, body string) {
			ch <- r.Method + " " + r.URL.Path + " " + body
			if r.Method == "PATCH" {
				if ch == deleted {
					w.WriteHeader(404)
					fmt.Fprint(w, `{"code":10008,"message":"Unknown Message"}`)
					return
				}
				if edits.Add(1) == 1 {
					w.Header().Set("Retry-After", "2")
					w.WriteHeader(429)
					return
				}
			}
			fmt.Fprintf(w, `{"id":%q}`, id)
		})
		return obj{"provider": "discord", "url_file": file, "mode": "update", "max_backoff_seconds": 1}
	}
	release := make(chan struct{})
	s, _ := serveNotes(t, func(e *executor.Executor, w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
			e.ServeHTTP(w, r)
		case <-r.Context().Done():
		}
	})
	s = restartReview(t, s, func(d obj) {
		d["notifications"] = obj{"gone": destination(deleted, "123"), "busy": destination(limited, "456")}
	})
	id := s.pendingID(t, "demo", original)
	second := s.pendingID(t, "demo", `{"connection":"private","payload":{"title":"Hi","content":"Hello"}}`)
	suffix := " · note.create · " + origin + "/actions/"
	for _, ch := range []chan string{deleted, limited} {
		for _, action := range []string{id, second} {
			nextDiscord(t, ch, "POST /synthetic-secret action.pending"+suffix+action)
		}
	}
	s = restartReview(t, s, func(obj) {})
	token := s.token(t, "human", "demo", nil)
	path := "/actions/" + id
	s.page(t, token, path+"/decision", decisionForm(t, s.page(t, token, path, nil, "", 200), "approve"), origin, 303)
	nextDiscord(t, deleted, "PATCH /synthetic-secret/messages/123 action.approved"+suffix+id)
	nextDiscord(t, limited, "PATCH /synthetic-secret/messages/456 action.approved"+suffix+id)
	start := time.Now()
	close(release)
	expectDelivery(t, s, id, "delivered")
	s = restartReview(t, s, func(obj) {})
	nextDiscord(t, limited, "PATCH /synthetic-secret/messages/456 delivery.delivered"+suffix+id)
	if time.Since(start) < 1800*time.Millisecond {
		t.Error("rate limit ignored")
	}
	select {
	case msg := <-deleted:
		t.Fatal("updated deleted message", msg)
	default:
	}
}

func TestDiscordLostCreateResponse(t *testing.T) {
	ch := make(chan string, 8)
	var calls atomic.Int32
	file := discordFake(t, func(w http.ResponseWriter, r *http.Request, body string) {
		ch <- r.Method + " " + body
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `{"id":`)
		case 2:
			w.WriteHeader(429)
			fmt.Fprint(w, `{"retry_after":1.8}`)
		default:
			fmt.Fprint(w, `{"id":"987"}`)
		}
	})
	s := launch(t, sharedReview)
	s = restartReview(t, s, func(d obj) {
		d["notifications"] = obj{"team": obj{"provider": "discord", "url_file": file, "mode": "update", "max_backoff_seconds": 1}}
	})
	id := s.pendingID(t, "demo", original)
	suffix := " · note.create · " + origin + "/actions/" + id
	nextDiscord(t, ch, "POST action.pending"+suffix)
	nextDiscord(t, ch, "POST action.pending"+suffix)
	start := time.Now()
	token := s.token(t, "human", "demo", nil)
	path := "/actions/" + id
	s.page(t, token, path+"/decision", decisionForm(t, s.page(t, token, path, nil, "", 200), "reject"), origin, 303)
	nextDiscord(t, ch, "POST action.rejected"+suffix)
	if time.Since(start) < 1700*time.Millisecond {
		t.Error("ignored Discord retry_after")
	}
}
