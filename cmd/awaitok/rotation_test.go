package main

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSigningRotation(t *testing.T) {
	dir := t.TempDir()
	if err := catalog.Init(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "deployment.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err = json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	change := func(id string) {
		key := filepath.Join(t.TempDir(), "key")
		if err := generateKeys(webhook.MLDSA44, key, key+".pub"); err != nil {
			t.Fatal(err)
		}
		config["signing_key_id"], config["signing_key_file"] = id, key
		raw, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	change("first")
	d, err := catalog.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := d.LoadSigners()
	if err != nil {
		t.Fatal(err)
	}
	keys := newSigningKeys(initial)
	old := keys.get(webhook.MLDSA44)
	change("second")
	if !keys.reload(path) || keys.get(webhook.MLDSA44).MLDSAKeyID != "second" || old.MLDSAKeyID != "first" {
		t.Fatal("rotation failed")
	}
	change("first")
	if keys.reload(path) || keys.get(webhook.MLDSA44).MLDSAKeyID != "second" {
		t.Fatal("reused key ID")
	}
	if err = os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if keys.reload(path) || keys.get(webhook.MLDSA44).MLDSAKeyID != "second" {
		t.Fatal("lost working signer")
	}
}
