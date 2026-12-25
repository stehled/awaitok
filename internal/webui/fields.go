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

// Sort arranges object properties by the configured pointers. Unlisted
// properties follow in their existing order. Array items never move.
func (f *Field) Sort(order []string) {
	if len(order) == 0 {
		return
	}
	if f.Kind == "object" {
		ranks := make(map[string]int, len(f.Children))
		for _, child := range f.Children {
			ranks[child.Path] = position(order, child.Path)
		}
		slices.SortStableFunc(f.Children, func(a, b Field) int { return ranks[a.Path] - ranks[b.Path] })
	}
	for i := range f.Children {
		f.Children[i].Sort(order)
	}
}

// SortPaths applies the same order to a flat list of pointers.
func SortPaths(paths, order []string) []string {
	sorted := slices.Clone(paths)
	if len(order) == 0 {
		return sorted
	}
	ranks := make(map[string][]int, len(paths))
	for _, path := range paths {
		for i := 1; i <= len(path); i++ {
			if i == len(path) || path[i] == '/' {
				ranks[path] = append(ranks[path], position(order, path[:i]))
			}
		}
	}
	slices.SortStableFunc(sorted, func(a, b string) int { return slices.Compare(ranks[a], ranks[b]) })
	return sorted
}

func position(order []string, path string) int {
	i := slices.IndexFunc(order, func(pattern string) bool {
		want, got := strings.Split(pattern, "/"), strings.Split(path, "/")
		return slices.EqualFunc(want, got, func(w, g string) bool { return w == g || w == "*" })
	})
	if i < 0 {
		return len(order)
	}
	return i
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
