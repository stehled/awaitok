package catalog

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// MaxPresetBytes leaves room in the 1 MiB webhook for the proposed payload.
const MaxPresetBytes = 128 << 10

const htmlMediaType = "text/html"

// Preset is an operator's fixed value for one top-level input field, given
// as a JSON scalar or read once at startup from a file next to the deployment.
type Preset struct {
	File  string
	Value any
}

func (p *Preset) UnmarshalJSON(raw []byte) error {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if source, ok := value.(map[string]any); ok {
		p.File, _ = source["file"].(string)
		return nil
	}
	p.Value = value
	return nil
}

func (p Preset) load(root *os.Root) (any, error) {
	value := p.Value
	if p.File != "" {
		f, err := root.Open(p.File)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		raw, err := io.ReadAll(io.LimitReader(f, MaxPresetBytes+1))
		if err != nil {
			return nil, err
		}
		value = string(raw)
	}
	if text, ok := value.(string); ok {
		if len(text) > MaxPresetBytes {
			return nil, fmt.Errorf("exceeds %d bytes", MaxPresetBytes)
		}
		if !utf8.ValidString(text) {
			return nil, errors.New("invalid UTF-8")
		}
	}
	return value, nil
}

func (d *Deployment) validatePresetTargets() error {
	for id, c := range d.Connections {
		for kind := range c.Presets {
			if !slices.ContainsFunc(d.Actions, func(a Action) bool { return a.Type == kind && slices.Contains(a.Connections, id) }) {
				return fmt.Errorf("connection %s: presets for unavailable action %q", id, kind)
			}
		}
	}
	return nil
}

// loadPresets resolves the values and derives the schema proposers see. One
// tool serves every Connection, so a preset on any of them hides the field on all.
func (a *Action) loadPresets(d *Deployment, root *os.Root) error {
	a.ProposalSchema, a.ProposalValidator = a.Definition.InputSchema, a.Validator
	hidden, err := a.htmlFields()
	if err != nil {
		return err
	}
	markup := maps.Clone(hidden)
	filled := map[string]bool{}
	a.Presets = map[string]map[string]any{}
	for _, id := range a.Connections {
		for path, preset := range d.Connections[id].Presets[a.Type] {
			fail := func(err error) error { return fmt.Errorf("connection %s: preset %s: %w", id, path, err) }
			name := strings.TrimPrefix(path, "/")
			field, ok := a.Inputs[name]
			if !ok || path != "/"+name || strings.ContainsAny(name, "/~") || !field.Scalar() {
				return fail(errors.New("expected a top-level scalar field with a direct type"))
			}
			if field.Bindable {
				return fail(errors.New("field cannot be bindable"))
			}
			if slices.Contains(a.EditPaths, path) {
				return fail(errors.New("field cannot be editable"))
			}
			value, err := preset.load(root)
			if err != nil {
				return fail(err)
			}
			if err := a.SchemaAt(path).Validate(value); err != nil {
				return fail(errors.New("value does not match the contract"))
			}
			if markup[name] {
				if err := checkHTML(value.(string)); err != nil {
					return fail(err)
				}
			}
			if a.Presets[id] == nil {
				a.Presets[id] = map[string]any{}
			}
			a.Presets[id][path] = value
			hidden[name], filled[name] = true, true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(hidden)) {
		if !filled[name] {
			return fmt.Errorf("HTML field /%s needs a preset", name)
		}
		if !slices.Contains(a.Validator.Required, name) {
			continue
		}
		for _, id := range a.Connections {
			if _, ok := a.Presets[id]["/"+name]; !ok {
				return fmt.Errorf("connection %s: missing preset for required field /%s", id, name)
			}
		}
	}
	if len(hidden) == 0 {
		return nil
	}
	return a.hideFields(hidden)
}

// htmlFields lists inputs marked as HTML. They only ever hold operator
// markup, so they must be plain top-level fields that nothing else can fill.
func (a *Action) htmlFields() (map[string]bool, error) {
	fields := map[string]bool{}
	for name, f := range a.Inputs {
		if f.MediaType == "" {
			continue
		}
		if f.Bindable || slices.Contains(a.EditPaths, "/"+name) {
			return nil, fmt.Errorf("HTML field /%s cannot be bindable or editable", name)
		}
		fields[name] = true
	}
	for i, raw := range []json.RawMessage{a.Definition.InputSchema, a.Definition.OutputSchema} {
		if len(raw) == 0 {
			continue
		}
		var node fileNode
		if err := json.Unmarshal(raw, &node); err != nil {
			return nil, err
		}
		if i == 0 && node.markup() != len(fields) || i == 1 && node.markup() != 0 {
			return nil, errors.New("only top-level input fields can hold HTML")
		}
	}
	return fields, nil
}

func (n *fileNode) markup() int {
	if n == nil {
		return 0
	}
	count := n.Items.markup()
	if n.MediaType != "" {
		count++
	}
	for _, set := range []map[string]*fileNode{n.Defs, n.Properties} {
		for _, child := range set {
			count += child.markup()
		}
	}
	return count
}

// hideFields removes the fields and any definitions only they used, so the
// published schema reveals neither their names nor their descriptions.
func (a *Action) hideFields(hidden map[string]bool) error {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(a.Definition.InputSchema))
	if err != nil {
		return err
	}
	schema := value.(map[string]any)
	properties, _ := schema["properties"].(map[string]any)
	for name := range hidden {
		delete(properties, name)
	}
	if required, ok := schema["required"].([]any); ok {
		required = slices.DeleteFunc(required, func(name any) bool { text, _ := name.(string); return hidden[text] })
		schema["required"] = required
		if len(required) == 0 {
			delete(schema, "required")
		}
	}
	if definitions, ok := schema["$defs"].(map[string]any); ok {
		used := map[string]any{}
		var visit func(any)
		visit = func(node any) {
			switch node := node.(type) {
			case map[string]any:
				if ref, ok := node["$ref"].(string); ok {
					name, err := url.PathUnescape(strings.TrimPrefix(ref, "#/$defs/"))
					name = strings.NewReplacer("~1", "/", "~0", "~").Replace(name)
					if _, seen := used[name]; err == nil && !seen && definitions[name] != nil {
						used[name] = definitions[name]
						visit(definitions[name])
					}
				}
				for _, child := range node {
					visit(child)
				}
			case []any:
				for _, child := range node {
					visit(child)
				}
			}
		}
		delete(schema, "$defs")
		visit(schema)
		if len(used) > 0 {
			schema["$defs"] = used
		}
	}
	if a.ProposalSchema, err = json.Marshal(schema); err != nil {
		return err
	}
	a.ProposalValidator, err = compile(a.ProposalSchema)
	return err
}

// Fill adds the Connection's presets to a copy of an already validated
// proposal. The original stays intact for request fingerprints.
func (a Action) Fill(connection string, payload map[string]any) map[string]any {
	presets := a.Presets[connection]
	if len(presets) == 0 {
		return payload
	}
	filled := maps.Clone(payload)
	if filled == nil {
		filled = map[string]any{}
	}
	for path, value := range presets {
		filled[path[1:]] = value
	}
	return filled
}

// PresetFields returns the paths AwaitOK fills for a Connection.
func (a Action) PresetFields(connection string) []string {
	return slices.Sorted(maps.Keys(a.Presets[connection]))
}

// HTML reports whether a top-level path is declared to hold markup.
func (a Action) HTML(path string) bool {
	return a.Inputs[strings.TrimPrefix(path, "/")].MediaType == htmlMediaType
}
