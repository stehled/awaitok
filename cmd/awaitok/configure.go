package main

import (
	"awaitok/internal/catalog"
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

// Build an offline, manual-only deployment. Publish only after validating
// the complete directory, including every contract pin.
func configure(destination string, input io.Reader, out io.Writer) error {
	if _, err := os.Lstat(destination); !os.IsNotExist(err) {
		return fmt.Errorf("destination unavailable")
	}
	dir, err := os.MkdirTemp(filepath.Dir(destination), ".awaitok-config-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	in := bufio.NewScanner(input)
	ask := func(label string) (string, error) {
		_, _ = fmt.Fprint(out, label, " > ")
		if !in.Scan() {
			return "", io.ErrUnexpectedEOF
		}
		return strings.TrimSpace(in.Text()), nil
	}
	if err := catalog.Init(dir); err != nil {
		return err
	}
	path := filepath.Join(dir, "deployment.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err = json.Unmarshal(data, &doc); err != nil {
		return err
	}
	if err = os.Remove(filepath.Join(dir, "note.create.json")); err != nil {
		return err
	}
	if err = os.Mkdir(filepath.Join(dir, "actions.d"), 0700); err != nil {
		return err
	}
	fields := []string{"Issuer URL", "Operator subject", "MCP host", "MCP audience", "Review host", "Review audience", "Signing key path in container", "Account label", "Executor URL"}
	values := make([]string, len(fields))
	for i, label := range fields {
		values[i], err = ask(label)
		if err != nil || values[i] == "" {
			return errUsage
		}
	}
	access := doc["access"].(map[string]any)
	access["issuer"] = values[0]
	doc["roles"] = map[string]any{"operator": []any{map[string]string{"issuer": values[0], "subject": values[1]}}}
	for i, name := range []string{"mcp", "ui"} {
		a := access[name].(map[string]any)
		a["host"], a["audience"] = values[2+2*i], values[3+2*i]
	}
	doc["signing_key_file"] = values[6]
	connection := doc["connections"].(map[string]any)["local"].(map[string]any)
	connection["label"], connection["destination"] = values[7], values[8]
	template := doc["actions"].([]any)[0].(map[string]any)
	var actions []map[string]any
	for {
		file, err := ask("Contract path (empty to finish)")
		if err != nil {
			return err
		}
		if file == "" {
			break
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		contract, err := catalog.InspectContract(raw)
		if err != nil {
			return err
		}
		name := fmt.Sprintf("actions.d/contract-%d.json", len(actions)+1)
		if err = os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			return err
		}
		action := maps.Clone(template)
		action["type"], action["contract"], action["sha256"], action["edit_paths"] = contract.Type, name, fmt.Sprintf("%x", sha256.Sum256(raw)), []string{}
		actions = append(actions, action)
		_, _ = fmt.Fprintf(out, "Pinned %s v%d\n", contract.Type, contract.Version)
	}
	if len(actions) == 0 {
		return errUsage
	}
	doc["actions"] = actions
	data, err = json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	if err = os.WriteFile(path, append(data, '\n'), 0600); err != nil {
		return err
	}
	if _, err = catalog.Load(path); err != nil {
		return err
	}
	if _, err = os.Lstat(destination); !os.IsNotExist(err) {
		return fmt.Errorf("destination unavailable")
	}
	if err = os.Rename(dir, destination); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(out, "Validated deployment.json. Configure identity verification keys and mount the signing key before serving.")
	return nil
}
