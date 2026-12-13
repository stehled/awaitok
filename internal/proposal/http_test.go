package proposal_test

import (
	"awaitok/internal/catalog"
	"awaitok/internal/proposal"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fixture struct {
	dir  string
	url  string
	key  string
	stop func()
}

func start(t *testing.T, dir string) *fixture {
	t.Helper()
	deployment, err := catalog.Load(filepath.Join(dir, "deployment.json"))
	if err != nil {
		t.Fatal(err)
	}
	store, err := proposal.Open(filepath.Join(dir, "awaitok.db"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{dir: dir, key: rand.Text()}
	server := httptest.NewServer(proposal.Handler(deployment, store, nil, func(r *http.Request) (catalog.Principal, error) {
		subject := r.Header.Get("Subject")
		if !hmac.Equal([]byte(r.Header.Get("Signature")), []byte(f.sign(subject))) {
			return catalog.Principal{}, fmt.Errorf("unauthenticated")
		}
		return catalog.Principal{Issuer: "https://your-team.cloudflareaccess.com", Subject: subject}, nil
	}))
	f.url = server.URL
	f.stop = func() {
		server.Close()
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() {
		if f.stop != nil {
			f.stop()
		}
	})
	return f
}

func (f *fixture) sign(subject string) string {
	h := hmac.New(sha256.New, []byte(f.key))
	h.Write([]byte(subject))
	return fmt.Sprintf("%x", h.Sum(nil))
}

func (f *fixture) post(t *testing.T, subject, method, params string) *http.Response {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params)
	req, err := http.NewRequest("POST", f.url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	if subject != "" {
		req.Header.Set("Subject", subject)
		req.Header.Set("Signature", f.sign(subject))
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func TestUnsignedRequestsDenied(t *testing.T) {
	dir := t.TempDir()
	if err := catalog.Init(dir); err != nil {
		t.Fatal(err)
	}
	f := start(t, dir)
	if got := f.post(t, "", "tools/list", "{}").StatusCode; got != 401 {
		t.Errorf("unsigned request returned %d", got)
	}
}

func (f *fixture) rpc(t *testing.T, subject, method, params string) map[string]any {
	t.Helper()
	resp := f.post(t, subject, method, params)
	var message struct {
		Result map[string]any
		Error  json.RawMessage
	}
	if err := json.NewDecoder(resp.Body).Decode(&message); err != nil || message.Result == nil {
		t.Fatalf("%s: HTTP %d: %s %v", method, resp.StatusCode, message.Error, err)
	}
	return message.Result
}

func TestDiscovery(t *testing.T) {
	dir := t.TempDir()
	if err := catalog.Init(dir); err != nil {
		t.Fatal(err)
	}
	f := start(t, dir)
	result := f.rpc(t, "demo", "tools/list", "{}")
	for _, item := range result["tools"].([]any) {
		tool := item.(map[string]any)
		if tool["name"] != "propose_note_create" {
			continue
		}
		schema, _ := json.Marshal(tool["inputSchema"])
		const want = `{"$schema":"https://json-schema.org/draft/2020-12/schema","additionalProperties":false,"properties":{"connection":{"enum":["local"],"type":"string"},"payload":{"$schema":"https://json-schema.org/draft/2020-12/schema","additionalProperties":false,"properties":{"content":{"type":"string"},"title":{"minLength":1,"type":"string"}},"required":["title","content"],"type":"object"},"request_id":{"minLength":1,"type":"string"}},"required":["payload","connection"],"type":"object"}`
		if tool["description"] != "Create a local note." || string(schema) != want {
			t.Fatalf("incorrect tool: %v", tool)
		}
		return
	}
	t.Fatal("missing note tool")
}

func TestProposalSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	if err := catalog.Init(dir); err != nil {
		t.Fatal(err)
	}
	f := start(t, dir)
	result := f.rpc(t, "demo", "tools/call", `{"name":"propose_note_create","arguments":{"connection":"local","payload":{"title":"Hi","content":"Body"}}}`)
	data, ok := result["structuredContent"].(map[string]any)
	id, _ := data["action_id"].(string)
	if !ok || id == "" || data["status"] != "pending" {
		t.Fatalf("proposal: %v", result)
	}
	path := filepath.Join(dir, "deployment.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), `"operator": [`, `"operator": [{"issuer":"https://your-team.cloudflareaccess.com","subject":"other"},`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	f.stop()
	f.stop = nil
	f = start(t, dir)
	lookup := fmt.Sprintf(`{"name":"get_action","arguments":{"action_id":%q}}`, id)
	if other := f.rpc(t, "other", "tools/call", lookup); other["isError"] != true || other["structuredContent"] != nil {
		t.Fatalf("another user saw action: %v", other)
	}
	got := f.rpc(t, "demo", "tools/call", lookup)["structuredContent"].(map[string]any)
	if got["action_id"] != id || got["status"] != "pending" {
		t.Fatalf("lookup: %v", got)
	}
}

func TestFieldErrors(t *testing.T) {
	dir := t.TempDir()
	if err := catalog.Init(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "note.create.json")
	note, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	nested := strings.Replace(string(note), `"title": {`, `"author":{"$ref":"#/$defs/contact"},"title": {`, 1)
	nested = strings.Replace(nested, `"inputSchema": {`, `"inputSchema":{"$defs":{"contact":{"type":"object","properties":{"email":{"type":"string","format":"email"}},"additionalProperties":false}},`, 1)
	if err := os.WriteFile(path, []byte(nested), 0600); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "deployment.json")
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config, []byte(strings.Replace(string(data), fmt.Sprintf("%x", sha256.Sum256(note)), fmt.Sprintf("%x", sha256.Sum256([]byte(nested))), 1)), 0600); err != nil {
		t.Fatal(err)
	}
	f := start(t, dir)
	for _, tc := range []struct{ name, args, path string }{
		{"propose_note_create", `{"connection":"local","payload":{"title":"Hi","content":"Body","author":{"x/y~":true}}}`, "/payload/author/x~1y~0"},
		{"propose_note_create", `{"connection":"local","payload":{"title":"Hi","content":"Body","author":{"email":"oops"}}}`, "/payload/author/email"},
		{"propose_note_create", `{"connection":"local","payload":{"title":123,"content":"Body"}}`, "/payload/title"},
		{"propose_note_create", `{"connection":"local","payload":{"content":""}}`, "/payload/title"},
		{"propose_note_create", `{"connection":"local","payload":{"title":"Hi","content":"Body"},"roles":[]}`, "/roles"},
		{"propose_note_create", `{"connection":"local","payload":{"title":"Hi","content":"Body"},"request_id":123}`, "/request_id"},
		{"propose_note_create", `{"connection":"local"}`, "/payload"},
		{"propose_unknown", `{}`, "/name"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			result := f.rpc(t, "demo", "tools/call", fmt.Sprintf(`{"name":%q,"arguments":%s}`, tc.name, tc.args))
			fields, _ := result["structuredContent"].(map[string]any)
			errors, _ := fields["errors"].([]any)
			if result["isError"] != true || len(errors) != 1 {
				t.Fatalf("expected field error: %v", result)
			}
			field := errors[0].(map[string]any)
			if field["pointer"] != tc.path || field["reason"] == "" || field["reason"] == nil {
				t.Errorf("got %v", field)
			}
		})
	}
}

func TestDuplicateMembersAreRejected(t *testing.T) {
	dir := t.TempDir()
	if err := catalog.Init(dir); err != nil {
		t.Fatal(err)
	}
	f := start(t, dir)
	resp := f.post(t, "demo", "tools/call", `{"name":"get_action","name":"propose_note_create","arguments":{"connection":"local","payload":{"title":"Hi","content":"Body"}}}`)
	if resp.StatusCode != 400 {
		t.Errorf("duplicate tool name returned HTTP %d", resp.StatusCode)
	}
}
