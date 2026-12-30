package catalog

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Transfers are directional and scoped to both execution accounts.
type Endpoint struct {
	Action     string `json:"action"`
	Connection string `json:"connection"`
	Path       string `json:"path"`
}
type Transfer struct {
	From Endpoint `json:"from"`
	To   Endpoint `json:"to"`
}

type FieldSpec struct {
	Type     string
	Bindable bool        `json:"x-awaitok-bindable"`
	File     *FilePolicy `json:"x-awaitok-file"`
	Items    *FieldSpec
	// MediaType marks operator markup. Only a preset can fill such a field.
	MediaType string `json:"x-awaitok-media-type"`
}

func (a *Action) loadOutputs(d *Deployment) error {
	var fields struct{ Properties map[string]FieldSpec }
	if err := json.Unmarshal(a.Definition.InputSchema, &fields); err != nil {
		return err
	}
	a.Inputs = fields.Properties
	if len(a.Definition.OutputSchema) == 0 {
		return nil
	}
	var err error
	a.OutputValidator, err = compile(a.Definition.OutputSchema)
	if err != nil {
		return err
	}
	fields.Properties = nil
	if err = json.Unmarshal(a.Definition.OutputSchema, &fields); err != nil {
		return err
	}
	a.Outputs = fields.Properties
	// Files must be direct properties. Do not let a nested file ID
	// masquerade as an ordinary scalar in a published result.
	var schema fileNode
	if err = json.Unmarshal(a.Definition.OutputSchema, &schema); err != nil {
		return err
	}
	var check func(*fileNode, bool) error
	check = func(node *fileNode, direct bool) error {
		if node == nil {
			return nil
		}
		if node.File != nil && !direct {
			return fmt.Errorf("file outputs must be top-level fields")
		}
		for _, child := range node.Properties {
			if err := check(child, node == &schema); err != nil {
				return err
			}
		}
		for _, child := range node.Defs {
			if err := check(child, false); err != nil {
				return err
			}
		}
		return check(node.Items, false)
	}
	if err := check(&schema, false); err != nil {
		return err
	}
	for name, f := range a.Outputs {
		if f.File == nil {
			continue
		}

		if !d.Files.Enabled || name == "" || strings.ContainsAny(name, "/~") || !slices.ContainsFunc(f.File.ContentTypes, func(t string) bool { return slices.Contains(d.Files.Types, t) }) {
			return fmt.Errorf("invalid output file field %q", name)
		}
	}

	return nil
}

// OutputRequired applies to top-level output paths in a validated contract.
func (a Action) OutputRequired(path string) bool {
	return a.OutputValidator != nil && slices.Contains(a.OutputValidator.Required, strings.TrimPrefix(path, "/"))
}

func (f FieldSpec) Scalar() bool {
	return f.File == nil && slices.Contains([]string{"string", "integer", "number", "boolean"}, f.Type)
}
func (f FieldSpec) FileList() bool { return f.Type == "array" && f.Items != nil && f.Items.File != nil }
func (d *Deployment) validateTransfers() error {
	actions := map[string]Action{}
	for _, a := range d.Actions {
		actions[a.Type] = a
	}
	source := func(e Endpoint) (FieldSpec, bool) {
		a := actions[e.Action]
		key := strings.TrimPrefix(e.Path, "/")
		f := a.Outputs[key]
		return f, a.OutputValidator != nil && key != "" && e.Path == "/"+key && !strings.ContainsAny(key, "/~") && slices.Contains(a.Connections, e.Connection) && d.Connections[e.Connection].ResultURL != "" && (f.Scalar() || f.File != nil)
	}
	for _, e := range d.PublishedOutputs {
		if f, ok := source(e); !ok || !f.Scalar() || !actions[e.Action].OutputRequired(e.Path) {
			return fmt.Errorf("invalid published output %v", e)
		}
	}
	for _, t := range d.WorkflowTransfers {
		src, ok := source(t.From)
		a := actions[t.To.Action]
		dest := a.Inputs[strings.TrimPrefix(t.To.Path, "/")]
		if !ok || !dest.Bindable || !slices.Contains(a.Connections, t.To.Connection) || !slices.Contains(d.WorkflowActions, t.From.Action) || !slices.Contains(d.WorkflowActions, t.To.Action) || d.Connections[t.To.Connection].ResultTimeout == 0 || d.Connections[t.From.Connection].ResultTimeout == 0 {
			return fmt.Errorf("unavailable workflow transfer %v", t)
		}
		if src.File != nil {
			if !dest.FileList() || !d.Connections[t.To.Connection].Files.Enabled ||
				!slices.ContainsFunc(src.File.ContentTypes, func(mime string) bool {
					return slices.Contains(dest.Items.File.ContentTypes, mime) && slices.Contains(d.Files.Types, mime)
				}) {
				return fmt.Errorf("file transfer requires file array and Files API")
			}
		} else {
			widensInteger := src.Type == "integer" && dest.Type == "number"
			if !dest.Scalar() || src.Type != dest.Type && !widensInteger {
				return fmt.Errorf("incompatible transfer %v", t)
			}
		}
		for _, rule := range a.Rules {
			if rule.Decision != "reject" {
				continue
			}
			for _, c := range rule.Conditions {
				if c.Path == t.To.Path || strings.HasPrefix(c.Path, t.To.Path+"/") {
					return fmt.Errorf("prohibition depends on dynamic field %s", t.To.Path)
				}
			}
		}
	}
	return nil
}
