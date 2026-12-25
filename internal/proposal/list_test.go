package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func reviewFixture(t testing.TB) (*Store, http.Handler) {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "review.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	p := catalog.Principal{Issuer: "test", Subject: "reviewer"}
	grants := map[string][]string{"approve": {"team"}, "history": {"team"}, "retry": {"team"}}
	d := &catalog.Deployment{Roles: map[string][]catalog.Principal{"team": {p}}, Connections: map[string]catalog.Connection{"local": {Grants: grants}}, Actions: []catalog.Action{{Type: "note.create", Connections: []string{"local", "private"}, Grants: grants}}}
	h, err := Review(d, s, func(*http.Request) (catalog.Principal, error) { return p, nil })
	if err != nil {
		t.Fatal(err)
	}
	return s, h
}

func BenchmarkReview100K(b *testing.B) {
	s, h := reviewFixture(b)
	_, err := s.db.Exec(`BEGIN;
 WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<100000)
 INSERT INTO actions(id,issuer,subject,type,status,current_revision,expires_at,connection_id)
 SELECT printf('%08d',i),'test','demo','note.create',CASE WHEN i<=10000 THEN 'pending' ELSE 'approved' END,1,4102444800000+i,'local' FROM seq;
 INSERT INTO revisions SELECT id,1,CAST('{"connection_id":"local","payload":{"title":"Hi"}}' AS BLOB),'hash' FROM actions;
 INSERT INTO outbox(action_id,revision,destination,envelope,delivery_status)
 SELECT id,1,'local',x'00','delivered' FROM actions WHERE status='approved';
 INSERT INTO execution_results SELECT id,1,'succeeded' FROM actions WHERE status='approved' AND CAST(id AS INTEGER)%2=0;
 COMMIT;`)
	if err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct{ name, method, path string }{{"inbox", "GET", "/"}, {"refresh", "HEAD", "/"}, {"history", "GET", "/history?status=approved&page=10"}, {"execution", "GET", "/history?execution=executed&page=10"}} {
		b.Run(tc.name, func(b *testing.B) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			for b.Loop() {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != 200 {
					b.Fatal(w.Code, w.Body.String())
				}
			}
		})
	}
}

func TestReviewMigrationFromV4(t *testing.T) {
	path := filepath.Join(t.TempDir(), "existing.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(schema + `
 ALTER TABLE outbox ADD COLUMN delivery_status TEXT DEFAULT 'queued';
 INSERT INTO actions VALUES('a','i','p','note.create','approved',1,10);
 INSERT INTO revisions VALUES('a',1,CAST('{"connection_id":"local"}' AS BLOB),'h');
 INSERT INTO outbox VALUES('a',1,'local',x'00','delivered');
 PRAGMA user_version=4;`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	var account, state string
	if err = s.db.QueryRow("SELECT connection_id,delivery_state FROM actions").Scan(&account, &state); err != nil || account != "local" || state != "delivered" {
		t.Fatal(account, state, err)
	}
}

func TestReviewScopedPagination(t *testing.T) {
	s, h := reviewFixture(t)
	exec := func(q string) {
		t.Helper()
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	get := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w
	}
	version := func() string { return get("HEAD", "/").Header().Get("AwaitOK-Inbox-Version") }
	initial := version()
	exec(`INSERT INTO actions(id,issuer,subject,type,status,current_revision,expires_at,connection_id)
 VALUES('secret','test','hidden','note.create','pending',1,4102444800000,'private')`)
	if initial == "" || initial != version() {
		t.Fatal("private account affected refresh")
	}
	exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<26)
 INSERT INTO actions(id,issuer,subject,type,status,current_revision,expires_at,connection_id)
 SELECT printf('item%02d',i),'test','demo','note.create','pending',1,4102444800000,'local' FROM seq`)
	page := get("GET", "/?page=2&status=pending")
	body := page.Body.String()
	v := version()
	if v == initial || page.Header().Get("AwaitOK-Inbox-Version") != v || !strings.Contains(body, "/actions/item26") || strings.Count(body, "/actions/") != 1 || strings.Contains(body, "private") {
		t.Fatal(body)
	}
	exec("UPDATE actions SET current_revision=2 WHERE id='item26'")
	if v == version() {
		t.Fatal("edit did not invalidate inbox")
	}
	if strings.Contains(get("GET", "/history?account=private").Body.String(), "secret") {
		t.Fatal("unauthorized row")
	}
	exec("UPDATE actions SET expires_at=1 WHERE id='item01'")
	if !strings.Contains(get("GET", "/history?status=expired").Body.String(), "/history/item01") {
		t.Fatal("projected expiry missing")
	}
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	scope := `[["note.create","local"]]`
	before, err := inboxVersion(t.Context(), tx, 0, scope)
	if err != nil {
		t.Fatal(err)
	}
	after, err := inboxVersion(t.Context(), tx, 1, scope)
	if err != nil || before == after {
		t.Fatal("deadline did not invalidate inbox", err)
	}
}

func TestInboxOmitsStaleActions(t *testing.T) {
	s, h := reviewFixture(t)
	_, err := s.db.Exec(`INSERT INTO actions(id,issuer,subject,type,status,current_revision,expires_at,connection_id)
 SELECT value,'test','demo','note.create','blocked',1,4102444800000,'local' FROM json_each('["prohibited","drifted","both"]');
 INSERT INTO revisions SELECT id,1,CAST('{"connection_id":"local","payload":{}}' AS BLOB),'hash' FROM actions;
 INSERT INTO policy_results(action_id,rule_id,outcome,config_sha256,public_message,stale) VALUES
 ('prohibited','r','blocked','',  '',0),('drifted','','manual','','',1),('both','r','blocked','','',1)`)
	if err != nil {
		t.Fatal(err)
	}
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	inbox, history := get("/"), get("/history?status=blocked")
	for id, open := range map[string]bool{"prohibited": true, "drifted": false, "both": false} {
		if strings.Contains(inbox, "/actions/"+id) != open || !strings.Contains(history, "/history/"+id) {
			t.Fatal(id, inbox, history)
		}
		if strings.Contains(get("/history/"+id), "can no longer be decided") == open {
			t.Fatal("wrong explanation", id)
		}
	}
	if !strings.Contains(inbox, `class="count">1<`) {
		t.Fatal(inbox)
	}
}

func TestInboxMessagePreview(t *testing.T) {
	a := catalog.Action{SHA256: "pin", Validator: &jsonschema.Schema{Properties: map[string]*jsonschema.Schema{
		"to": {Title: "Recipient"}, "body": {Title: "Message"},
	}}}
	raw := []byte(`{"contract_sha256":"pin","payload":{"subject":"undeclared","to":"+420123","body":"Ahoj\n` + strings.Repeat("č", 100) + `"}}`)
	var e webui.Entry
	inboxPreview(&e, a, raw)
	if len(e.Preview) != 2 || e.Preview[0].Label != "Recipient" || e.Preview[0].Value != "+420123" || e.Preview[1].Value != "Ahoj "+strings.Repeat("č", 91)+"…" {
		t.Fatal(e.Preview)
	}
	a.FieldOrder = []string{"/body", "/to"}
	var ordered webui.Entry
	inboxPreview(&ordered, a, raw)
	if len(ordered.Preview) != 2 || ordered.Preview[0].Label != "Message" {
		t.Fatal(ordered.Preview)
	}
	a.SHA256 = "changed"
	var stale webui.Entry
	inboxPreview(&stale, a, raw)
	if len(stale.Preview) != 0 {
		t.Fatal("preview used stale schema")
	}
}
