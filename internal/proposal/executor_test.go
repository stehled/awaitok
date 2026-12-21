package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"crypto/mldsa"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestExecutorKeyBinding(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join("../../examples/config", name))
		must(err)
		return data
	}
	var deployment map[string]any
	must(json.Unmarshal(read("files.json"), &deployment))
	deployment["connections"].(map[string]any)["local"].(map[string]any)["executor_auth"] = json.RawMessage(read("executor-auth.json"))
	data, err := json.Marshal(deployment)
	must(err)
	config := filepath.Join(dir, "deployment.json")
	must(os.WriteFile(config, data, 0600))
	must(os.WriteFile(filepath.Join(dir, "note.files.json"), read("note.files.json"), 0600))
	must(os.Mkdir(filepath.Join(dir, "keys"), 0700))
	pub := filepath.Join(dir, "keys", "executor.pub")
	if _, err := catalog.Load(config); err == nil {
		t.Fatal("missing public key")
	}
	must(os.WriteFile(pub, []byte("invalid"), 0600))
	if _, err := catalog.Load(config); err == nil {
		t.Fatal("malformed public key")
	}
	rotate := func() (catalog.Connection, webhook.Signer) {
		key, err := mldsa.GenerateKey(mldsa.MLDSA44())
		must(err)
		must(os.WriteFile(pub, key.PublicKey().Bytes(), 0600))
		d, err := catalog.Load(config)
		must(err)
		return d.Connections["local"], webhook.Signer{Profile: webhook.MLDSA44, MLDSAKeyID: "executor-1", MLDSAKey: key}
	}
	c, signer := rotate()
	changed, other := rotate()
	if c.ExecutorAuth.Fingerprint == "" || c.ExecutorAuth.Fingerprint == changed.ExecutorAuth.Fingerprint {
		t.Fatal("key replacement preserved pin")
	}
	db := filepath.Join(dir, "store.db")
	s, err := Open(db)
	must(err)
	token := "akd_" + strings.Repeat("a", 43)
	e := webhook.Envelope{ActionID: "action", Revision: 1, ConnectionID: "local"}
	_, err = s.db.Exec("INSERT INTO file_grants(token_hash,action_id,revision,connection,expires,executor_pin) VALUES(?,?,?,?,?,?)", digest([]byte(token)), e.ActionID, e.Revision, e.ConnectionID, time.Now().Unix()+300, c.ExecutorAuth.Fingerprint)
	must(err)
	request := func(key webhook.Signer) *http.Request {
		r, err := http.NewRequest(http.MethodHead, c.Files.Origin+"/v1/actions/action/revisions/1/files/file", nil)
		must(err)
		r.Header.Set("Authorization", "Bearer "+token)
		must(key.SignDownload(r, time.Now()))
		return r
	}
	if s.authorizeDownload(request(other), changed, e) {
		t.Fatal("rotated key inherited existing grant")
	}
	downgraded := c
	downgraded.ExecutorAuth = catalog.ExecutorAuth{Mode: "bearer"}
	if s.authorizeDownload(request(signer), downgraded, e) {
		t.Fatal("signature grant downgraded")
	}
	r := request(signer)
	accepted := make(chan bool, 2)
	for range 2 {
		go func() { accepted <- s.authorizeDownload(r, c, e) }()
	}
	if a, b := <-accepted, <-accepted; a == b {
		t.Fatal("expected exactly one accepted nonce", a, b)
	}
	must(s.Close())
	s, err = Open(db)
	must(err)
	defer func() { must(s.Close()) }()
	if s.authorizeDownload(r, c, e) {
		t.Fatal("nonce replay after restart")
	}
	if !s.authorizeDownload(request(signer), c, e) {
		t.Fatal("fresh proof rejected after restart")
	}
}
