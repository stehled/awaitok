package main

import (
	"awaitok/internal/catalog"
	"awaitok/internal/proposal"
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"

	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mustOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func TestRuleSuite(t *testing.T) {
	config := "../../examples/config/accounts.json"
	args := []string{"--config", config, "../../examples/rules"}
	mustOK(t, testRules(args, io.Discard))
	dir := t.TempDir()
	args[2] = dir
	if testRules(args, io.Discard) == nil {
		t.Fatal("empty suite")
	}
	raw, err := os.ReadFile("../../examples/rules/manual.json")
	mustOK(t, err)
	d, err := catalog.Load(config)
	mustOK(t, err)
	for _, s := range []string{strings.Replace(string(raw), "manual", "approve", 1), strings.Replace(string(raw), `"Tea"`, "12", 1), strings.Replace(string(raw), "operator", "missing", 1)} {
		mustOK(t, os.WriteFile(filepath.Join(dir, "bad.json"), []byte(s), 0600))
		if testRules(args, io.Discard) == nil {
			t.Fatal("accepted invalid test")
		}
	}
	d.Actions[0].Rules = []catalog.Rule{{ID: "deny", Decision: "reject", Role: "operator"}}
	test := strings.NewReplacer("manual", "reject", `"rule_id": ""`, `"rule_id": "deny"`).Replace(string(raw))
	if _, ok := checkRule(d, []byte(test)); !ok {
		t.Fatal("did not match rule")
	}
}
func TestContractImport(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	mustOK(t, err)
	raw, err := os.ReadFile("../../examples/config/note.create.json")
	mustOK(t, err)
	var signature bytes.Buffer
	signingKey := filepath.Join(t.TempDir(), "sign.key")
	mustOK(t, os.WriteFile(signingKey, key, 0600))
	mustOK(t, contracts([]string{"sign", "--key", signingKey, "../../examples/config/note.create.json"}, &signature, contractClient()))
	entry1 := entry{"note.create", 1, "/.well-known/awaitok/v1/note.create.json", strings.TrimSpace(signature.String())}
	m := manifest{1, []entry{entry1}}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case manifestPath:
			_ = json.NewEncoder(w).Encode(m)
		case entry1.Href:
			_, _ = w.Write(raw)
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	client := contractClient()
	client.Transport = server.Client().Transport
	dir := t.TempDir()
	dest := filepath.Join(dir, "bundle")
	pk := filepath.Join(dir, "key.pub")
	mustOK(t, os.WriteFile(pk, pub, 0600))
	args := []string{"install", "--type", "note.create", "--version", "1", "--dir", dest, "--public-key", pk, server.URL}
	run := func(a ...string) error { return contracts(a, io.Discard, client) }
	mustOK(t, run(args...))
	if run(args...) == nil {
		t.Fatal("clobbered bundle")
	}
	mustOK(t, run("outdated", dest))
	server.Close()
	mustOK(t, run("verify", "--public-key", pk, dest))
	mustOK(t, os.WriteFile(filepath.Join(dest, "contract.json"), append(raw, ' '), 0600))
	if run("verify", dest) == nil {
		t.Fatal("tampered bytes")
	}
	for _, href := range []string{"/.well-known/awaitok/../a.json", "//example.org/a.json", "/.well-known/awaitok/%2e%2e/a.json"} {
		if _, err = fetchContract(client, server.URL, href); err != errImport {
			t.Fatal(href, err)
		}
	}
	lock := contractLock{"", entry1, fmt.Sprintf("%x", sha256.Sum256(raw))}
	lock.Entry.Signature = "invalid"
	if lock.verify(raw, pk) == nil {
		t.Fatal("invalid signature")
	}
}
func TestAuditCheckpoint(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AWAITOK_DATA_DIR", dir)
	path := filepath.Join(dir, "awaitok.db")
	store, err := proposal.Open(path)
	mustOK(t, err)
	mustOK(t, store.Close())
	db, err := sql.Open("sqlite", path)
	mustOK(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.Exec(`INSERT INTO actions(id,issuer,subject,type,status,current_revision,expires_at) VALUES('a','i','p','note.create','approved',1,1);
 INSERT INTO revisions VALUES('a',1,'{"payload":"secret"}','hash');
 INSERT INTO audit VALUES(1,'a',1,'proposed',1,'i','p'),(2,'a',1,'approved',2,'i','q');`)
	mustOK(t, err)
	sk, pk := dir+"/key", dir+"/pub"
	mustOK(t, generateKeys("ed25519", sk, pk))
	file := dir + "/audit.jsonl"
	common := []string{"--file", file, "--checkpoint", dir + "/anchor"}
	mustOK(t, auditCommand(append([]string{"export", "--key", sk}, common...)))
	verify := append([]string{"verify", "--public-key", pk}, common...)
	mustOK(t, auditCommand(append(verify, "--live")))
	_, err = db.Exec("UPDATE audit SET event='edited' WHERE id=2")
	mustOK(t, err)
	if auditCommand(append(verify, "--live")) == nil {
		t.Fatal("missed db edit")
	}
	mustOK(t, auditCommand(verify))
	raw, err := os.ReadFile(file)
	mustOK(t, err)
	if bytes.Contains(raw, []byte("secret")) {
		t.Fatal("payload exported")
	}
	for _, bad := range [][]byte{raw[:bytes.IndexByte(raw, '\n')+1], bytes.Replace(raw, []byte("approved"), []byte("edited"), 1), append(raw, ' ')} {
		mustOK(t, os.WriteFile(file, bad, 0600))
		if auditCommand(verify) == nil {
			t.Fatal("accepted altered log")
		}
	}
}
