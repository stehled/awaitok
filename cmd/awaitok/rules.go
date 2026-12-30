package main

import (
	"awaitok/internal/catalog"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"io"
	"os"
	"path/filepath"
)

var errRuleSuite = errors.New("rule suite failed or empty")

type ruleCase struct {
	Name, Action, Role string
	Connection         string
	Identity           *catalog.Principal
	Payload            json.RawMessage
	Expected           struct {
		Decision string
		Rule     *string `json:"rule_id"`
	}
}

func testRules(args []string, out io.Writer) error {
	f := flag.NewFlagSet("test-rules", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	path := f.String("config", "deployment.json", "deployment")
	if f.Parse(args) != nil || f.NArg() != 1 {
		return errUsage
	}
	dep, err := catalog.Load(*path)
	if err != nil {
		return err
	}
	files, err := os.ReadDir(f.Arg(0))
	if err != nil {
		return err
	}
	total, failed := 0, 0
	for _, file := range files {
		if !file.Type().IsRegular() || filepath.Ext(file.Name()) != ".json" {
			continue
		}
		total++
		raw, err := os.ReadFile(filepath.Join(f.Arg(0), file.Name()))
		if err != nil {
			return err
		}
		result, ok := checkRule(dep, raw)
		if !ok {
			failed++
		}
		if err = json.NewEncoder(out).Encode(map[string]any{"file": file.Name(), "pass": ok, "decision": result.Decision, "rule_id": result.RuleID}); err != nil {
			return err
		}
	}
	if total == 0 || failed != 0 {
		return errRuleSuite
	}
	return nil
}
func checkRule(dep *catalog.Deployment, raw []byte) (catalog.Evaluation, bool) {
	var t ruleCase
	var empty catalog.Evaluation
	if catalog.DecodeFixture("rule-test", raw, &t) != nil {
		return empty, false
	}
	var p catalog.Principal
	roles := []string{t.Role}
	if t.Identity != nil {
		p = *t.Identity
		if p.Issuer == "" || p.Subject == "" {
			return empty, false
		}
		roles = dep.RolesFor(p)
	} else if _, ok := dep.Roles[t.Role]; !ok {
		return empty, false
	}
	for _, a := range dep.Actions {
		if a.Type != t.Action {
			continue
		}
		v, err := jsonschema.UnmarshalJSON(bytes.NewReader(t.Payload))
		if err != nil {
			return empty, false
		}
		obj, err := simulatePresets(a, t.Connection, v)
		if err != nil {
			return empty, false
		}
		r := a.Evaluate(p, roles, obj)
		return r, r.Decision == t.Expected.Decision && (t.Expected.Rule == nil || *t.Expected.Rule == r.RuleID)
	}
	return empty, false
}
