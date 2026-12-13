package main

import (
	"awaitok/internal/catalog"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func evaluate(args []string) error {
	f := flag.NewFlagSet("evaluate", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	config := f.String("config", "deployment.json", "deployment file")
	kind := f.String("type", "", "action type")
	file := f.String("payload", "", "payload JSON file")
	role := f.String("role", "", "simulated role")
	var p catalog.Principal
	f.StringVar(&p.Issuer, "issuer", "", "simulated issuer")
	f.StringVar(&p.Subject, "subject", "", "simulated subject")
	if err := f.Parse(args); err != nil {
		return err
	}
	simulateRole := *role != "" && p.Issuer == "" && p.Subject == ""
	simulateIdentity := *role == "" && p.Issuer != "" && p.Subject != ""
	if f.NArg() != 0 || *kind == "" || *file == "" || (!simulateRole && !simulateIdentity) {
		return fmt.Errorf("provide --type, --payload and either --role or --issuer and --subject")
	}
	d, err := catalog.Load(*config)
	if err != nil {
		return err
	}
	roles := d.RolesFor(p)
	if *role != "" {
		if _, ok := d.Roles[*role]; !ok {
			return fmt.Errorf("unknown role")
		}
		roles = []string{*role}
	}
	for _, a := range d.Actions {
		if a.Type != *kind {
			continue
		}
		raw, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		if err := catalog.CheckJSON(raw); err != nil {
			return err
		}
		payload, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		if err := a.Validator.Validate(payload); err != nil {
			return err
		}
		result := a.Evaluate(p, roles, payload.(map[string]any))
		return json.NewEncoder(os.Stdout).Encode(struct {
			catalog.Evaluation
			Inputs any `json:"inputs"`
		}{result, map[string]any{"type": a.Type, "issuer": p.Issuer, "subject": p.Subject, "roles": roles, "payload": payload}})
	}
	return fmt.Errorf("unknown action type")
}
