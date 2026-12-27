package catalog

import (
	"awaitok/internal/contract"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type Contract = contract.Contract

// CheckJSON rejects duplicate names before a map or struct can hide them.
func CheckJSON(raw []byte) error { return contract.CheckJSON(raw) }

func compile(raw []byte) (*jsonschema.Schema, error) { return contract.Compile(raw) }

func decode(kind string, raw []byte, out any) error { return contract.Decode(kind, raw, out) }

// DecodeFixture checks operator input against an embedded offline schema.
func DecodeFixture(kind string, raw []byte, out any) error { return contract.Decode(kind, raw, out) }

// InspectContract validates an imported contract without loading a deployment.
func InspectContract(raw []byte) (Contract, error) { return contract.Inspect(raw) }

// ValidateExample checks a standalone executor sample against a local contract.
func ValidateExample(raw, payload []byte) (string, error) {
	return contract.ValidateExample(raw, payload)
}
