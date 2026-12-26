package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"awaitok/pkg/webhook"
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
)

// Only expose transfers from direct parents and into this exact field and account.
func (f workflow) variables(d *catalog.Deployment, actions map[string]catalog.Action, st workflowStep, view webui.Action, bindings []webui.BindingPreview) []webui.VariableEditor {
	var editors []webui.VariableEditor
	action := actions[st.View.Type]
	for _, path := range webui.SortPaths(action.EditPaths, action.FieldOrder) {
		dest := catalog.Endpoint{Action: st.View.Type, Connection: st.View.Envelope.ConnectionID, Path: path}
		var field webui.VariableEditor
		field.Path = path
		for _, parent := range f.Steps {
			if !slices.Contains(st.Parents, parent.Name) {
				continue
			}
			for _, t := range d.WorkflowTransfers {
				if t.To != dest || t.From.Action != parent.View.Type || t.From.Connection != parent.View.Envelope.ConnectionID {
					continue
				}
				spec := actions[t.From.Action].Outputs[strings.TrimPrefix(t.From.Path, "/")]
				if spec.Type != "string" || spec.File != nil {
					continue
				}
				field.Options = append(field.Options, webui.BindingPart{Step: parent.Name, Account: t.From.Connection, Path: t.From.Path})
			}
		}
		if len(field.Options) == 0 {
			continue
		}
		for _, b := range bindings {
			if b.Path == path && len(b.EditParts) > 0 {
				field.Parts = b.Parts
			}
		}
		for _, e := range view.Editors {
			if e.Path == path && !e.JSON && len(e.Options) == 0 {
				field.Parts = []webui.BindingPart{{Literal: e.Value}}
			}
		}
		if len(field.Parts) > 0 {
			editors = append(editors, field)
		}
	}
	return editors
}

func sameParts(current []webui.BindingPart, parts []any) bool {
	if len(current) != len(parts) {
		return false
	}
	for i, term := range current {
		if term.Step == "" {
			if parts[i] != term.Literal {
				return false
			}
			continue
		}
		ref, ok := reference(parts[i])
		if !ok || ref.Step != term.Step || ref.Path != term.Path {
			return false
		}
	}
	return true
}

// A nil value removes a literal from the payload in favor of a binding.
// A non-nil value replaces a binding with a schema-checked string.
type bindingChanges struct {
	changed  bool
	literals map[string]*string
}

func (f workflow) saveStep(ctx context.Context, tx *sql.Tx, d *catalog.Deployment, p catalog.Principal, index int, page webui.WorkflowStepPage, form url.Values) ([]fieldError, error) {
	st := &f.Steps[index]
	if st.Bindings == nil {
		st.Bindings = map[string]any{}
	}
	changes := bindingChanges{literals: map[string]*string{}}
	for _, editor := range page.Variables {
		path := editor.Path
		key := "parts:" + path
		values, ok := form[key]
		if !ok {
			continue
		}
		invalid := []fieldError{{path, "Invalid variable or text"}}
		if len(values) != 1 || form.Has("edit:"+path) {
			return invalid, nil
		}
		for name := range form {
			if strings.HasPrefix(name, "text:") && strings.HasSuffix(name, ":"+path) {
				return invalid, nil
			}
		}
		form.Del(key)
		raw := []byte(values[0])
		var parts []any
		if catalog.CheckJSON(raw) != nil || json.Unmarshal(raw, &parts) != nil || len(parts) == 0 || len(parts) > 64 {
			return invalid, nil
		}
		if sameParts(editor.Parts, parts) {
			continue
		}
		if text, ok := parts[0].(string); ok && len(parts) == 1 {
			delete(st.Bindings, path)
			changes.literals[path] = &text
			continue
		}
		expr := schemaMap{"concat": parts}
		parsed, err := parseBinding(expr)
		if err != nil {
			return invalid, nil
		}
		for _, term := range parsed.terms {
			if term.ref.Step != "" && !slices.ContainsFunc(editor.Options, func(option webui.BindingPart) bool {
				return option.Step == term.ref.Step && option.Path == term.ref.Path
			}) {
				return invalid, nil
			}
		}
		st.Bindings[path] = expr
		changes.literals[path] = nil
	}
	fallback, fields := editBindingText(st.Bindings, page.Bindings, form)
	if len(fields) != 0 {
		return fields, nil
	}
	changes.changed = fallback || len(changes.literals) > 0
	if changes.changed {
		if len(st.Bindings) > 32 {
			return []fieldError{{"", "Too many bindings"}}, nil
		}
		if fields := validateBindings(d, f.bindingPlan()); len(fields) != 0 {
			return fields, nil
		}
	}
	a := partialAction(actionsByType(d)[st.View.Type], st.Bindings)
	fields, err := saveEdit(ctx, tx, p, st.View, a, d.RolesFor(f.Owner), form, changes)
	if err != nil || len(fields) > 0 || !changes.changed {
		return fields, err
	}
	if len(st.Bindings) == 0 {
		_, err = tx.ExecContext(ctx, "DELETE FROM workflow_bindings WHERE action_id=?", st.View.ID)
		return nil, err
	}
	raw, err := json.Marshal(st.Bindings)
	if err != nil {
		return nil, err
	}
	if len(raw) > webhook.MaxEnvelopeBytes {
		return []fieldError{{"", "Binding too large"}}, nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO workflow_bindings(action_id,expression) VALUES(?,?)
 ON CONFLICT(action_id) DO UPDATE SET expression=excluded.expression`, st.View.ID, raw)
	return nil, err
}
