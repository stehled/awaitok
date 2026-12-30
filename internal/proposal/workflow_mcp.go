package proposal

import (
	"awaitok/internal/catalog"
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

type schemaMap = map[string]any

func workflowSchema(name string) schemaMap {
	str := schemaMap{"type": "string", "minLength": 1}
	ref := schemaMap{"type": "object", "properties": schemaMap{"step": str, "path": str}, "required": []string{"step", "path"}, "additionalProperties": false}
	concat := schemaMap{"type": "object", "additionalProperties": false, "required": []string{"concat"}, "properties": schemaMap{
		"concat": schemaMap{"type": "array", "minItems": 1, "maxItems": 64, "items": schemaMap{"oneOf": []any{schemaMap{"type": "string"}, ref}}},
	}}
	fileList := schemaMap{"type": "array", "items": ref, "minItems": 1, "maxItems": 100}
	bindings := schemaMap{"type": "object", "minProperties": 1, "maxProperties": 32, "additionalProperties": schemaMap{"oneOf": []any{ref, concat, fileList}}}
	props := schemaMap{}
	required := []string{}
	switch name {
	case "propose_workflow", "validate_workflow":
		props["title"] = schemaMap{"type": "string", "minLength": 1, "maxLength": 160}
		props["steps"] = schemaMap{"type": "array", "minItems": 1, "maxItems": 32, "items": schemaMap{
			"type": "object", "additionalProperties": false, "required": []string{"id", "action", "connection", "payload"},
			"properties": schemaMap{"id": schemaMap{"type": "string", "pattern": "^[a-z][a-z0-9_]{0,47}$"}, "action": str, "connection": str,
				"checkpoint": schemaMap{"type": "string", "enum": []string{"none", "after_resolution", "always"}}, "bindings": bindings, "payload": schemaMap{"type": "object"}, "depends_on": schemaMap{"type": "array", "uniqueItems": true, "maxItems": 31, "items": str}},
		}}
		required = []string{"title", "steps"}
		if name == "propose_workflow" {
			props["request_id"] = str
		}
	case "get_workflow", "withdraw_workflow":
		props["workflow_id"] = str
		required = []string{"workflow_id"}
		if name == "withdraw_workflow" {
			props["revision"] = schemaMap{"type": "integer", "minimum": 1}
			required = append(required, "revision")
		}
	}
	return schemaMap{"type": "object", "additionalProperties": false, "properties": props, "required": required}
}

var workflowTools = []struct {
	name, description string
	validator         *jsonschema.Schema
}{
	{"list_action_types", "List available workflow actions, input and output schemas, minimum checkpoints and connections.", nil},
	{"validate_workflow", "Validate a workflow, including dependencies and permitted output references, without saving it.", nil},
	{"propose_workflow", "Submit a workflow for manual approval. Call list_action_types first. Only use permitted transfers from direct dependencies. Request checkpoint always for human review before dispatch or after_resolution for bound inputs. Deployment requirements still apply. Omit bound fields from payload. Each binding maps an input path to a reference, a concat of literals and references, or an array of file references.", nil},
	{"get_workflow", "Read status of your own workflow and its steps.", nil},
	{"withdraw_workflow", "Withdraw your pending workflow at the specified revision.", nil},
}

func init() {
	for i, t := range workflowTools {
		c := jsonschema.NewCompiler()
		const url = "https://awaitok.invalid/workflow"
		raw, _ := json.Marshal(workflowSchema(t.name))
		schema, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
		if err != nil {
			panic(err)
		}
		if err = c.AddResource(url, schema); err != nil {
			panic(err)
		}
		workflowTools[i].validator = c.MustCompile(url)
	}
}

func (s *Store) workflowTools(server *mcp.Server, d *catalog.Deployment, p catalog.Principal, authorized map[string]bool) {
	if len(d.WorkflowActions) == 0 {
		return
	}
	var available []schemaMap
	visible := map[[2]string]bool{}
	for _, a := range d.Actions {
		var ids []string
		for _, id := range a.Connections {
			if d.AllowsStep(p, a, id) {
				ids = append(ids, id)
				visible[[2]string{a.Type, id}] = true
			}
		}
		if len(ids) > 0 {
			available = append(available, schemaMap{"type": a.Type, "description": a.Definition.Description, "inputSchema": a.ProposalSchema, "checkpoint": a.Checkpoint(""), "outputSchema": a.Definition.OutputSchema, "connections": ids})
		}
	}
	if len(available) == 0 {
		return
	}
	transfers := []catalog.Transfer{}
	for _, tr := range d.WorkflowTransfers {
		if visible[[2]string{tr.From.Action, tr.From.Connection}] && visible[[2]string{tr.To.Action, tr.To.Connection}] {
			transfers = append(transfers, tr)
		}
	}
	for _, t := range workflowTools {
		authorized[t.name] = true
		server.AddTool(&mcp.Tool{Name: t.name, Description: t.description, InputSchema: workflowSchema(t.name)}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			raw := r.Params.Arguments
			if len(raw) == 0 {
				raw = json.RawMessage("{}")
			}
			data, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil {
				return failure("invalid arguments"), nil
			}
			if err = t.validator.Validate(data); err != nil {
				var fields []fieldError
				collectAt(err.(*jsonschema.ValidationError), &fields, "")
				return invalid(fields), nil
			}
			if t.name == "list_action_types" {
				return success(schemaMap{"actions": available, "transfers": transfers}), nil
			}
			if t.name == "get_workflow" || t.name == "withdraw_workflow" {
				var args struct {
					ID       string `json:"workflow_id"`
					Revision int64
				}
				if json.Unmarshal(raw, &args) != nil {
					return failure("invalid revision"), nil
				}
				return s.workflowRequest(ctx, d, p, args.ID, args.Revision, nil), nil
			}
			var plan catalog.Plan
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if dec.Decode(&plan) != nil {
				return failure("invalid workflow"), nil
			}
			if t.name == "validate_workflow" {
				if fields := validatePlan(d, p, plan); len(fields) > 0 {
					return invalid(fields), nil
				}
				return success(schemaMap{"valid": true}), nil
			}
			return s.workflowRequest(ctx, d, p, "", 0, &plan), nil
		})
	}
}

