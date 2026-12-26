package webui

import (
	"awaitok/pkg/webhook"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"html"
	"image/png"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestTimeline(t *testing.T) {
	op := Operation{Item: Item{Revision: 2}, Events: []AuditEvent{{At: 3, Event: "execution_succeeded"}, {At: 1, Event: "approved"}}, Attempts: []Attempt{{At: 2, Outcome: "HTTP 201"}}}
	got := op.Timeline()
	if len(got) != 3 || got[0].Event != "approved" || !got[1].Attempt || got[1].Revision != 2 || got[2].Event != "execution_succeeded" || op.Events[0].At != 3 {
		t.Fatal(got)
	}
}

func TestEmbeddedPages(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	x := "</textarea><script>alert(1)</script>"
	item := Item{ID: "abc", Type: "note.create", Revision: 2}
	op := Operation{Item: item, Delivery: "exhausted", Execution: "exhausted", Events: []AuditEvent{{Payload: x}}, Attempts: []Attempt{{Outcome: "HTTP 500"}}, CSRF: "csrf"}
	action := Action{Item: item, CSRF: "csrf", Raw: x, Fields: Field{Children: []Field{{Label: "Note", Value: x}}}, Editors: []Editor{{Path: "/content", Value: x}}, Changes: []Change{{Path: "/content", After: x}}}
	for _, tc := range []struct {
		name string
		data any
		want string
	}{
		{InboxPage, List{Items: []Entry{{Item: item, AccountID: "demo"}}, Demo: true}, "Create sample proposal"},
		{ActionPage, action, "Changes since revision 1"},
		{"page.workflow", WorkflowPage{Item: Item{Status: "pending"}, Steps: []WorkflowStepPage{{Name: "note", Action: action}}}, `class="panel payload"`},
		{ActionPage, Action{Item: item, Confirmation: "nonce", CSRF: "csrf"}, "Confirm approval"},
		{HistoryPage, List{Items: []Entry{{Item: item}}}, "/history/abc"},
		{HistoryDetailPage, op, "&lt;script&gt;"},
		{HistoryDetailPage, op, "/history/abc/retry"},
		{HistoryPage, List{Items: []Entry{{Item: item, Execution: "executed"}}}, `data-state="executed"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r.Render(w, tc.name, tc.data)
			body := w.Body.String()
			if w.Code != 200 || !strings.Contains(body, tc.want) || !strings.Contains(body, "</html>") || strings.Count(body, "<script") != 1 || !strings.Contains(body, `<script defer src="/assets/`) || strings.Contains(body, "<style") {
				t.Fatalf("invalid page %d: %s", w.Code, body)
			}
			if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("Content-Security-Policy"), "script-src '"+r.assets.integrity+"'") {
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
	r.Render(page, InboxPage, List{})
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

func TestAppIcons(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		r.Assets().ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != 200 {
			t.Fatal(path, w.Code)
		}
		return w
	}
	size := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		c, err := png.DecodeConfig(w.Body)
		if err != nil || w.Header().Get("Content-Type") != "image/png" {
			t.Fatal(w.Header(), err)
		}
		return fmt.Sprintf("%dx%d", c.Width, c.Height)
	}
	var manifest struct {
		Icons []struct{ Src, Type, Sizes, Purpose string }
	}
	if err := json.Unmarshal(get("/assets/app.webmanifest").Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	purposes := map[string]bool{}
	for _, icon := range manifest.Icons {
		w := get(icon.Src)
		if icon.Type == "image/png" {
			purposes[icon.Purpose+icon.Sizes] = true
			if size(w) != icon.Sizes {
				t.Fatal(icon)
			}
		}
	}
	if !purposes["any192x192"] || !purposes["any512x512"] || !purposes["maskable512x512"] {
		t.Fatal(purposes)
	}
	page := httptest.NewRecorder()
	r.Render(page, InboxPage, List{})
	links := regexp.MustCompile(`<link rel="(icon|apple-touch-icon)" href="([^"]+)"`).FindAllStringSubmatch(page.Body.String(), -1)
	if len(links) != 3 {
		t.Fatal(links)
	}
	for _, link := range links {
		if w := get(link[2]); link[1] == "apple-touch-icon" && size(w) != "180x180" {
			t.Fatal(link)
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

func TestListFiltersAndPagination(t *testing.T) {
	rows := []Group{{Type: "note.create", Account: "local", Status: "pending", Count: 26}, {Type: "note.create", Account: "local", Status: "blocked", Count: 1}}
	list := NewList("/", map[string][]string{"status": {"pending"}, "page": {"2"}}, rows)
	if list.Total != 26 || list.Page != 2 || list.Previous != "/?page=1&status=pending" || list.Next != "" {
		t.Fatal(list)
	}
	history := NewList("/history", map[string][]string{"status": {"approved"}, "execution": {"executed"}}, []Group{
		{Type: "note.create", Account: "local", Status: "approved", Execution: "executed", Count: 2},
		{Type: "note.create", Account: "local", Status: "approved", Execution: "delivered", Count: 3},
		{Type: "note.create", Account: "local", Status: "rejected", Count: 4},
	})
	if history.Total != 2 || !slices.Equal(history.Filters[3].Options, []string{"delivered", "executed"}) {
		t.Fatal(history)
	}
	empty := NewList("/", map[string][]string{"account": {"private"}}, rows)
	if empty.Total != 0 || len(empty.Filters[1].Options) != 1 {
		t.Fatal(empty)
	}
}

func TestScriptIntegrity(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	page := httptest.NewRecorder()
	r.Render(page, InboxPage, List{})
	path, err := r.assets.url("js/ui.js")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.Assets().ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	sum := sha256.Sum256(w.Body.Bytes())
	integrity := "sha256-" + base64.StdEncoding.EncodeToString(sum[:])
	csp := page.Header().Get("Content-Security-Policy")
	if w.Code != 200 || !strings.Contains(html.UnescapeString(page.Body.String()), `integrity="`+integrity+`"`) || !strings.Contains(csp, "script-src '"+integrity+"';") || strings.Contains(csp, "unsafe-") {
		t.Fatal(csp)
	}
}

func TestReviewDistinguishesJSONTypes(t *testing.T) {
	schema := &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{
		"paid": {Title: "Payment accepted"},
	}}
	fields := Describe("", schema, map[string]any{"paid": false, "text": "false", "items": []any{nil, json.Number("9007199254740993")}, "empty": ""})
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	r.Render(w, ActionPage, Action{Fields: fields, Raw: "{}"})
	for _, want := range []string{"Payment accepted", "<code>paid</code>", "boolean", "string", "array", "null", "number", "9007199254740993", "Empty string"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("missing %q", want)
		}
	}
}

func TestFieldOrder(t *testing.T) {
	f := Describe("", nil, map[string]any{
		"amount": 1, "items": []any{map[string]any{"name": "a", "price": 2}, map[string]any{"name": "b", "price": 3}},
		"to": "x", "zone": "z",
	})
	f.Sort([]string{"/to", "/items", "/items/*/price"})
	var paths []string
	var visit func(Field)
	visit = func(f Field) {
		paths = append(paths, f.Path)
		for _, child := range f.Children {
			visit(child)
		}
	}
	visit(f)
	want := []string{"", "/to", "/items", "/items/0", "/items/0/price", "/items/0/name", "/items/1", "/items/1/price", "/items/1/name", "/amount", "/zone"}
	if !slices.Equal(paths, want) {
		t.Fatal(paths)
	}
	edit := []string{"/zone", "/items/0/name", "/items/0/price", "/to", "/amount"}
	if got := SortPaths(edit, []string{"/to", "/items", "/items/*/price"}); !slices.Equal(got, []string{"/to", "/items/0/price", "/items/0/name", "/zone", "/amount"}) {
		t.Fatal(got)
	}
	if got := SortPaths(edit, nil); !slices.Equal(got, edit) {
		t.Fatal(got)
	}
}

func TestAttachmentLinks(t *testing.T) {
	r, err := New()
	if err != nil {
		t.Fatal(err)
	}
	files := []webhook.File{
		{ID: "doc", Filename: "invoice.pdf", ContentType: "application/pdf"},
		{ID: "pic", Filename: "image.png", ContentType: "image/png"},
		{ID: "other", Filename: "fake.png", ContentType: "image/svg+xml"},
	}
	item := Item{ID: "a", Revision: 2}
	for _, tc := range []struct {
		page   string
		model  any
		prefix string
	}{
		{ActionPage, Action{Item: item, Raw: "{}", Files: files, CanReadFiles: true}, "/actions/a/revisions/2/files/"},
		{HistoryDetailPage, Operation{Item: item, CanReadFiles: true, Events: []AuditEvent{{Revision: 1, Files: files}}}, "/actions/a/revisions/1/files/"},
		{ActionPage, Action{Item: item, Raw: "{}", Files: files}, ""},
		{ActionPage, Action{Item: item, Raw: "{}", Files: files, CanReadFiles: true, FilesExpired: true}, ""},
	} {
		w := httptest.NewRecorder()
		r.Render(w, tc.page, tc.model)
		body := w.Body.String()
		if w.Code != 200 {
			t.Fatal(body)
		}
		if tc.prefix == "" {
			if strings.Contains(body, "/files/") {
				t.Fatal("unexpected file access")
			}
			continue
		}
		if !strings.Contains(body, tc.prefix+"doc?preview=1") || !strings.Contains(body, tc.prefix+"pic?preview=1") || strings.Contains(body, "other?preview") || strings.Count(body, "<a download") != 3 {
			t.Fatal(body)
		}
	}
}
