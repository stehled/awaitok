package proposal

import (
	"awaitok/internal/blob"
	"awaitok/internal/catalog"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func putTestFile(t *testing.T, s *Store, id string) {
	t.Helper()
	if _, err := s.blobs.Put(t.Context(), id, 1, strings.NewReader("a")); err != nil {
		t.Fatal(err)
	}
}
func hasTestFile(t *testing.T, s *Store, id string) bool {
	t.Helper()
	f, err := s.blobs.Open(t.Context(), id)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = f.Close(); err != nil {
		t.Fatal(err)
	}
	return true
}

type fakeCapacity struct {
	blob.Store
	free int64
}

func (f *fakeCapacity) AvailableBytes() (int64, error) { return f.free, nil }

func TestReservationLifecycle(t *testing.T) {
	s, _ := reviewFixture(t)
	p := catalog.Principal{Issuer: "demo", Subject: "author"}
	f := catalog.FileSettings{Enabled: true, PublicBaseURL: "https://files.example.org", Storage: 8, Types: []string{"text/plain"}, Grants: map[string][]string{"upload": {"writer"}}}
	f.MinFree = 100
	f.Upload.Max = 4
	f.Upload.User = 4
	f.Upload.TTL = 60
	f.Upload.Unattached = 60
	f.Download.Slots = 1
	f.Upload.Slots, f.Upload.SlotsPerUser = 1, 1
	d := &catalog.Deployment{Files: f, Roles: map[string][]catalog.Principal{"writer": {p}}}
	if err := s.ConfigureRetention(d); err != nil {
		t.Fatal(err)
	}
	handler := s.Files(d)
	a := uploadArgs{Filename: "note.txt", Size: 4, MIME: "text/plain", Request: "reserve"}
	disk := &fakeCapacity{s.blobs, 103}
	s.blobs = disk

	if !s.reserve(t.Context(), p, f, a).IsError {
		t.Fatal("reservation crossed free space floor")
	}
	disk.free = 104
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
	disk.free = 103
	upload(second, "text", http.StatusInsufficientStorage)
	disk.free = 104
	if !s.startWrite(100, 4) {
		t.Fatal("expected room for one writer")
	}
	upload(second, "text", http.StatusInsufficientStorage)
	s.finishWrite(4)
	upload(first, "text", http.StatusNotFound)
	upload(second, "\x00bin", http.StatusUnsupportedMediaType)
	upload(second, "text", http.StatusCreated)
	metrics, err := s.Metrics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, sample := range []string{"files_min_free_bytes 100", "files_quota_bytes 8", "files_stored 1", "files_stored_bytes 4", "files_available_bytes 104", "files_reserved_bytes 0", "files_upload_bytes_total 4", "files_space_refusals_total 3"} {
		if !strings.Contains(metrics, "awaitok_"+sample+"\n") {
			t.Fatal(sample, metrics)
		}
	}
	if _, err := s.db.Exec("UPDATE uploads SET expires=0 WHERE id=?", id); err != nil {
		t.Fatal(err)
	}
	if err := s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if hasTestFile(t, s, id) {
		t.Fatal("orphaned object")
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

func TestDeliveredFileRetention(t *testing.T) {
	s, _ := reviewFixture(t)
	d, err := catalog.Load("../../examples/config/files.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ConfigureRetention(d); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMilli()
	for _, tc := range []struct {
		id, state string
		age       int64
		grant     bool
		keep      bool
	}{
		{"before", "delivered", dayMillis - 60000, false, true},
		{"after", "delivered", dayMillis + 60000, false, false},
		{"retry", "retrying", dayMillis + 60000, false, true},
		{"async", "delivered", dayMillis + 60000, true, true},
	} {
		_, err = s.db.Exec(`INSERT INTO actions(id,issuer,subject,type,status,current_revision,expires_at,delivery_state,completed_at)
 VALUES(?1,'demo','author','note.create','approved',1,0,?2,CASE WHEN ?2='delivered' THEN ?3 END)`, tc.id, tc.state, now-tc.age)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.Exec(`INSERT INTO uploads(id,issuer,subject,filename,mime,size,sha,expires,action_id)
 VALUES(?1,'demo','author','note.txt','text/plain',1,'hash',0,?1)`, tc.id); err != nil {
			t.Fatal(err)
		}
		putTestFile(t, s, tc.id)
		if tc.grant {
			if _, err = s.db.Exec("INSERT INTO file_grants(token_hash,action_id,revision,connection,expires) VALUES('hash',?,1,'local',?)", tc.id, now/1000+60); err != nil {
				t.Fatal(err)
			}
		}
		if err = s.cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
		kept := hasTestFile(t, s, tc.id)
		var purged bool
		if err = s.db.QueryRow("SELECT purged FROM actions WHERE id=?", tc.id).Scan(&purged); err != nil || kept != tc.keep || purged {
			t.Fatal(tc.id, kept, purged, err)
		}
	}
	if _, err = s.db.Exec("UPDATE file_grants SET expires=0"); err != nil {
		t.Fatal(err)
	}
	if err = s.cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db.QueryRow("SELECT count(*) FROM uploads WHERE id='async'").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}

func TestUnusedFileRowsRemoved(t *testing.T) {
	s, _ := reviewFixture(t)
	ctx := t.Context()
	d, err := catalog.Load("../../examples/config/files.json")
	if err != nil {
		t.Fatal(err)
	}
	if d.Files.Upload.TTL != 900 || d.Files.Upload.Unattached != 3600 {
		t.Fatal("unexpected upload deadlines")
	}
	if err = s.ConfigureRetention(d); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"reserved", "partial", "ready", "live"} {
		if _, err = s.db.Exec(`INSERT INTO uploads(id,issuer,subject,filename,mime,size,request_id,sha,expires)
 VALUES(?1,'demo','author','note.txt','text/plain',2,?1,CASE WHEN ?1='ready' THEN 'hash' ELSE '' END,CASE WHEN ?1='live' THEN ?2 ELSE 0 END)`, id, time.Now().Unix()+300); err != nil {
			t.Fatal(err)
		}
		if id != "reserved" {
			putTestFile(t, s, id)
		}
	}
	if err = s.cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	var remaining string
	if err = s.db.QueryRow("SELECT group_concat(id) FROM uploads").Scan(&remaining); err != nil || remaining != "live" {
		t.Fatal(remaining, err)
	}
	for _, id := range []string{"reserved", "partial", "ready", "live"} {
		if hasTestFile(t, s, id) != (id == "live") {
			t.Fatal("wrong file cleanup", id)
		}
	}
	p := catalog.Principal{Issuer: "demo", Subject: "author"}
	if s.reserve(ctx, p, d.Files, uploadArgs{Filename: "new.txt", MIME: "text/plain", Request: "reserved", Size: 1}).IsError {
		t.Fatal("reservation request ID not released")
	}
}

func TestTerminalFileCleanup(t *testing.T) {
	s, _ := reviewFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string, args ...any) { t.Helper(); _, err := s.db.Exec(q, args...); must(err) }
	d, err := catalog.Load("../../examples/config/files.json")
	must(err)
	must(s.ConfigureRetention(d))
	now := time.Now().UnixMilli()
	add := func(id, status string) {
		exec(`INSERT INTO actions(id,issuer,subject,type,status,current_revision,expires_at)
 VALUES(?,'demo','author','note.create',?,1,?)`, id, status, now-1000)
		exec(`INSERT INTO revisions VALUES(?,1,CAST('{"payload":{},"files":[{"id":"f"}]}' AS BLOB),'hash')`, id)
		exec(`INSERT INTO uploads(id,issuer,subject,filename,mime,size,sha,expires,action_id)
 VALUES(?1,'demo','author','note.txt','text/plain',1,'hash',0,?1)`, id)
		putTestFile(t, s, id)
	}
	verify := func(id string, keep bool) {
		t.Helper()
		var upload, purged bool
		block := hasTestFile(t, s, id)
		must(s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM uploads WHERE action_id=?1),purged FROM actions WHERE id=?1", id).Scan(&upload, &purged))
		if upload != keep || block != keep || purged {
			t.Fatalf("%s: upload=%t block=%t purged=%t", id, upload, block, purged)
		}
	}
	add("reject", "pending")
	tx, err := s.db.Begin()
	must(err)
	must(recordDecision(ctx, tx, catalog.Principal{Subject: "reviewer"}, detail{item: item{ID: "reject", Revision: 1}}, now, "rejected"))
	must(tx.Commit())
	s.drainDeletes(ctx)
	verify("reject", false)
	add("expired", "pending")
	add("blocked", "blocked")
	for _, id := range []string{"before", "after", "active", "fileless", "resumed"} {
		add(id, "approved")
		age := int64(7*dayMillis + 60000)
		if id == "before" {
			age = 7*dayMillis - 60000
		}
		exec("UPDATE actions SET unresolved_at=? WHERE id=?", now-age, id)
		exec(`INSERT INTO outbox(action_id,revision,destination,envelope,delivery_status)
 SELECT action_id,revision,'local',envelope,'exhausted' FROM revisions WHERE action_id=?`, id)
	}
	exec("UPDATE outbox SET delivery_status='queued' WHERE action_id='resumed'")
	exec("UPDATE outbox SET delivery_status='retrying',lease_until=1 WHERE action_id='active'")
	exec("UPDATE outbox SET envelope=CAST('{}' AS BLOB) WHERE action_id='fileless'")
	must(s.cleanup(ctx))
	for _, id := range []string{"expired", "blocked", "after", "resumed", "fileless"} {
		verify(id, false)
	}
	verify("before", true)
	verify("active", true)
	for id, want := range map[string]string{"after": "unknown", "resumed": "unknown", "before": "exhausted", "fileless": "exhausted", "active": "retrying"} {
		var state string
		must(s.db.QueryRow("SELECT delivery_status FROM outbox WHERE action_id=?", id).Scan(&state))
		if state != want {
			t.Fatal(id, state)
		}
	}
	exec("UPDATE outbox SET lease_until=0 WHERE action_id='active'")
	must(s.cleanup(ctx))
	verify("active", false)
}
