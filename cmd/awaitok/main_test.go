package main_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLI(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "awaitok")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %s (%v)", out, err)
	}
	run := func(t *testing.T, dir string, success bool, want string, args ...string) {
		t.Helper()
		cmd := exec.Command(binary, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if (err == nil) != success || !strings.Contains(string(out), want) {
			t.Fatalf("%v: %s (%v), want success=%v containing %q", args, out, err, success, want)
		}
	}

	t.Run("version without deployment", func(t *testing.T) {
		run(t, t.TempDir(), true, "awaitok ", "version")
	})
	t.Run("export embedded schemas without a deployment", func(t *testing.T) {
		for _, name := range []string{"deployment", "contract", "notification"} {
			cmd := exec.Command(binary, "schema", name)
			cmd.Dir = t.TempDir()
			got, err := cmd.Output()
			check(t, err)
			want, err := os.ReadFile("../../pkg/schema/" + name + "-v1.json")
			check(t, err)
			if !json.Valid(got) || string(got) != string(want) {
				t.Fatalf("unexpected %s schema", name)
			}
		}
		run(t, t.TempDir(), false, "usage", "schema", "../keys")
	})
	t.Run("published contract matches init and whitepaper", func(t *testing.T) {
		dir := t.TempDir()
		run(t, dir, true, "", "init")
		example, err := os.ReadFile("../../examples/config/note.create.json")
		check(t, err)
		generated, err := os.ReadFile(filepath.Join(dir, "note.create.json"))
		check(t, err)
		paper, err := os.ReadFile("../../docs/whitepaper.md")
		check(t, err)
		if string(example) != string(generated) || !strings.Contains(string(paper), "```json\n"+string(example)+"```") {
			t.Fatal("contract differs between examples, init and whitepaper")
		}
		run(t, "../../examples/config", true, "propose_note_create", "validate", "accounts.json")
	})
	t.Run("init protects existing files", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "deployment.json")
		if err := os.WriteFile(path, []byte("mine"), 0600); err != nil {
			t.Fatal(err)
		}
		run(t, dir, false, "deployment.json", "init")
		if b, err := os.ReadFile(path); err != nil || string(b) != "mine" {
			t.Fatal("overwrote deployment")
		}
	})
	t.Run("local example validates offline", func(t *testing.T) {
		dir := t.TempDir()
		run(t, dir, true, "", "init", "example")
		run(t, dir, true, "propose_note_create", "validate", "example/deployment.json")
	})
	read := func(t *testing.T, path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	write := func(t *testing.T, path string, b []byte) {
		t.Helper()
		if err := os.WriteFile(path, b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("pin covers exact bytes", func(t *testing.T) {
		dir := t.TempDir()
		run(t, dir, true, "", "init")
		path := filepath.Join(dir, "note.create.json")
		write(t, path, append(read(t, path), ' '))
		run(t, dir, false, "sha256", "validate")
	})
	type object = map[string]any
	decode := func(t *testing.T, b []byte) object {
		t.Helper()
		var o object
		if err := json.Unmarshal(b, &o); err != nil {
			t.Fatal(err)
		}
		return o
	}
	encode := func(t *testing.T, o object) []byte {
		t.Helper()
		b, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	t.Run("two accounts at one endpoint and a shared account across types", func(t *testing.T) {
		dir := t.TempDir()
		run(t, dir, true, "", "init")
		path := filepath.Join(dir, "deployment.json")
		d := decode(t, read(t, path))
		connections, ok := d["connections"].(object)
		if !ok {
			t.Fatal("missing local note Connection")
		}
		shared := connections["local"].(object)
		shared["external_account_id"] = "team"
		shared["grants"].(object)["history"] = []string{"operator"}
		shared["grants"].(object)["retry"] = []string{"alice"}
		d["roles"].(object)["alice"] = []object{{"issuer": "https://your-team.cloudflareaccess.com", "subject": "alice"}}
		connections["private"] = object{
			"label": "Personal", "destination": shared["destination"], "external_account_id": "alice",
			"auth":   object{"mode": "bearer", "secret_file": "/run/secrets/personal"},
			"grants": object{"use": []string{"alice"}, "approve": []string{"operator"}},
		}
		first := d["actions"].([]any)[0].(object)
		other := decode(t, encode(t, first))
		first["connections"] = []string{"private", "local"}
		first["grants"].(object)["propose"] = []string{"alice", "operator"}
		c := decode(t, read(t, filepath.Join(dir, "note.create.json")))
		c["type"] = "note.update"
		raw := encode(t, c)
		write(t, filepath.Join(dir, "other.json"), raw)
		other["type"] = "note.update"
		other["contract"] = "other.json"
		other["sha256"] = fmt.Sprintf("%x", sha256.Sum256(raw))
		d["actions"] = []object{first, other}
		write(t, path, encode(t, d))
		run(t, dir, true, "propose_note_update", "validate")
	})
	t.Run("field order", func(t *testing.T) {
		dir := t.TempDir()
		run(t, dir, true, "", "init")
		path := filepath.Join(dir, "deployment.json")
		d, c := decode(t, read(t, path)), decode(t, read(t, filepath.Join(dir, "note.create.json")))
		text := object{"type": "string"}
		c["inputSchema"].(object)["properties"].(object)["rows"] = object{"type": "array", "items": object{"type": "array", "items": object{"type": "object", "properties": object{"name": text}, "additionalProperties": false}}}
		raw := encode(t, c)
		write(t, filepath.Join(dir, "note.create.json"), raw)
		a := d["actions"].([]any)[0].(object)
		a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(raw))
		a["field_order"] = []string{"/title", "/content", "/rows/*/*/name"}
		write(t, path, encode(t, d))
		run(t, dir, true, "", "validate")
	})
	t.Run("Connection validation", func(t *testing.T) {
		dir := t.TempDir()
		run(t, dir, true, "", "init")
		path := filepath.Join(dir, "deployment.json")
		raw := read(t, path)
		legacy := decode(t, raw)
		action := legacy["actions"].([]any)[0].(object)
		action["destination"] = legacy["connections"].(object)["local"].(object)["destination"]
		delete(action, "connections")
		delete(legacy, "connections")
		write(t, path, encode(t, legacy))
		run(t, dir, false, "connections", "validate")
		validate := func(success bool, change func(object, object)) {
			d := decode(t, raw)
			change(d["actions"].([]any)[0].(object), d["connections"].(object)["local"].(object))
			write(t, path, encode(t, d))
			run(t, dir, success, "", "validate")
		}
		validate(false, func(a, c object) { a["connections"] = []string{"missing"} })
		validate(false, func(a, c object) { a["destination"] = c["destination"] })
		validate(false, func(a, c object) { c["grants"].(object)["use"] = []string{"unknown"} })
		validate(false, func(a, c object) { c["destination"] = "https://user@example.invalid/path" })
		validate(false, func(a, c object) { c["auth"] = object{"mode": "none"} })
		validate(false, func(a, c object) { c["auth"] = object{"mode": "bearer", "token": "inline"} })
		for _, header := range []string{"X-API-Key", "Host", "sIgNaTuRe-InPuT", "Idempotency-Key", "Content-Digest", "Authorization", "Proxy-Authorization", "X-Forwarded-Host", "Transfer-Encoding", "key\r\nInjected"} {
			t.Run(header, func(t *testing.T) {
				validate(header == "X-API-Key", func(a, c object) {
					c["auth"] = object{"mode": "api_key", "secret_file": "/run/secrets/api", "header": header}
				})
			})
		}
	})
	for _, tc := range []struct {
		name, want string
		change     func(object, object, object)
	}{
		{"shared access audience", "audience", func(d, a, c object) {
			access := d["access"].(object)
			access["mcp"].(object)["audience"] = access["ui"].(object)["audience"]
		}},
		{"public listener", "listen", func(d, a, c object) { d["access"].(object)["ui"].(object)["listen"] = "0.0.0.0:8000" }},
		{"shared host", "host", func(d, a, c object) {
			access := d["access"].(object)
			access["mcp"].(object)["host"] = access["ui"].(object)["host"]
		}},
		{"unbound role", "role", func(d, a, c object) { a["grants"].(object)["approve"] = []string{"unknown"} }},
		{"unknown edit path", "edit", func(d, a, c object) { a["edit_paths"] = []string{"/missing"} }},
		{"unknown field order path", "field order", func(d, a, c object) { a["field_order"] = []string{"/title", "/missing"} }},
		{"field order wildcard outside an array", "field order", func(d, a, c object) { a["field_order"] = []string{"/title/*"} }},
		{"deployment version", "version", func(d, a, c object) { d["version"] = 2 }},
		{"contract version", "version", func(d, a, c object) { c["version"] = 0 }},
		{"wrong action", "type", func(d, a, c object) { c["type"] = "note.update" }},
		{"attempt budget", "max_attempts", func(d, a, c object) { a["max_attempts"] = 0 }},
		{"remote reference", "$ref", func(d, a, c object) { c["inputSchema"].(object)["$ref"] = "https://example.invalid/x" }},
		{"unsupported format", "format", func(d, a, c object) {
			c["inputSchema"].(object)["properties"].(object)["title"] = object{"type": "string", "format": "unrecognized"}
		}},
		{"open object", "additionalProperties", func(d, a, c object) { delete(c["inputSchema"].(object), "additionalProperties") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			run(t, dir, true, "", "init")
			path := filepath.Join(dir, "deployment.json")
			d := decode(t, read(t, path))
			a := d["actions"].([]any)[0].(object)
			file := filepath.Join(dir, "note.create.json")
			c := decode(t, read(t, file))
			tc.change(d, a, c)
			raw := encode(t, c)
			write(t, file, raw)
			a["sha256"] = fmt.Sprintf("%x", sha256.Sum256(raw))
			write(t, path, encode(t, d))
			run(t, dir, false, tc.want, "validate")
		})
	}
	t.Run("duplicate members including escaped spellings", func(t *testing.T) {
		dir := t.TempDir()
		run(t, dir, true, "", "init")
		path := filepath.Join(dir, "deployment.json")
		b := read(t, path)
		write(t, path, append([]byte(`{"versi\u006fn":1,`), b[1:]...))
		run(t, dir, false, "duplicate", "validate")
	})
	t.Run("two types share a tool name", func(t *testing.T) {
		dir := t.TempDir()
		run(t, dir, true, "", "init")
		path := filepath.Join(dir, "deployment.json")
		d := decode(t, read(t, path))
		first := d["actions"].([]any)[0].(object)
		other := decode(t, encode(t, first))
		c := decode(t, read(t, filepath.Join(dir, "note.create.json")))
		c["type"] = "note_create"
		raw := encode(t, c)
		write(t, filepath.Join(dir, "other.json"), raw)
		other["type"] = "note_create"
		other["contract"] = "other.json"
		other["sha256"] = fmt.Sprintf("%x", sha256.Sum256(raw))
		d["actions"] = []object{first, other}
		write(t, path, encode(t, d))
		run(t, dir, false, "collision", "validate")
	})
}
