package catalog

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type Retention struct {
	Payload     int64 `json:"payload_days"`
	Audit       int64 `json:"audit_days"`
	Idempotency int64 `json:"idempotency_days"`
	Unresolved  int64 `json:"unresolved_delivery_days"`
}

const DefaultManagement = "127.0.0.1:8082"

type Management struct {
	Listen  string
	Metrics bool
}
type Deployment struct {
	PublishedOutputs     []Endpoint `json:"published_outputs,omitempty"`
	WorkflowTransfers    []Transfer `json:"workflow_transfers,omitempty"`
	WorkflowActions      []string   `json:"workflow_actions,omitempty"`
	RequireSignedResults bool       `json:"require_signed_results"`
	ResultListen         string     `json:"result_listen"`
	Files                FileSettings
	Management           Management
	Retention            Retention
	Notifications        map[string]Notification
	Access               Access
	Version              int
	SigningKeyID         string                       `json:"signing_key_id"`
	Ed25519KeyID         string                       `json:"ed25519_key_id"`
	Ed25519KeyFile       string                       `json:"ed25519_key_file"`
	SigningKeyFile       string                       `json:"signing_key_file"`
	Aliases              map[string]map[string]string `json:"aliases,omitempty"`
	Roles                map[string][]Principal
	Connections          map[string]Connection
	Actions              []Action
}

type Principal struct{ Issuer, Subject string }
type Approval struct {
	RequireConfirmation bool `json:"require_confirmation"`
}

type WorkflowPolicy struct {
	Checkpoint string `json:"checkpoint,omitempty"`
}

type Action struct {
	Workflow               WorkflowPolicy       `json:"workflow,omitzero"`
	OutputValidator        *jsonschema.Schema   `json:"-"`
	Inputs                 map[string]FieldSpec `json:"-"`
	Outputs                map[string]FieldSpec `json:"-"`
	FileSchema             *fileNode            `json:"-"`
	Retention              Retention            `json:"retention,omitzero"`
	Rules                  []Rule               `json:"rules,omitempty"`
	Approval               Approval             `json:"approval,omitzero"`
	Connections            []string
	Grants                 map[string][]string
	EditPaths              []string `json:"edit_paths"`
	FieldOrder             []string `json:"field_order,omitempty"`
	ApprovalTTLSeconds     int      `json:"approval_ttl_seconds"`
	MaxAttempts            int      `json:"max_attempts"`
	InitialBackoffSeconds  int      `json:"initial_backoff_seconds"`
	MaxBackoffSeconds      int      `json:"max_backoff_seconds"`
	TimeoutSeconds         int      `json:"timeout_seconds"`
	Type, Contract, SHA256 string
	Definition             Contract           `json:"-"`
	Validator              *jsonschema.Schema `json:"-"`
	// Proposers see and are checked against the contract without preset fields.
	ProposalSchema    json.RawMessage           `json:"-"`
	ProposalValidator *jsonschema.Schema        `json:"-"`
	Presets           map[string]map[string]any `json:"-"` // Values by Connection and path.
}

