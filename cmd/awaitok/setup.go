package main

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"bufio"
	"bytes"
	"crypto/mldsa"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type installOptions struct{ provider, issuer, mcp, ui string }

func setup(args []string) error {
	f := flag.NewFlagSet("setup", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	auto := f.Bool("non-interactive", false, "")
	dir := f.String("dir", ".", "")
	if f.Parse(args) != nil || f.NArg() != 0 {
		return errUsage
	}
	opts := installOptions{"cloudflare", "https://your-team.cloudflareaccess.com", "mcp.example.org", "ui.example.org"}
	if !*auto {
		in := bufio.NewScanner(os.Stdin)
		ask := func(label string, value *string) error {
			fmt.Printf("%s [%s]: ", label, *value)
			if !in.Scan() {
				return io.ErrUnexpectedEOF
			}
			if v := strings.TrimSpace(in.Text()); v != "" {
				*value = v
			}
			return nil
		}
		for _, item := range []struct {
			name  string
			value *string
		}{{"Installation directory", dir}, {"Identity provider (cloudflare/jwt)", &opts.provider}, {"Issuer URL", &opts.issuer}, {"MCP hostname", &opts.mcp}, {"Review hostname", &opts.ui}} {
			if err := ask(item.name, item.value); err != nil {
				return err
			}
		}
	}
	root, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if err = install(root, opts); err != nil {
		return err
	}
	fmt.Println("Validated config/deployment.json. Configure identity keys, roles and executor before use. Existing files were preserved.")
	return nil
}
func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}
func install(root string, o installOptions) error {
	for _, dir := range []string{"config/actions.d", "public", "data", "backups", "secrets"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			return err
		}
	}
	key := filepath.Join(root, "secrets/awaitok-ml-dsa-44")
	pub := filepath.Join(root, "public/awaitok-ml-dsa-44.pub")
	path := filepath.Join(root, "config/deployment.json")
	configured, err := exists(path)
	if err != nil {
		return err
	}
	private, err := exists(key)
	if err != nil {
		return err
	}
	public, err := exists(pub)
	if err != nil {
		return err
	}
	if private != public || configured && !private {
		fmt.Fprintln(os.Stderr, "Restore the original key pair from backup. For a missing public key use export-public with the existing private key.")
		return errors.New("incomplete signing keys")
	}
	if private {
		seed, err := os.ReadFile(key)
		if err != nil {
			return err
		}
		pk, err := os.ReadFile(pub)
		if err != nil {
			return err
		}
		sk, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), seed)
		if err != nil || !bytes.Equal(pk, sk.PublicKey().Bytes()) {
			fmt.Fprintln(os.Stderr, "Signing key mismatch. Restore the original matching pair.")
			return errors.New("key mismatch")
		}
	}
	if !configured {
		tmp, err := os.MkdirTemp(filepath.Dir(path), ".setup-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		if err = catalog.Init(tmp); err != nil {
			return err
		}
		file := filepath.Join(tmp, "deployment.json")
		data, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		var doc map[string]any
		if err = json.Unmarshal(data, &doc); err != nil {
			return err
		}
		access := doc["access"].(map[string]any)
		access["provider"], access["issuer"] = o.provider, o.issuer
		access["mcp"].(map[string]any)["host"] = o.mcp
		access["ui"].(map[string]any)["host"] = o.ui
		doc["roles"] = map[string]any{"operator": []any{map[string]string{"issuer": o.issuer, "subject": "demo"}}}
		doc["signing_key_file"] = key
		doc["actions"].([]any)[0].(map[string]any)["contract"] = "actions.d/note.create.json"
		data, err = json.MarshalIndent(doc, "", "  ")
		if err != nil {
			return err
		}
		if err = os.WriteFile(file, append(data, '\n'), 0600); err != nil {
			return err
		}
		if err = os.Mkdir(filepath.Join(tmp, "actions.d"), 0700); err != nil {
			return err
		}
		note := filepath.Join(tmp, "actions.d/note.create.json")
		if err = os.Rename(filepath.Join(tmp, "note.create.json"), note); err != nil {
			return err
		}
		if _, err = catalog.Load(file); err != nil {
			return err
		}
		if !private {
			if err = generateKeys(webhook.MLDSA44, key, pub); err != nil {
				return err
			}
		}
		if err = os.Link(note, filepath.Join(root, "config/actions.d/note.create.json")); err != nil {
			return err
		}
		if err = os.Link(file, path); err != nil {
			return err
		}
	}
	d, err := catalog.Load(path)
	if err != nil {
		return err
	}
	_, err = d.LoadSigners()
	return err
}
func doctor(args []string) error {
	f := flag.NewFlagSet("doctor", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	machine := f.Bool("json", false, "")
	if f.Parse(args) != nil || f.NArg() > 1 {
		return errUsage
	}
	path := "deployment.json"
	if f.NArg() == 1 {
		path = f.Arg(0)
	}
	checks := map[string]string{}
	report := func(name, state string) {
		checks[name] = state
		if !*machine {
			fmt.Printf("[%s] %s\n", state, name)
		}
	}
	defer func() {
		if *machine {
			json.NewEncoder(os.Stdout).Encode(checks)
		}
	}()
	d, err := catalog.Load(path)
	if err != nil {
		report("Deployment and pinned contracts", "FAIL")
		return err
	}
	report("Deployment and pinned contracts", "OK")
	report("MCP route /mcp (configuration only)", "OK")
	if len(d.Access.Keys) == 0 {
		report("No identity verification keys configured", "WARN")
	}
	remote := false
	for _, c := range d.Connections {
		if strings.HasPrefix(c.Destination, "https://") {
			remote = true
		}
	}
	if !remote {
		report("No HTTPS executor configured", "WARN")
	}
	if _, err = d.LoadSigners(); err != nil {
		report("Signing keys", "FAIL")
		return err
	}
	report("Signing keys", "OK")
	dir := dataDir(path)
	file, err := os.CreateTemp(dir, ".doctor-")
	if err == nil {
		err = errors.Join(file.Close(), os.Remove(file.Name()))
	}
	if err == nil {
		db := filepath.Join(dir, "awaitok.db")
		var present bool
		present, err = exists(db)
		if err == nil && present {
			var h *os.File
			h, err = os.OpenFile(db, os.O_RDWR, 0)
			if err == nil {
				err = h.Close()
			}
		}
	}
	if err != nil {
		report("Database permissions", "FAIL")
		return err
	}
	report("Database permissions", "OK")
	return nil
}
func dataDir(path string) string {
	if dir := os.Getenv("AWAITOK_DATA_DIR"); dir != "" {
		return dir
	}
	return filepath.Dir(path)
}
