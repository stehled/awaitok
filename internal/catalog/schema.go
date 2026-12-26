package catalog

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

func compile(raw []byte) (*jsonschema.Schema, error) {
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

func decode(kind string, raw []byte, out any) error {
	if err := CheckJSON(raw); err != nil {
		return err
	}
	rawSchema, err := schema.Read(kind)
	if err != nil {
		return err
	}
	validator, err := compile(rawSchema)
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

// DecodeFixture checks operator input against an embedded offline schema.
func DecodeFixture(kind string, raw []byte, out any) error {
	return decode(kind, raw, out)
}

// InspectContract validates an imported contract without loading a deployment.
func InspectContract(raw []byte) (Contract, error) {
	var c Contract
	if err := decode("contract", raw, &c); err != nil {
		return c, err
	}
	_, err := compile(c.InputSchema)
	if err == nil && len(c.OutputSchema) > 0 {
		_, err = compile(c.OutputSchema)
	}
	return c, err
}

// ValidateExample checks a standalone executor sample against a local contract.
func ValidateExample(raw, payload []byte) (string, error) {
	var c Contract
	if err := decode("contract", raw, &c); err != nil {
		return "", err
	}
	schema, err := compile(c.InputSchema)
	if err != nil {
		return "", err
	}
	if err := CheckJSON(payload); err != nil {
		return "", err
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	return c.Type, schema.Validate(v)
}
