package proposal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

type fieldError struct {
	Pointer string `json:"pointer"`
	Reason  string `json:"reason"`
}

func invalid(fields []fieldError) *mcp.CallToolResult {
	result := failure(fields[0].Pointer + ": " + fields[0].Reason)
	result.StructuredContent = map[string]any{"errors": fields}
	return result
}

var escape = strings.NewReplacer("~", "~0", "/", "~1")

func parseArguments(raw json.RawMessage) (any, string, string, []fieldError) {
	if len(raw) == 0 {
		raw = json.RawMessage("{}")
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	args, ok := value.(map[string]any)
	if err != nil || !ok {
		return nil, "", "", []fieldError{{"", "expected object"}}
	}
	var fields []fieldError
	for key, val := range args {
		switch key {
		case "payload", "connection":
		case "request_id":
			if id, _ := val.(string); id == "" {
				fields = append(fields, fieldError{"/request_id", "expected nonempty string"})
			}
		default:
			fields = append(fields, fieldError{"/" + escape.Replace(key), "unknown field"})
		}
	}
	payload, ok := args["payload"]
	if !ok {
		fields = append(fields, fieldError{"/payload", "required"})
	}
	requestID, _ := args["request_id"].(string)
	connection, _ := args["connection"].(string)
	return payload, requestID, connection, fields
}

func collect(err *jsonschema.ValidationError, fields *[]fieldError) {
	collectAt(err, fields, "/payload")
}

// UI control names are relative to the payload. MCP paths include /payload.
func collectAt(err *jsonschema.ValidationError, fields *[]fieldError, prefix string) {
	if len(err.Causes) > 0 {
		for _, child := range err.Causes {
			collectAt(child, fields, prefix)
		}
		return
	}
	path := prefix
	for _, key := range err.InstanceLocation {
		path += "/" + escape.Replace(key)
	}
	switch k := err.ErrorKind.(type) {
	case *kind.Required:
		for _, name := range k.Missing {
			*fields = append(*fields, fieldError{path + "/" + escape.Replace(name), "required"})
		}
	case *kind.AdditionalProperties:
		for _, name := range k.Properties {
			*fields = append(*fields, fieldError{path + "/" + escape.Replace(name), "unknown field"})
		}
	default:
		reason := err.BasicOutput().Error.String()
		if prefix == "" {
			switch k := err.ErrorKind.(type) {
			case *kind.MinLength:
				reason = fmt.Sprintf("Enter at least %d characters.", k.Want)
				if k.Want == 1 {
					reason = "Enter a value."
				}
			case *kind.MaxLength:
				reason = fmt.Sprintf("Use at most %d characters.", k.Want)
			}
		}
		*fields = append(*fields, fieldError{path, reason})
	}
}
