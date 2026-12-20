package webui

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestEmbeddedPages(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	x := "</textarea><script>alert(1)</script>"
	item := Item{ID: "abc", Type: "note.create", Revision: 2}
	op := Operation{Item: item, Delivery: "exhausted", Events: []AuditEvent{{Payload: x}}, Attempts: []Attempt{{Outcome: "HTTP 500"}}, CSRF: "csrf"}
	action := Action{Item: item, CSRF: "csrf", Raw: x, Fields: Field{Children: []Field{{Label: "Note", Value: x}}}, Editors: []Editor{{Path: "/content", Value: x}}, Changes: []Change{{Path: "/content", After: x}}}
	for _, tc := range []struct {
		name string
		data any
		want string
	}{
		{InboxPage, Inbox{Items: []Item{item}, Demo: true}, "Create sample proposal"},
		{ActionPage, action, "Changes since revision 1"},
		{ActionPage, Action{Item: item, Confirmation: "nonce", CSRF: "csrf"}, "Confirm approval"},
		{HistoryPage, []Operation{op}, "/history/abc"},
		{HistoryDetailPage, op, "&lt;script&gt;"},
		{DeliveriesPage, []Operation{op}, "/delivery/abc"},
		{DeliveryDetailPage, op, "Resume delivery"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r.Render(w, tc.name, tc.data)
			body := w.Body.String()
			if w.Code != 200 || !strings.Contains(body, tc.want) || !strings.Contains(body, "</html>") || strings.Contains(body, "<script") || strings.Contains(body, "<style") {
				t.Fatalf("invalid page %d: %s", w.Code, body)
			}
			if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src 'none'") {
				t.Fatal(w.Header())
			}
		})
	}
}

func TestAssetURLs(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	page := httptest.NewRecorder()
	r.Render(page, InboxPage, Inbox{})
	links := regexp.MustCompile(`<link rel="stylesheet" href="([^"]+)"`).FindAllStringSubmatch(page.Body.String(), -1)
	if len(links) != 4 {
		t.Fatalf("stylesheet links: %v", links)
	}
	for _, link := range links {
		path := link[1]
		w := httptest.NewRecorder()
		r.Assets().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != 200 || w.Body.Len() == 0 || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/css") || w.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
			t.Fatalf("%s: %v", path, w.Result())
		}
		if !strings.HasPrefix(path, fmt.Sprintf("/assets/%x/css/", sha256.Sum256(w.Body.Bytes()))) {
			t.Fatal(path)
		}
	}
	for _, path := range []string{"/assets/", "/assets/css/base.css", "/assets/incorrect/css/base.css", "/assets/templates/pages/action.html", "/templates/layouts/base.html"} {
		w := httptest.NewRecorder()
		r.Assets().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
}

func TestRenderErrorDoesNotWritePartialHTML(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.Render(w, ActionPage, struct{}{})
	if w.Code != 500 || w.Body.String() != "page unavailable\n" {
		t.Fatalf("%d: %q", w.Code, w.Body.String())
	}
}
