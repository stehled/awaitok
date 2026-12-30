package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// A grant on a container is not a grant on its descendants.
func container(value any) bool {
	switch value.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

func literal(payload map[string]any, path string) string {
	value, ok, _ := catalog.FieldAt(payload, path)
	if !ok {
		return "Absent"
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(value)
	return strings.TrimSuffix(b.String(), "\n")
}

func (v *detail) prepare(ctx context.Context, q queryer, a catalog.Action, page *webui.Action) error {
	if len(v.Envelope.Payload) == 0 {
		return nil
	}
	if len(page.Files) > 0 {
		if err := filesExpired(ctx, q, v.ID, false, &page.FilesExpired); err != nil {
			return err
		}
	}
	data, err := jsonschema.UnmarshalJSON(bytes.NewReader(v.Envelope.Payload))
	if err != nil {
		return err
	}
	payload := data.(map[string]any)
	if a.SHA256 == v.Envelope.ContractSHA256 {
		page.Fields = webui.Describe("", a.Validator, payload)
		page.Fields.Sort(a.FieldOrder)
		page.Title = a.Validator.Title
		if page.Title == "" {
			page.Title = a.Definition.Description
		}
	} else {
		page.Fields = webui.Describe("", nil, payload)
	}
	v.separatePresets(a, page)
	editPaths := webui.SortPaths(a.EditPaths, a.FieldOrder)
	var raw bytes.Buffer
	json.Indent(&raw, v.Envelope.Payload, "", "  ")
	page.Raw = raw.String()
	if v.Revision > 1 {
		var original []byte
		if err := q.QueryRowContext(ctx, "SELECT envelope FROM revisions WHERE action_id=? AND revision=1", v.ID).Scan(&original); err != nil {
			return err
		}
		var start struct{ Payload json.RawMessage }
		if err := json.Unmarshal(original, &start); err != nil {
			return err
		}
		first, err := jsonschema.UnmarshalJSON(bytes.NewReader(start.Payload))
		if err != nil {
			return err
		}
		for _, path := range editPaths {
			before, after := literal(first.(map[string]any), path), literal(payload, path)
			if before != after {
				page.Changes = append(page.Changes, webui.Change{Path: path, Before: before, After: after})
			}
		}
	}
	page.Fields.MarkChanges(page.Changes)
	if page.CSRF != "" {
		refs, err := a.FileRefs(payload)
		if err != nil && a.SHA256 == v.Envelope.ContractSHA256 {
			return err
		}
		filePaths := map[string]bool{}
		for i, ref := range refs {
			filePaths[ref.Path] = true
			if i < len(v.Envelope.Files) && v.Envelope.Files[i].ID == ref.ID && removal(a, payload, ref) != nil {
				page.Removable = append(page.Removable, v.Envelope.Files[i])
			}
		}
		for _, path := range editPaths {
			value, ok, set := catalog.FieldAt(payload, path)
			if filePaths[path] || set == nil || container(value) {
				continue
			}

			text, str := value.(string)
			if ok && !str {
				text = literal(payload, path)
			}
			page.Editors = append(page.Editors, webui.NewEditor(path, a.SchemaAt(path), text, str))
		}
	}
	return nil
}

// On a failed edit, only restore controls the server granted for this revision.
func restoreEdit(page *webui.Action, form url.Values, fields []fieldError) {
	page.Invalid = true
	controls := make(map[string]*webui.Editor)
	for i := range page.Editors {
		e := &page.Editors[i]
		controls[e.Path] = e
		if values := form["edit:"+e.Path]; len(values) == 1 && utf8.ValidString(values[0]) {
			e.Value = values[0]
			if len(e.Options) > 0 && !slices.Contains(e.Options, e.Value) {
				e.Options = append(e.Options, e.Value)
			}
		}
	}
	for _, field := range fields {
		if e := controls[field.Pointer]; e != nil {
			if e.Error == "" {
				e.Error = field.Reason
			}
		} else {
			page.Errors = append(page.Errors, strings.TrimSpace(field.Pointer+" "+field.Reason))
		}
	}
}

func normalizeLines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

func saveEdit(ctx context.Context, tx *sql.Tx, p catalog.Principal, v detail, a catalog.Action, roles []string, form url.Values, changes bindingChanges) ([]fieldError, error) {
	data, err := jsonschema.UnmarshalJSON(bytes.NewReader(v.Envelope.Payload))
	if err != nil {
		return nil, err
	}
	payload := data.(map[string]any)
	before, err := a.FileRefs(payload)
	if err != nil {
		return nil, err
	}
	for path, value := range changes.literals {
		key := strings.TrimPrefix(path, "/")
		if value == nil {
			delete(payload, key)
		} else {
			payload[key] = *value
		}
	}
	remaining := len(form) - 4
	for _, path := range a.EditPaths {
		values, ok := form["edit:"+path]
		if !ok {
			continue
		}
		value, exists, set := catalog.FieldAt(payload, path)
		if len(values) != 1 || set == nil || container(value) || !utf8.ValidString(values[0]) {
			return []fieldError{{path, "Invalid edit"}}, nil
		}
		remaining--

		if old, str := value.(string); str {
			// Browsers submit line breaks as CRLF. Preserve unchanged source bytes.
			if normalizeLines(values[0]) != normalizeLines(old) {
				set(normalizeLines(values[0]))
			}
		} else {
			raw := []byte(values[0])
			if !exists && len(raw) == 0 {
				continue
			}
			if catalog.CheckJSON(raw) != nil {
				return []fieldError{{path, "Expected a JSON value"}}, nil
			}
			replacement, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
			if err != nil || container(replacement) {
				return []fieldError{{path, "Expected a single JSON scalar"}}, nil
			}
			set(replacement)
		}
	}
	if form.Has("remove") {
		remaining--
	}
	if remaining != 0 {
		return []fieldError{{"", "Only listed fields can be edited"}}, nil
	}
	if err := a.Validator.Validate(payload); err != nil {
		var fields []fieldError
		collectAt(err.(*jsonschema.ValidationError), &fields, "")
		return fields, nil
	}
	after, err := a.FileRefs(payload)
	if err != nil || !slices.Equal(before, after) {
		return []fieldError{{"", "File references cannot be changed"}}, nil
	}
	e := v.Envelope
	if form.Has("remove") {
		remove := form["remove"]
		if len(before) != len(e.Files) {
			return nil, errAttachment
		}
		e.Files = slices.Clone(e.Files)
		count := 0
		for i := len(before) - 1; i >= 0; i-- {
			ref := before[i]
			if !slices.Contains(remove, ref.ID) {
				continue
			}
			drop := removal(a, payload, ref)
			if drop == nil || e.Files[i].ID != ref.ID {
				return []fieldError{{ref.Path, "Removal is not permitted"}}, nil
			}
			drop()
			e.Files = slices.Delete(e.Files, i, i+1)
			count++
		}
		if count != len(remove) {
			return []fieldError{{"", "Invalid attachment selection"}}, nil
		}
		if err := a.Validator.Validate(payload); err != nil {
			var fields []fieldError
			collectAt(err.(*jsonschema.ValidationError), &fields, "")
			return fields, nil
		}
	}
	if rule := a.Prohibition(v.Proposer, roles, payload); rule != "" {
		return []fieldError{{"", "Edit prohibited by rule " + rule}}, nil
	}
	e.Payload, err = json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if bytes.Equal(e.Payload, v.Envelope.Payload) {
		// A text-only edit advances the Workflow revision, not the unchanged Action.
		if changes.changed {
			return nil, nil
		}
		return []fieldError{{"", "No changes to save"}}, nil
	}
	e.Revision++
	body, err := marshalEnvelope(e)
	if err == errEnvelopeSize {
		return []fieldError{{"", err.Error()}}, nil
	}
	if err != nil {
		return nil, err
	}
	now := reviewNow().UnixMilli()
	if now >= v.Expires {
		return []fieldError{{"", "Approval deadline passed"}}, nil
	}
	return nil, storeEdit(ctx, tx, p, v.ID, e.Revision, body, now)
}

func storeEdit(ctx context.Context, tx *sql.Tx, p catalog.Principal, id string, revision int64, body []byte, now int64) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO revisions(action_id,revision,envelope,hash) VALUES(?,?,?,?)", id, revision, body, digest(body)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE actions SET status=CASE WHEN status='waiting' THEN status ELSE 'pending' END, current_revision=? WHERE id=?", revision, id); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO audit(action_id,revision,event,at,issuer,subject) VALUES(?,?,'edited',?,?,?)", id, revision, now, p.Issuer, p.Subject)
	return err
}

// Removal is limited to an editable scalar property or a direct item of
// an editable array. Call in descending index order for multiple removals.
func removal(a catalog.Action, payload map[string]any, ref catalog.FileRef) func() {
	i := strings.LastIndexByte(ref.Path, '/')
	if i < 0 {
		return nil
	}
	parent, token := ref.Path[:i], ref.Path[i+1:]
	var node any = payload
	var set func(any)
	if parent != "" {
		node, _, set = catalog.FieldAt(payload, parent)
	}
	switch v := node.(type) {
	case map[string]any:
		if slices.Contains(a.EditPaths, ref.Path) {
			key := strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
			return func() { delete(v, key) }
		}
	case []any:
		index, err := strconv.Atoi(token)
		if err == nil && index >= 0 && index < len(v) && set != nil && slices.Contains(a.EditPaths, parent) {
			return func() { set(slices.Delete(v, index, index+1)) }
		}
	}
	return nil
}
