package main_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/mldsa"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestSigningKeys(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "awaitok")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	private, public := filepath.Join(dir, "seed"), filepath.Join(dir, "public")
	generate := func() error { return exec.Command(binary, "keygen", private, public).Run() }
	if err := generate(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(private)
	if err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("missing or exposed private key")
	}
	seed, err := os.ReadFile(private)
	if err != nil {
		t.Fatal(err)
	}
	sk, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := os.ReadFile(public)
	if err != nil || !bytes.Equal(pk, sk.PublicKey().Bytes()) {
		t.Fatal("wrong public key")
	}
	if generate() == nil {
		t.Fatal("overwrote key")
	}
	exported, err := exec.Command(binary, "export-public", private).Output()
	if err != nil || !bytes.Equal(exported, pk) {
		t.Fatal("public key export failed")
	}
}

func TestEd25519KeyFiles(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "awaitok")
	check(t, exec.Command("go", "build", "-o", exe, ".").Run())
	private, public := filepath.Join(dir, "ed"), filepath.Join(dir, "ed.pub")
	check(t, exec.Command(exe, "keygen", "--alg", "ed25519", private, public).Run())
	raw, err := os.ReadFile(private)
	check(t, err)
	pub, err := os.ReadFile(public)
	check(t, err)
	got, err := exec.Command(exe, "export-public", "--alg", "ed25519", private).Output()
	check(t, err)
	if len(raw) != ed25519.PrivateKeySize || !bytes.Equal(pub, got) || !ed25519.Verify(pub, []byte("test"), ed25519.Sign(raw, []byte("test"))) {
		t.Fatal("wrong Ed25519 key files")
	}
	if exec.Command(exe, "export-public", private).Run() == nil {
		t.Fatal("accepted Ed25519 key as ML-DSA-44")
	}
}

func TestStartupRequiresSigningKeys(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "awaitok")
	check(t, exec.Command("go", "build", "-o", exe, ".").Run())
	check(t, exec.Command(exe, "init", dir).Run())
	file := filepath.Join(dir, "deployment.json")
	data, err := os.ReadFile(file)
	check(t, err)
	var d obj
	check(t, json.Unmarshal(data, &d))
	ml, ed := filepath.Join(dir, "ml"), filepath.Join(dir, "ed")
	check(t, exec.Command(exe, "keygen", ml, ml+".pub").Run())
	check(t, exec.Command(exe, "keygen", "--alg", "ed25519", ed, ed+".pub").Run())
	reject := func(want string) {
		t.Helper()
		data, err := json.Marshal(d)
		check(t, err)
		check(t, os.WriteFile(file, data, 0600))
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, exe, "serve", file).CombinedOutput()
		if err == nil || ctx.Err() != nil || !bytes.Contains(bytes.ToLower(output), []byte(want)) {
			t.Fatalf("expected rejection for %s before listening, got %s (%v)", want, output, err)
		}
	}
	d["signing_key_file"] = ml + "-missing"
	reject("ml-dsa-44")
	d["signing_key_file"] = ed
	reject("ml-dsa-44")
	d["signing_key_file"] = ml
	local := d["connections"].(obj)["local"].(obj)
	local["signature_profile"] = "unknown"
	reject("signature_profile")
	local["signature_profile"] = "hybrid"
	reject("ed25519")
	d["ed25519_key_file"] = ml
	reject("ed25519")
	d["ed25519_key_file"] = ed
	d["signing_key_id"], d["ed25519_key_id"] = "same", "same"
	reject("distinct")
}
