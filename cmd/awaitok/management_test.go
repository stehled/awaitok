package main

import (
	"awaitok/internal/proposal"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHealthStates(t *testing.T) {
	db, err := proposal.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	h := management(ctx, db, false)
	check := func(path string, status int) string {
		t.Helper()
		recorder := httptest.NewRecorder()
		h.ServeHTTP(recorder, httptest.NewRequest("GET", path, nil))
		if recorder.Code != status {
			t.Fatalf("%s: %v", path, recorder.Code)
		}
		return recorder.Body.String()
	}
	for _, p := range []string{"/health", "/health/live", "/health/startup", "/health/ready"} {
		check(p, 200)
	}
	check("/metrics", 404)
	check("/mcp", 404)
	h = management(ctx, db, true)
	if data := check("/metrics", 200); !strings.Contains(data, "awaitok_outbox_pending 0") {
		t.Fatal(data)
	}
	stop()
	check("/health/ready", 503)
	check("/health/live", 200)
	db.Close()
	h = management(context.Background(), db, false)
	check("/health", 503)
	check("/health/live", 200)
}
func TestMCPCanonicalPath(t *testing.T) {
	mux := mcpRouter()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) })
	for path, status := range map[string]int{"/mcp/": 308, "/mcp/?a=1": 308, "/mcp": 401, "/": 404, "/sse": 404, "/mcp/x": 404} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader("body")))
		if w.Code != status || status == 308 && w.Header().Get("Location") != strings.Replace(path, "/mcp/", "/mcp", 1) {
			t.Fatalf("%s: %v", path, w)
		}
	}
}
func TestInstallPreservesKeys(t *testing.T) {
	root := t.TempDir()
	args := []string{"--dir", root, "--non-interactive"}
	if err := setup(args); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(root, "secrets/awaitok-ml-dsa-44")
	pub := filepath.Join(root, "public/awaitok-ml-dsa-44.pub")
	path := filepath.Join(root, "config/deployment.json")
	original := map[string]string{}
	for _, p := range []string{key, pub, path} {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		original[p] = string(data)
	}
	if err := setup(args); err != nil {
		t.Fatal(err)
	}
	for p, want := range original {
		data, err := os.ReadFile(p)
		if err != nil || string(data) != want {
			t.Fatalf("changed %s", p)
		}
	}
	if err := os.Remove(pub); err != nil {
		t.Fatal(err)
	}
	if setup(args) == nil {
		t.Fatal("missing public key accepted")
	}
	if _, err := os.Stat(pub); !os.IsNotExist(err) {
		t.Fatal("unexpected key rotation")
	}
}
