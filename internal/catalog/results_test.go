package catalog

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestResultAuthConfig(t *testing.T) {
	dir := t.TempDir()
	data, err := os.ReadFile("../../examples/config/accounts.json")
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err = json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	note, err := os.ReadFile("../../examples/config/note.create.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "note.create.json"), note, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "deployment.json")
	check := func(valid bool) *Deployment {
		t.Helper()
		raw, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		d, err := Load(path)
		if (err == nil) != valid {
			t.Fatalf("expected valid=%v, got %v", valid, err)
		}
		return d
	}
	config["result_listen"] = "127.0.0.1:8084"
	c := config["connections"].(map[string]any)["personal"].(map[string]any)
	c["result_url"] = "https://results.example.org/v1/results/personal"
	check(false)
	c["executor_auth"] = map[string]string{"mode": "bearer"}
	if check(true).Connections["personal"].ResultTokenTTL != 3600 {
		t.Fatal("missing default TTL")
	}
	c["result_token_ttl_seconds"] = 86401
	check(false)
	c["result_token_ttl_seconds"] = 900
	c["result_timeout_seconds"] = 900
	check(false)
	c["result_timeout_seconds"] = 300
	check(true)
	c["destination"] = "http://notes.example.org/unsafe"
	check(false)
	c["destination"] = "https://notes.example.org/hooks/notes"
	config["require_signed_results"] = true
	check(false)
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "executor.pub"), pub, 0600); err != nil {
		t.Fatal(err)
	}
	c["executor_auth"] = map[string]any{"mode": "signature", "profile": "ed25519", "ed25519": map[string]string{"key_id": "worker", "public_key_file": "executor.pub"}}
	check(false)
	delete(c, "result_token_ttl_seconds")
	check(true)
}
