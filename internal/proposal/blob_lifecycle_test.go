package proposal

import (
	"awaitok/internal/blob"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type blockedDelete struct{ blob.Store }

func (blockedDelete) Delete(context.Context, string) error { return errors.New("storage unavailable") }

func TestObjectCleanupSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "awaitok.db")
	disk, err := blob.NewFilesystem(filepath.Join(dir, "files"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenWithBlobs(path, blockedDelete{disk})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"uncommitted", "deleted", "partial", "keep"} {
		_, err = s.db.Exec("INSERT INTO uploads(id,issuer,subject,filename,mime,size,expires) VALUES(?,'i','s','n','text/plain',1,0)", id)
		if err != nil {
			t.Fatal(err)
		}
		if id != "partial" {
			putTestFile(t, s, id)
		}
	}
	if err = os.Mkdir(filepath.Join(dir, "files", "pa"), 0700); err != nil {
		t.Fatal(err)
	}
	temp := filepath.Join(dir, "files", "pa", "partial.blob.part")
	if err = os.WriteFile(temp, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("UPDATE uploads SET sha=? WHERE id IN ('keep','deleted')", digest([]byte("a"))); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("DELETE FROM uploads WHERE id='deleted'"); err != nil {
		t.Fatal(err)
	}
	s.drainDeletes(t.Context())
	if !hasTestFile(t, s, "deleted") {
		t.Fatal("test double did not block deletion")
	}
	var due int64
	if err = s.db.QueryRow("SELECT retry_at FROM pending_file_deletes WHERE id='deleted' AND attempts=1").Scan(&due); err != nil || due == 0 {
		t.Fatal("missing retry deadline", due, err)
	}
	if _, err = s.db.Exec("UPDATE pending_file_deletes SET retry_at=0 WHERE attempts=1"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if hasTestFile(t, s, "uncommitted") || hasTestFile(t, s, "deleted") || !hasTestFile(t, s, "keep") {
		t.Fatal("incorrect recovery")
	}
	if _, err = os.Stat(temp); !os.IsNotExist(err) {
		t.Fatal("stale upload", err)
	}
	var pending int
	if err = s.db.QueryRow("SELECT count(*) FROM pending_file_deletes").Scan(&pending); err != nil || pending != 0 {
		t.Fatal(pending, err)
	}
}

func TestUpgradeExportsLegacyAttachments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "awaitok.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`DROP TRIGGER queue_file_delete; DROP TABLE pending_file_deletes;
 CREATE TABLE file_blocks(file_id TEXT,part INTEGER,data BLOB);
 INSERT INTO file_blocks VALUES('legacy',1,x'6364'),('legacy',0,x'6162');
 PRAGMA user_version=7;`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec("INSERT INTO uploads(id,issuer,subject,filename,mime,size,expires,sha) VALUES('legacy','i','s','note','text/plain',4,0,?)", digest([]byte("abcd")))
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err = blob.Verify(t.Context(), s.blobs, "legacy", 4, digest([]byte("abcd"))); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err = s.db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name='file_blocks'").Scan(&tables); err != nil || tables != 0 {
		t.Fatal("legacy table remains", err)
	}
	if _, err = s.blobs.Put(t.Context(), "legacy", 4, strings.NewReader("xxxx")); err == nil {
		t.Fatal("overwrote migrated data")
	}
}

func TestDeleteFailuresCannotStarveLaterFiles(t *testing.T) {
	s, _ := reviewFixture(t)
	disk := s.blobs
	s.blobs = blockedDelete{disk}
	_, err := s.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<128)
 INSERT INTO pending_file_deletes(id) SELECT 'stuck-'||i FROM n;`)
	if err != nil {
		t.Fatal(err)
	}
	s.drainDeletes(t.Context())
	metrics, err := s.Metrics(t.Context())
	if err != nil || !strings.Contains(metrics, "awaitok_files_delete_errors_total 128\n") || !strings.Contains(metrics, "awaitok_files_retrying_deletes 128\n") {
		t.Fatal(metrics, err)
	}
	s.blobs = disk
	putTestFile(t, s, "later")
	if _, err = s.db.Exec("INSERT INTO pending_file_deletes(id) VALUES('later')"); err != nil {
		t.Fatal(err)
	}
	s.drainDeletes(t.Context())
	if hasTestFile(t, s, "later") {
		t.Fatal("backlog blocked a new deletion")
	}
}

func TestUpgradeKeepsQueuedDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "awaitok.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	putTestFile(t, s, "queued")
	_, err = s.db.Exec(`DROP INDEX file_delete_due;
 ALTER TABLE pending_file_deletes DROP COLUMN attempts;
 ALTER TABLE pending_file_deletes DROP COLUMN retry_at;
 INSERT INTO pending_file_deletes(id) VALUES('queued');
 PRAGMA user_version=8;`)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if hasTestFile(t, s, "queued") {
		t.Fatal("lost schema 8 deletion job")
	}
}
