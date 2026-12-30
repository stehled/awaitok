package proposal

import (
	"awaitok/internal/catalog"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

var errResolution = errors.New("output unavailable or incompatible with approved input")

// Leave a bound property absent until all dependencies have succeeded.
// Editing must never allow a reviewer to supply the missing field as well.
func partialAction(a catalog.Action, bindings map[string]any) catalog.Action {
	if len(bindings) == 0 {
		return a
	}
	optional := func(schema jsonschema.Schema) *jsonschema.Schema {
		schema.Required = slices.DeleteFunc(slices.Clone(schema.Required), func(name string) bool { _, ok := bindings["/"+name]; return ok })
		return &schema
	}
	a.Validator, a.ProposalValidator = optional(*a.Validator), optional(*a.ProposalValidator)
	a.EditPaths = slices.DeleteFunc(slices.Clone(a.EditPaths), func(path string) bool {
		for dest := range bindings {
			if path == dest || strings.HasPrefix(path, dest+"/") {
				return true
			}
		}
		return false
	})
	return a
}

type sourceRef struct{ Step, Path string }

func reference(value any) (sourceRef, bool) {
	m, ok := value.(map[string]any)
	id, _ := m["step"].(string)
	path, _ := m["path"].(string)
	return sourceRef{id, path}, ok && len(m) == 2 && id != "" && path != ""
}

type bindingKind uint8

const (
	scalarBinding bindingKind = iota
	textBinding
	fileBinding
)

type bindingTerm struct {
	ref     sourceRef
	literal string
}
type expression struct {
	kind  bindingKind
	terms []bindingTerm
}

// Validation, review and resolution share the same ordered terms. A reference
// always has a nonempty Step, even when a neighboring literal is empty.
func parseBinding(raw any) (expression, error) {
	if ref, ok := reference(raw); ok {
		return expression{scalarBinding, []bindingTerm{{ref: ref}}}, nil
	}
	kind := fileBinding
	parts, ok := raw.([]any)
	if !ok {
		obj, _ := raw.(map[string]any)
		parts, _ = obj["concat"].([]any)
		if len(obj) != 1 || len(parts) > 64 {
			return expression{}, errResolution
		}
		kind = textBinding
	}
	if len(parts) == 0 || len(parts) > 100 {
		return expression{}, errResolution
	}
	expr := expression{kind: kind}
	dynamic := false
	for _, part := range parts {
		if text, ok := part.(string); ok && kind == textBinding {
			expr.terms = append(expr.terms, bindingTerm{literal: text})
			continue
		}
		ref, ok := reference(part)
		if !ok {
			return expression{}, errResolution
		}
		dynamic = true
		expr.terms = append(expr.terms, bindingTerm{ref: ref})
	}
	if !dynamic {
		return expression{}, errResolution
	}
	return expr, nil
}

// Resolve a single level only. Output text is never interpreted as a template.
func (expr expression) evaluate(read func(sourceRef) (any, error)) (any, error) {
	var text strings.Builder
	var ids []any
	for _, term := range expr.terms {
		if term.ref.Step == "" {
			text.WriteString(term.literal)
			continue
		}
		value, err := read(term.ref)
		if err != nil {
			return nil, err
		}
		switch expr.kind {
		case scalarBinding:
			return value, nil
		case fileBinding:
			ids = append(ids, value)
		case textBinding:
			str, ok := value.(string)
			if !ok {
				return nil, errResolution
			}
			text.WriteString(str)
		}
	}
	if expr.kind == fileBinding {
		return ids, nil
	}
	return text.String(), nil
}

func validateBindings(d *catalog.Deployment, plan catalog.Plan) []fieldError {
	sources := map[string]catalog.Step{}
	for _, s := range plan.Steps {
		sources[s.ID] = s
	}
	actions := actionsByType(d)
	for i, s := range plan.Steps {
		used := map[sourceRef]bool{}
		for path, expr := range s.Bindings {
			problem := []fieldError{{fmt.Sprintf("/steps/%d/bindings/%s", i, escape.Replace(path)), "expected an allowed reference to a direct dependency and an absent destination"}}
			if _, exists := s.Payload[strings.TrimPrefix(path, "/")]; exists {
				return problem
			}
			parsed, err := parseBinding(expr)
			if err != nil {
				return problem
			}
			if parsed.kind == fileBinding {
				limits := d.Connections[s.Connection].Files
				schema := actions[s.Action].SchemaAt(path)
				if schema == nil || !limits.Enabled || len(parsed.terms) > limits.Count || schema.MaxItems != nil && len(parsed.terms) > *schema.MaxItems {
					return problem
				}
			}
			dest := catalog.Endpoint{Action: s.Action, Connection: s.Connection, Path: path}
			for _, term := range parsed.terms {
				ref := term.ref
				if ref.Step == "" {
					continue
				}
				src := sources[ref.Step]
				from := catalog.Endpoint{Action: src.Action, Connection: src.Connection, Path: ref.Path}
				if !slices.Contains(s.Depends, ref.Step) || !slices.Contains(d.WorkflowTransfers, catalog.Transfer{From: from, To: dest}) {
					return problem
				}
				field := actions[src.Action].Outputs[strings.TrimPrefix(ref.Path, "/")]
				if (parsed.kind == fileBinding) != (field.File != nil) || parsed.kind == textBinding && field.Type != "string" {
					return problem
				}
				if field.File != nil {
					if used[ref] {
						return problem
					}
					used[ref] = true
				}
			}
		}
	}
	return nil
}

// Only approved references request optional outputs. Repeated references
// across consumers produce a single, deterministically ordered request.
func outputRequests(plan catalog.Plan, actions map[string]catalog.Action) map[string][]string {
	sources := map[string]catalog.Action{}
	for _, s := range plan.Steps {
		sources[s.ID] = actions[s.Action]
	}
	requests := map[string][]string{}
	for _, s := range plan.Steps {
		for _, raw := range s.Bindings {
			expr, err := parseBinding(raw)
			if err != nil {
				continue
			} // validateBindings reports invalid expressions.
			for _, term := range expr.terms {
				ref := term.ref
				source := sources[ref.Step]
				if ref.Step != "" && source.OutputValidator != nil && !source.OutputRequired(ref.Path) {
					requests[ref.Step] = append(requests[ref.Step], ref.Path)
				}
			}
		}
	}
	for id, paths := range requests {
		slices.Sort(paths)
		requests[id] = slices.Compact(paths)
	}
	return requests
}

// Editing a consumer can add or remove a request on a different step.
// Graph validation excludes self-references, so that producer is unchanged
// by saveStep and gets its own revision in the same transaction.
func (f workflow) updateRequests(ctx context.Context, tx *sql.Tx, p catalog.Principal, actions map[string]catalog.Action) error {
	requests := outputRequests(f.bindingPlan(), actions)
	for _, st := range f.Steps {
		e := st.View.Envelope
		if slices.Equal(e.RequestedOutputs, requests[st.Name]) {
			continue
		}
		e.RequestedOutputs = requests[st.Name]
		e.Revision++
		body, err := marshalEnvelope(e)
		if err != nil {
			return err
		}
		if err = storeEdit(ctx, tx, p, e.ActionID, e.Revision, body, reviewNow().UnixMilli()); err != nil {
			return err
		}
	}
	return nil
}

func (f workflow) bindingPlan() catalog.Plan {
	var plan catalog.Plan
	for _, st := range f.Steps {
		plan.Steps = append(plan.Steps, catalog.Step{ID: st.Name, Action: st.View.Type, Connection: st.View.Envelope.ConnectionID, Depends: st.Parents, Bindings: st.Bindings})
	}
	return plan
}

func (f workflow) resolve(ctx context.Context, tx *sql.Tx, d *catalog.Deployment, st workflowStep) (detail, error) {
	v := st.View
	a := actionsByType(d)[v.Type]
	raw, err := jsonschema.UnmarshalJSON(bytes.NewReader(v.Envelope.Payload))
	if err != nil {
		return v, err
	}
	payload := raw.(map[string]any)
	sources := map[string]workflowStep{}
	for _, parent := range f.Steps {
		sources[parent.Name] = parent
	}
	outputs := map[string]map[string]any{}
	total := 0
	files := map[string]string{}
	for dest, expr := range st.Bindings {
		parsed, err := parseBinding(expr)
		if err != nil {
			return v, err
		}
		value, err := parsed.evaluate(func(ref sourceRef) (any, error) {
			source := sources[ref.Step]
			if source.State != "executed" {
				return nil, errResolution
			}
			if outputs[ref.Step] == nil {
				var data []byte
				err := tx.QueryRowContext(ctx, "SELECT data FROM execution_outputs WHERE action_id=?", source.View.ID).Scan(&data)
				if err == sql.ErrNoRows {
					return nil, errResolution
				}
				if err != nil {
					return nil, err
				}
				fields, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
				if err != nil {
					return nil, err
				}
				outputs[ref.Step] = fields.(map[string]any)
			}
			value, ok := outputs[ref.Step][ref.Path[1:]]
			if !ok {
				return nil, errResolution
			}
			if parsed.kind == fileBinding {
				files[value.(string)] = source.View.ID
			}
			if text, ok := value.(string); ok {
				total += len(text)
				if total > 1<<20 {
					return nil, errResolution
				}
			}
			return value, nil
		})
		if err != nil {
			return v, err
		}
		payload[dest[1:]] = value
	}
	if a.Validator.Validate(payload) != nil || a.Prohibition(f.Owner, d.RolesFor(f.Owner), payload) != "" {
		return v, errResolution
	}
	v.Envelope.Payload, err = json.Marshal(payload)
	if err != nil {
		return v, err
	}
	if len(files) > 0 {
		v.Envelope.Files, err = transferFiles(ctx, tx, v, a, d.Connections[v.Envelope.ConnectionID].Files, payload, files)
		if err != nil {
			return v, err
		}
	}
	v.Revision++
	v.Envelope.Revision = v.Revision
	v.Bytes, err = marshalEnvelope(v.Envelope)
	if err != nil {
		return v, errResolution
	}
	if _, err = tx.Exec("UPDATE workflow_bindings SET template_hash=? WHERE action_id=?", v.Hash, v.ID); err != nil {
		return v, err
	}
	v.Hash = digest(v.Bytes)
	if _, err = tx.Exec("INSERT INTO revisions VALUES(?,?,?,?)", v.ID, v.Revision, v.Bytes, v.Hash); err != nil {
		return v, err
	}
	if _, err = tx.Exec("UPDATE actions SET current_revision=? WHERE id=?", v.Revision, v.ID); err != nil {
		return v, err
	}
	_, err = tx.Exec("INSERT INTO audit(action_id,revision,event,at,issuer,subject) VALUES(?,?,'resolved',?,'','')", v.ID, v.Revision, reviewNow().UnixMilli())
	return v, err
}
