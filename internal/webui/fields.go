package webui

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type Field struct {
	Label, Value, Hint, Path, Key, Kind string
	Changed                             bool
	Children                            []Field
}

func Describe(key string, schema *jsonschema.Schema, value any) Field {
	return describe(key, "", schema, value)
}

func describe(key, path string, schema *jsonschema.Schema, value any) Field {
	f := Field{Path: path, Key: key}
	for schema != nil {
		if f.Hint == "" {
			f.Hint = schema.Description
		}
		if f.Label == "" {
			f.Label = schema.Title
		}
		if schema.Ref == nil {
			break
		}
		schema = schema.Ref
	}
	if f.Label == "" {
		f.Label = key
	}
	if schema == nil {
		schema = &jsonschema.Schema{}
	}
	switch v := value.(type) {
	case map[string]any:
		f.Kind = "object"
		for _, name := range slices.Sorted(maps.Keys(v)) {
			f.Children = append(f.Children, describe(name, path+"/"+pointerEscape.Replace(name), schema.Properties[name], v[name]))
		}
	case []any:
		f.Kind = "array"
		for i, child := range v {
			f.Children = append(f.Children, describe("Item "+strconv.Itoa(i+1), path+"/"+strconv.Itoa(i), schema.Items2020, child))
		}
	case nil:
		f.Kind = "null"
	case bool:
		f.Kind = "boolean"
	case json.Number, float64, int:
		f.Kind = "number"
	case string:
		f.Kind = "string"
		f.Value = v
		return f
	}
	if len(f.Children) == 0 {
		data, _ := json.Marshal(value)
		f.Value = string(data)
	}
	return f
}

var pointerEscape = strings.NewReplacer("~", "~0", "/", "~1")

func (f *Field) MarkChanges(changes []Change) {
	paths := make(map[string]bool, len(changes))
	for _, change := range changes {
		paths[change.Path] = true
	}
	var visit func(*Field)
	visit = func(field *Field) {
		field.Changed = paths[field.Path]
		for i := range field.Children {
			visit(&field.Children[i])
		}
	}
	visit(f)
}

// NewEditor chooses presentation only. The stored value determines whether
// saveEdit expects plain text or a JSON scalar, even for optional properties.
func NewEditor(path string, schema *jsonschema.Schema, text string, plain bool) Editor {
	e := Editor{Path: path, Value: text, JSON: !plain}
	if schema != nil {
		e.Label, e.Hint = schema.Title, schema.Description
	}
	if schema == nil || schema.Types == nil || (!plain && (text == "" || text == "null")) {
		return e
	}
	types := schema.Types.ToStrings()
	if len(types) != 1 {
		return e
	}
	switch types[0] {
	case "boolean":
		e.Options = []string{"false", "true"}
	case "integer":
		e.InputMode = "numeric"
	case "number":
		e.InputMode = "decimal"
	case "string":
		if schema.Enum == nil || !plain {
			return e
		}
		var options []string
		for _, raw := range schema.Enum.Values {
			s, ok := raw.(string)
			if !ok || strings.ContainsAny(s, "\r\n\x00") || strings.TrimSpace(s) == "" {
				return e
			}
			options = append(options, s)
		}
		// Never let a browser silently select a different first option.
		if slices.Contains(options, text) {
			e.Options = options
		}
	}
	return e
}
