package webui

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type Field struct {
	Label, Value string
	Children     []Field
}

func Describe(key string, schema *jsonschema.Schema, value any) Field {
	f := Field{}
	for schema != nil {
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
		for _, name := range slices.Sorted(maps.Keys(v)) {
			f.Children = append(f.Children, Describe(name, schema.Properties[name], v[name]))
		}
	case []any:
		for i, child := range v {
			f.Children = append(f.Children, Describe(strconv.Itoa(i+1), schema.Items2020, child))
		}
	case string:
		f.Value = v
		return f
	}
	if len(f.Children) == 0 {
		data, _ := json.Marshal(value)
		f.Value = string(data)
	}
	return f
}
