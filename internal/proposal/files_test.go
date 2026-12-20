package proposal

import (
	"awaitok/internal/catalog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReservationLifecycle(t *testing.T) {
	s, _ := reviewFixture(t)
	p := catalog.Principal{Issuer: "demo", Subject: "author"}
	f := catalog.FileSettings{Enabled: true, PublicBaseURL: "https://files.example.org", Storage: 8, Types: []string{"text/plain"}, Grants: map[string][]string{"upload": {"writer"}}}
	f.Upload.Max = 4
	f.Upload.User = 4
	f.Upload.TTL = 60
	f.Upload.Unattached = 60
	f.Download.Slots = 1
	d := &catalog.Deployment{Files: f, Roles: map[string][]catalog.Principal{"writer": {p}}}
	if err := s.ConfigureRetention(d); err != nil {
		t.Fatal(err)
	}
	handler := s.Files(d)
	a := uploadArgs{Filename: "note.txt", Size: 4, MIME: "text/plain", Request: "reserve"}
	first := s.reserve(t.Context(), p, f, a).StructuredContent.(map[string]any)
	second := s.reserve(t.Context(), p, f, a).StructuredContent.(map[string]any)
	id := first["file_id"].(string)
	if second["file_id"] != id {
		t.Fatal("reservation replay changed file id")
	}
	a.Filename = "new.txt"
	if !s.reserve(t.Context(), p, f, a).IsError {
		t.Fatal("metadata conflict")
	}
	a.Request = "new"
	if !s.reserve(t.Context(), p, f, a).IsError {
		t.Fatal("quota exceeded")
	}
	upload := func(res map[string]any, content string, want int) {
		grant := res["upload"].(map[string]any)
		req := httptest.NewRequest(http.MethodPut, grant["url"].(string), strings.NewReader(content))
		req.Header.Set("Authorization", "Bearer "+grant["token"].(string))
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("If-None-Match", "*")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("got %d want %d", w.Code, want)
		}
	}
	upload(first, "text", http.StatusNotFound)
	upload(second, "\x00bin", http.StatusUnsupportedMediaType)
	upload(second, "text", http.StatusCreated)
	if _, err := s.db.Exec("UPDATE uploads SET expires=0 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.db.QueryRow("SELECT count(*) FROM file_blocks").Scan(&left); err != nil || left != 0 {
		t.Fatal("orphaned blocks", left, err)
	}
	if s.reserve(t.Context(), p, f, a).IsError {
		t.Fatal("quota not released")
	}
}

func TestReadFilesRequiresBothGrants(t *testing.T) {
	p := catalog.Principal{Issuer: "demo", Subject: "reviewer"}
	a := catalog.Action{Type: "test", Connections: []string{"local"}, Grants: map[string][]string{}}
	c := catalog.Connection{Files: catalog.FileLimits{Enabled: true}, Grants: map[string][]string{}}
	d := &catalog.Deployment{Files: catalog.FileSettings{Enabled: true}, Roles: map[string][]catalog.Principal{"reader": {p}}, Connections: map[string]catalog.Connection{"local": c}, Actions: []catalog.Action{a}}
	for _, action := range []bool{false, true} {
		for _, connection := range []bool{false, true} {
			delete(a.Grants, "read_files")
			delete(c.Grants, "read_files")
			if action {
				a.Grants["read_files"] = []string{"reader"}
			}
			if connection {
				c.Grants["read_files"] = []string{"reader"}
			}
			if canRead(d, p, a.Type, "local") != (action && connection) {
				t.Fatal(action, connection)
			}
		}
	}
}
