package main

import (
	"awaitok/internal/catalog"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlayground(t *testing.T) {
	for mode, want := range map[string]string{"success": "effects=1", "hard_fail": "effects=0", "soft_fail": "attempt=2", "timeout": "duplicate=true", "files": "sha256=verified"} {
		var out bytes.Buffer
		if err := playground(mode, &out); err != nil || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "akr_") || strings.Contains(out.String(), "effects=2") {
			t.Fatal(mode, out.String(), err)
		}
	}
}
func TestConfigureContracts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "instance")
	input := strings.Join([]string{"https://your-team.cloudflareaccess.com", "demo", "mcp.example.org", "aud-one", "ui.example.org", "aud-two", "/run/secrets/ml", "Notes", "https://notes.example.org/hook", "../../examples/config/note.create.json", "", ""}, "\n")
	if err := configure(dir, strings.NewReader(input), io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := configure(dir, strings.NewReader(input), io.Discard); err == nil {
		t.Fatal("overwritten")
	}
	d, err := catalog.Load(filepath.Join(dir, "deployment.json"))
	if err != nil || len(d.Actions) != 1 || len(d.Actions[0].Rules) != 0 || len(d.Actions[0].EditPaths) != 0 {
		t.Fatal(err)
	}
	if err = configure(dir+"-bad", strings.NewReader(strings.Replace(input, "note.create", "missing", 1)), io.Discard); err == nil {
		t.Fatal("accepted missing contract")
	}
	if _, err = os.Stat(dir + "-bad"); !os.IsNotExist(err) {
		t.Fatal("partial installation")
	}
}
