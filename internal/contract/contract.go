// Package contract validates JSON and action contracts offline. It is shared by
// the server and the executor SDK, so it must not import either.
package contract

import (
	"awaitok/pkg/schema"
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type Contract struct {
	Version           int
	Type, Description string
	InputSchema       json.RawMessage
	OutputSchema      json.RawMessage `json:"outputSchema,omitempty"`
}

type offline struct{}

func (offline) Load(string) (any, error) {
	return nil, fmt.Errorf("external schema references disabled")
}

// Compile builds a validator without loading external references.
func Compile(raw []byte) (*jsonschema.Schema, error) {
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(offline{})
	c.DefaultDraft(jsonschema.Draft2020)
	c.AssertFormat()
	const id = "https://awaitok.invalid/schema"
	if err := c.AddResource(id, value); err != nil {
		return nil, err
	}
	return c.Compile(id)
}

// Decode checks operator input against an embedded offline schema.
func Decode(kind string, raw []byte, out any) error {
	if err := CheckJSON(raw); err != nil {
		return err
	}
	rawSchema, err := schema.Read(kind)
	if err != nil {
		return err
	}
	validator, err := Compile(rawSchema)
	if err != nil {
		return err
	}
	value, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if err := validator.Validate(value); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// Inspect validates an imported contract without loading a deployment.
func Inspect(raw []byte) (Contract, error) {
	var c Contract
	if err := Decode("contract", raw, &c); err != nil {
		return c, err
	}
	_, err := Compile(c.InputSchema)
	if err == nil && len(c.OutputSchema) > 0 {
		_, err = Compile(c.OutputSchema)
	}
	return c, err
}

// ValidateExample checks a standalone executor sample against a local contract.
func ValidateExample(raw, payload []byte) (string, error) {
	var c Contract
	if err := Decode("contract", raw, &c); err != nil {
		return "", err
	}
	schema, err := Compile(c.InputSchema)
	if err != nil {
		return "", err
	}
	return c.Type, Validate(schema, payload)
}

// Validate checks payload bytes against a compiled schema.
func Validate(schema *jsonschema.Schema, payload []byte) error {
	if err := CheckJSON(payload); err != nil {
		return err
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(payload))
	if err != nil {
		return err
	}
	return schema.Validate(v)
}