func validatePlan(d *catalog.Deployment, p catalog.Principal, plan catalog.Plan) []fieldError {
	if path, reason := plan.GraphError(); reason != "" {
		return []fieldError{{path, reason}}
	}
	actions := actionsByType(d)
	requests := outputRequests(plan, actions)
	var fields []fieldError
	for i, step := range plan.Steps {
		path := fmt.Sprintf("/steps/%d", i)
		a, ok := actions[step.Action]
		if !ok || !d.AllowsStep(p, a, step.Connection) {
			fields = append(fields, fieldError{path, "action or connection unavailable"})
			continue
		}
		if err := partialAction(a, step.Bindings).ProposalValidator.Validate(step.Payload); err != nil {
			collectAt(err.(*jsonschema.ValidationError), &fields, path+"/payload")
			continue
		}
		if refs, err := a.FileRefs(step.Payload); err != nil || len(refs) > 0 {
			fields = append(fields, fieldError{path + "/payload", "file inputs require output references"})
			continue
		}
		if a.Prohibition(p, d.RolesFor(p), a.Fill(step.Connection, step.Payload)) != "" {
			fields = append(fields, fieldError{path + "/payload", "prohibited or indeterminate"})
			continue
		}
		if _, err := stepDetail(d, p, a, step, requests[step.ID], 0); err != nil {
			fields = append(fields, fieldError{path + "/payload", err.Error()})
		}
	}
	if len(fields) == 0 {
		return validateBindings(d, plan)
	}
	return fields
}
