package main_test

import (
	"database/sql"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func accountChoices(_ string, d obj) {
	d["roles"].(obj)["personal"] = []obj{{"issuer": issuer, "subject": "demo"}}
	a := d["actions"].([]any)[0].(obj)
	a["grants"].(obj)["propose"] = []string{"operator", "viewer"}
	a["connections"] = []string{"local", "private"}
	accounts := d["connections"].(obj)
	for _, id := range []string{"private", "another-type"} {
		accounts[id] = obj{"label": "Personal", "destination": accounts["local"].(obj)["destination"], "external_account_id": "example-private", "auth": obj{"mode": "signature"}, "grants": obj{"use": []string{"personal"}, "approve": []string{"personal"}}}
	}
}

func TestConnectionDiscovery(t *testing.T) {
	s := launch(t, accountChoices)
	for user, enum := range map[string]string{"demo": `["local","private"]`, "other": `["local"]`, "viewer": ""} {
		body := request(t, s.mcp, "mcp.example.org", s.token(t, "agent", user, nil), listTools, 200)
		if strings.Contains(body, "propose_note_create") != (enum != "") || enum != "" && (!strings.Contains(body, `"enum":`+enum) || !strings.Contains(body, `"required":["payload","connection"]`)) {
			t.Errorf("%s unexpected tools %s", user, body)
		}
	}
}

func TestConnectionSelection(t *testing.T) {
	s := launch(t, accountChoices)
	for _, selection := range []string{"", `"connection":"private",`, `"connection":"unknown",`, `"connection":null,`, `"connection":"local","destination":"invalid",`} {
		result := s.submit(t, "other", `{`+selection+`"request_id":"retry","payload":{"title":"Hi","content":"Hello"}}`)
		if !result.IsError || result.StructuredContent.ID != "" || len(result.Content) == 0 || (!strings.Contains(selection, "destination") && result.Content[0].Text != "/connection: unavailable") {
			t.Errorf("%s: %+v", selection, result)
		}
	}
	if result := s.submit(t, "demo", `{"connection":"another-type","payload":{"title":"Hi","content":"Hello"}}`); !result.IsError {
		t.Fatal(result)
	}
	s.pendingID(t, "other", `{"connection":"local","request_id":"retry","payload":{"title":"Hi","content":"Hello"}}`)
}

func TestConnectionReplay(t *testing.T) {
	s := launch(t, accountChoices)
	const args = `{"connection":"private","request_id":"retry","payload":{"title":"Hi","content":"Hello"}}`
	id := s.pendingID(t, "demo", args)
	check(t, s.cmd.Process.Signal(os.Interrupt))
	check(t, s.cmd.Wait())
	s = serveFixture(t, s.cmd.Dir, s.key)
	result := s.submit(t, "demo", strings.Replace(args, "private", "local", 1))
	if !result.IsError || result.StructuredContent.Status != float64(409) || result.StructuredContent.Code != "request_id_conflict" {
		t.Errorf("changed account: %+v", result)
	}
	if s.pendingID(t, "demo", args) != id {
		t.Fatal("replay changed action")
	}
}

// unbound.sql is a disposable database exported from 6cd182d after
// two MCP proposals and a browser approval of the second.
func unboundFixture(t *testing.T) func(string, obj) {
	return func(dir string, _ obj) {
		fixture, err := os.ReadFile("testdata/unbound.sql")
		check(t, err)
		db, err := sql.Open("sqlite", filepath.Join(dir, "awaitok.db"))
		check(t, err)
		defer db.Close()
		_, err = db.Exec(string(fixture))
		check(t, err)
	}
}
func TestConnectionMigration(t *testing.T) {
	s := launch(t, unboundFixture(t))
	const pending = "/actions/43aedefc-dc22-4680-84ff-296ca31f3866"
	const queued = "/actions/5f2d4cdf-6317-4043-b23c-1f3b60d0bd71"
	expectReviewState(t, s, pending, "blocked")
	expectReviewState(t, s, queued, "approved")
	user := s.token(t, "human", "demo", nil)
	s.page(t, user, pending, nil, "", 403)
	s.page(t, user, queued, nil, "", 403)
}
