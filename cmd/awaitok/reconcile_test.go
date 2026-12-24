package main

import (
	"awaitok/internal/proposal"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReconcileReadOnly(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "awaitok.db")
	store, err := proposal.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	var clean bytes.Buffer
	if err = reconcileFiles(dir, &clean); err != nil || !bytes.Contains(clean.Bytes(), []byte(`"orphaned":[]`)) {
		t.Fatal(clean.String(), err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO uploads(id,issuer,subject,filename,mime,size,expires,sha) VALUES
 ('aaok','i','p','private','text/plain',1,0,'h'),
 ('aapending','i','p','private','text/plain',1,0,''),
 ('aalost','i','p','private','text/plain',1,0,'h'),
 ('aabad','i','p','private','text/plain',2,0,'h');
 INSERT INTO pending_file_deletes(id) VALUES('aaqueued');`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	shard := filepath.Join(dir, "files", "aa")
	if err = os.Mkdir(shard, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"aaok.blob", "aapending.blob.part", "aabad.blob", "aaqueued.blob", "aaorphan.blob", "unknown"} {
		if err = os.WriteFile(filepath.Join(shard, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Symlink(path, filepath.Join(shard, "aalink.blob")); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		var out bytes.Buffer
		if err = reconcileFiles(dir, &out); !errors.Is(err, errFileFindings) {
			t.Fatal(err)
		}
		var r fileReport
		if err = json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if r.Checked != 5 || r.Queued != 1 || len(r.Orphans) != 1 || r.Orphans[0] != "aaorphan" || len(r.Incomplete) != 1 || len(r.WrongSize) != 1 || len(r.Missing) != 1 || r.Missing[0] != "aalost" {
			t.Fatal(out.String())
		}
	}
}