func (a Action) ToolName() string { return "propose_" + strings.ReplaceAll(a.Type, ".", "_") }
func Load(path string) (*Deployment, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	d := Deployment{Files: defaultFiles(), Access: Access{MCP: Channel{Requests: defaultRequests}, UI: Channel{Requests: defaultRequests}}, Management: Management{Listen: DefaultManagement}, Retention: Retention{Payload: 30, Audit: 365, Idempotency: 365, Unresolved: 90}}
	if err := DecodeFixture("deployment", b, &d); err != nil {
		return nil, err
	}
	if endpoint, err := netip.ParseAddrPort(d.Management.Listen); err != nil || endpoint.Port() != 0 && (d.Management.Listen == d.Access.MCP.Listen || d.Management.Listen == d.Access.UI.Listen) {
		return nil, fmt.Errorf("invalid management listen address")
	}
	if err := d.Access.validate(); err != nil {
		return nil, err
	}
	if err := d.validateFiles(); err != nil {
		return nil, err
	}
	if err := d.validateConnections(); err != nil {
		return nil, err
	}
	if err := d.validateSigning(); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := d.loadExecutorKeys(root); err != nil {
		return nil, err
	}
	tools := map[string]bool{}
	for i := range d.Actions {
		a := &d.Actions[i]
		if a.Retention.Payload == 0 {
			a.Retention.Payload = d.Retention.Payload
		}
		if a.Retention.Audit == 0 {
			a.Retention.Audit = d.Retention.Audit
		}
		if a.Retention.Idempotency == 0 {
			a.Retention.Idempotency = d.Retention.Idempotency
		}
		if a.Retention.Unresolved == 0 {
			a.Retention.Unresolved = d.Retention.Unresolved
		}
		if tools[a.ToolName()] {
			return nil, fmt.Errorf("tool name collision: %s", a.ToolName())
		}
		tools[a.ToolName()] = true
		for _, roles := range a.Grants {
			for _, role := range roles {
				if _, ok := d.Roles[role]; !ok {
					return nil, fmt.Errorf("%s: unknown role %q", a.Type, role)
				}
			}
		}
		raw, err := root.ReadFile(a.Contract)
		if err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(raw)) != a.SHA256 {
			return nil, fmt.Errorf("%s: sha256 mismatch", a.Contract)
		}
		if err := DecodeFixture("contract", raw, &a.Definition); err != nil {
			return nil, fmt.Errorf("%s: %w", a.Contract, err)
		}
		if a.Definition.Type != a.Type {
			return nil, fmt.Errorf("%s: contract type mismatch", a.Contract)
		}
		a.Validator, err = compile(a.Definition.InputSchema)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", a.Contract, err)
		}
		if err := a.loadOutputs(&d); err != nil {
			return nil, fmt.Errorf("%s: %w", a.Type, err)
		}
		if err := a.loadFiles(&d); err != nil {
			return nil, fmt.Errorf("%s: %w", a.Type, err)
		}
		if err := a.validateRules(d.Roles); err != nil {
			return nil, fmt.Errorf("%s: %w", a.Type, err)
		}
		for _, pointer := range a.EditPaths {
			if a.SchemaAt(pointer) == nil {
				return nil, fmt.Errorf("%s: invalid edit path %q", a.Type, pointer)
			}
		}
		if err := a.loadPresets(&d, root); err != nil {
			return nil, fmt.Errorf("%s: %w", a.Type, err)
		}
		for _, pointer := range a.FieldOrder {
			// "*" stands for every item of an array.
			tokens := strings.Split(pointer, "/")
			for i, token := range tokens {
				if token == "*" {
					tokens[i] = "0"
				}
			}
			if a.SchemaAt(strings.Join(tokens, "/")) == nil {
				return nil, fmt.Errorf("%s: invalid field order path %q", a.Type, pointer)
			}
		}
	}
	if err := d.validatePresetTargets(); err != nil {
		return nil, err
	}
	if err := d.validateNotifications(); err != nil {
		return nil, err
	}
	if err := d.validateTransfers(); err != nil {
		return nil, err
	}
	if err := d.validateWorkflowActions(); err != nil {
		return nil, err
	}
	return &d, nil
}

// SchemaAt resolves a configured field pointer against the pinned contract.
func (a Action) SchemaAt(pointer string) *jsonschema.Schema {
	if !strings.HasPrefix(pointer, "/") {
		return nil
	}
	schema := a.Validator
	unescape := strings.NewReplacer("~1", "/", "~0", "~")
	tokens := strings.Split(pointer[1:], "/")
	for {
		seen := map[*jsonschema.Schema]bool{}
		for schema.Ref != nil {
			if seen[schema] {
				return nil
			}
			seen[schema] = true
			schema = schema.Ref
		}
		if len(tokens) == 0 {
			return schema
		}
		token := tokens[0]
		tokens = tokens[1:]
		if schema.Items2020 != nil {
			index, err := strconv.Atoi(token)
			if err != nil || index < 0 || strconv.Itoa(index) != token {
				return nil
			}
			schema = schema.Items2020
		} else {
			schema = schema.Properties[unescape.Replace(token)]
		}
		if schema == nil {
			return nil
		}
	}
}
