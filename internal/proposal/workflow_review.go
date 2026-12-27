package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

func workflowInbox(ctx context.Context, tx *sql.Tx, scope, history string, now int64, offset int) ([]webui.Entry, int, error) {
	rows, err := tx.QueryContext(ctx, scopeSQL+`
, audited(kind,account) AS (SELECT json_extract(value,'$[0]'),json_extract(value,'$[1]') FROM json_each(?5)),
 items AS (
 SELECT id,expires,status,'' AS step FROM workflows WHERE status='pending' AND expires>?1
 UNION ALL
 SELECT w.id,c.due,'checkpoint',s.name FROM workflows w JOIN workflow_steps s ON s.workflow_id=w.id
 JOIN workflow_checkpoints c USING(action_id) JOIN actions a ON a.id=s.action_id
 WHERE w.status='running' AND a.status='waiting' AND c.due>?1)
 SELECT count(*) OVER(),w.id,w.title,w.issuer,w.subject,w.revision,i.expires,i.status,i.step
 FROM items i JOIN workflows w ON w.id=i.id WHERE NOT EXISTS (
 SELECT 1 FROM workflow_steps s JOIN actions a ON a.id=s.action_id WHERE s.workflow_id=w.id
 AND ((a.type,a.connection_id) NOT IN (SELECT kind,account FROM allowed)
 OR (i.status='checkpoint' AND (a.type,a.connection_id) NOT IN (SELECT kind,account FROM audited))))
 ORDER BY i.expires,w.id,i.step LIMIT ?3 OFFSET ?4`, now, scope, webui.PageSize, offset, history)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var total int
	var entries []webui.Entry
	for rows.Next() {
		var v webui.Entry
		if err := rows.Scan(&total, &v.ID, &v.Title, &v.Issuer, &v.Proposer, &v.Revision, &v.Expires, &v.Status, &v.Step); err != nil {
			return nil, 0, err
		}
		entries = append(entries, v)
	}
	return entries, total, rows.Err()
}

// Render literals and references separately. A literal that looks like a
// reference must still be distinguishable from an approved substitution.
func (f workflow) preview(bindings map[string]any, editPaths []string, actions map[string]catalog.Action) ([]webui.BindingPreview, error) {
	var result []webui.BindingPreview
	for _, path := range slices.Sorted(maps.Keys(bindings)) {
		expr, err := parseBinding(bindings[path])
		if err != nil {
			return nil, err
		}
		field := webui.BindingPreview{Path: path, Files: expr.kind == fileBinding}
		if expr.kind == textBinding && slices.Contains(editPaths, path) {
			// One text slot before, between and after the fixed references.
			field.EditParts = []webui.BindingPart{{}}
		}
		for _, term := range expr.terms {
			ref := term.ref
			if ref.Step == "" {
				if field.EditParts != nil {
					field.EditParts[len(field.EditParts)-1].Literal += term.literal
				}
				field.Parts = append(field.Parts, webui.BindingPart{Literal: term.literal})
				continue
			}
			i := slices.IndexFunc(f.Steps, func(s workflowStep) bool { return s.Name == ref.Step })
			if i < 0 {
				return nil, errResolution
			}
			parent := f.Steps[i].View
			kind := actions[parent.Type].Outputs[strings.TrimPrefix(ref.Path, "/")].Type
			if expr.kind == scalarBinding && kind == "string" && slices.Contains(editPaths, path) {
				field.EditParts = []webui.BindingPart{{}}
			}
			source := webui.BindingPart{Type: kind, Step: ref.Step, Account: f.Steps[i].View.Envelope.ConnectionID, Path: ref.Path}
			field.Parts = append(field.Parts, source)
			if field.EditParts != nil {
				field.EditParts = append(field.EditParts, source, webui.BindingPart{})
			}
		}
		result = append(result, field)
	}
	return result, nil
}

func (s *Store) workflowReview(mux *http.ServeMux, d *catalog.Deployment, verify Verify, secret []byte, pages *webui.Renderer) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		p, err := verify(r)
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
			if r.Header.Get("Origin") != d.Access.ReviewOrigin() || r.URL.RawQuery != "" || r.ParseForm() != nil {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
		}
		ctx := r.Context()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback() }()
		f, err := loadWorkflow(ctx, tx, r.PathValue("id"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		pending := f.Status == "pending"
		canApprove := f.allowed(d, p, "approve")
		canReadHistory := f.allowed(d, p, "history")
		if pending && !canApprove || !pending && !canReadHistory {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		hash := f.hash()
		token := func(purpose string) string {
			mac := hmac.New(sha256.New, secret)
			_ = json.NewEncoder(mac).Encode([]any{purpose, p, r.Header.Get(d.Access.AssertionHeader()), hash, f.Status})
			return hex.EncodeToString(mac.Sum(nil))
		}
		page := webui.WorkflowPage{Item: webui.Item{ID: f.ID, Status: f.Status, Revision: f.Revision, Expires: f.Expires}, Title: f.Title, Owner: f.Owner.Subject,
			Issuer: f.Owner.Issuer, Alias: d.Aliases[f.Owner.Issuer][f.Owner.Subject], Hash: hash, CSRF: token("workflow")}
		page.CanManage = canApprove && (f.Status == "running" || f.Status == "paused")
		page.CanResume = page.CanManage && f.Status == "paused" && !f.blocked() && f.current(d) && f.allowed(d, f.Approver, "approve")
		actions := actionsByType(d)
		if pending {
			page.Editing = r.URL.Query().Get("edit")
		}
		for _, st := range f.Steps {
			v := st.View
			a := partialAction(actions[v.Type], st.Bindings)
			view := v.page(d)
			view.CanReadFiles = canRead(d, p, v.Type, v.Envelope.ConnectionID)
			if pending {
				view.CSRF = page.CSRF
			}
			if err := v.prepare(ctx, tx, a, &view); err != nil {
				http.Error(w, "invalid step", http.StatusInternalServerError)
				return
			}
			var editPaths []string
			if pending {
				editPaths = actions[v.Type].EditPaths
			}
			bindings, err := f.preview(st.Bindings, editPaths, actions)
			if err != nil {
				http.Error(w, "invalid binding", http.StatusInternalServerError)
				return
			}
			var editors []webui.VariableEditor
			if pending && (page.Editing == st.Name || r.PostForm.Get("decision") == "edit:"+st.Name) {
				editors = f.variables(d, actions, st, view, bindings)
			}
			// Do not offer a checkpoint that this reviewer could not release, or one
			// before a root step, which starts right after the plan is approved.
			hasFiles := len(view.Files) > 0 || slices.ContainsFunc(bindings, func(b webui.BindingPreview) bool { return b.Files })
			canRelease := canReadHistory && (!hasFiles || view.CanReadFiles)
			step := webui.WorkflowStepPage{Variables: editors, RequestedOutputs: v.Envelope.RequestedOutputs,
				Checkpoint: st.needsCheckpoint(), ConfirmCheckpoint: a.Approval.RequireConfirmation,
				CanAddCheckpoint:    pending && canRelease && len(st.Parents) > 0 && !st.needsCheckpoint(),
				CanRemoveCheckpoint: pending && st.removableCheckpoint(actions[v.Type]),
				Name:                st.Name, Depends: st.Parents, State: st.State, Problem: st.Problem,
				Bindings: bindings, Action: view,
				CanEdit: len(editors) > 0 || len(view.Editors) > 0 || slices.ContainsFunc(bindings, func(b webui.BindingPreview) bool { return len(b.EditParts) > 0 }),
			}
			if st.State == "checkpoint" {
				step.Deadline.Expires = st.Due
				step.Digest = v.Hash
				filesAvailable := len(view.Files) == 0 || view.CanReadFiles && !view.FilesExpired
				if filesAvailable && page.CanManage && f.Status == "running" && !f.expiredCheckpoint() && st.CheckpointDigest == v.Hash {
					step.Proof = token(fmt.Sprintf("checkpoint:%s:%d:%s:%d", v.ID, v.Revision, v.Hash, st.Due))
				}
			}
			page.Steps = append(page.Steps, step)
			page.Confirm = page.Confirm || a.Approval.RequireConfirmation
		}
		if r.Method == http.MethodPost {
			if !canApprove {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			form := r.PostForm
			for _, key := range []string{"revision", "hash", "csrf", "decision"} {
				if len(form[key]) != 1 {
					http.Error(w, "invalid form", http.StatusBadRequest)
					return
				}
			}
			if form.Get("revision") != strconv.FormatInt(f.Revision, 10) || form.Get("hash") != hash {
				http.Error(w, "stale revision", http.StatusConflict)
				return
			}
			if !hmac.Equal([]byte(form.Get("csrf")), []byte(page.CSRF)) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			op := form.Get("decision")
			confirmed := !page.Confirm && len(form) == 4
			if page.Confirm {
				confirmed = len(form) == 5 && len(form["confirmation"]) == 1 && hmac.Equal([]byte(form.Get("confirmation")), []byte(token("confirm")))
			}
			if pending && (reviewNow().UnixMilli() >= f.Expires || !f.current(d)) {
				http.Error(w, "workflow unavailable", http.StatusConflict)
				return
			}
			switch {
			case pending && op == "confirm" && page.Confirm && len(form) == 4:
				page.Confirmation = token("confirm")
				if err := tx.Rollback(); err != nil {
					http.Error(w, "unavailable", http.StatusInternalServerError)
					return
				}
				pages.Render(w, "page.workflow", page)
				return
			case pending && op == "approve" && confirmed:
				err = f.run(ctx, tx, d, p)
			case pending && op == "reject" && len(form) == 4:
				err = f.finish(tx, p, "rejected")
			case pending && strings.HasPrefix(op, "edit:") && !form.Has("remove"):
				index := slices.IndexFunc(f.Steps, func(st workflowStep) bool { return op == "edit:"+st.Name })
				if index < 0 {
					http.Error(w, "unknown step", http.StatusBadRequest)
					return
				}
				var fields []fieldError
				fields, err = f.saveStep(ctx, tx, d, p, index, page.Steps[index], form)
				if len(fields) > 0 {
					http.Error(w, fields[0].Pointer+" "+fields[0].Reason, http.StatusUnprocessableEntity)
					return
				}
				if err == nil {
					err = f.updateRequests(ctx, tx, p, actions)
				}
				if err == nil {
					err = f.revise(ctx, tx, p, "edited")
				}
			case pending && (strings.HasPrefix(op, "add_checkpoint:") || strings.HasPrefix(op, "remove_checkpoint:")) && len(form) == 4:
				kind, name, _ := strings.Cut(op, ":")
				i := slices.IndexFunc(f.Steps, func(st workflowStep) bool { return st.Name == name })
				switch {
				case i >= 0 && kind == "add_checkpoint" && page.Steps[i].CanAddCheckpoint:
					err = f.addCheckpoint(ctx, tx, p, f.Steps[i])
				case i >= 0 && kind == "remove_checkpoint" && page.Steps[i].CanRemoveCheckpoint:
					err = f.removeCheckpoint(ctx, tx, p, f.Steps[i], actions[f.Steps[i].View.Type])
				default:
					http.Error(w, "checkpoint unavailable", http.StatusConflict)
					return
				}
			case f.Status == "running" && (strings.HasPrefix(op, "checkpoint:") || strings.HasPrefix(op, "reject_checkpoint:")):
				kind, name, _ := strings.Cut(op, ":")
				i := slices.IndexFunc(f.Steps, func(s workflowStep) bool { return s.Name == name })
				if i < 0 || page.Steps[i].Proof == "" || len(form["proof"]) != 1 || !hmac.Equal([]byte(form.Get("proof")), []byte(page.Steps[i].Proof)) {
					http.Error(w, "checkpoint unavailable", http.StatusConflict)
					return
				}
				step := &page.Steps[i]
				if kind == "reject_checkpoint" && len(form) == 5 {
					err = f.record(tx, p, "checkpoint_rejected · "+name)
					if err == nil {
						err = f.finish(tx, p, "stopped")
					}
				} else if kind == "checkpoint" {
					if step.ConfirmCheckpoint && len(form) == 5 {
						step.Confirmation = token("confirm:" + step.Proof)
						if err := tx.Rollback(); err != nil {
							http.Error(w, "unavailable", http.StatusInternalServerError)
							return
						}
						pages.Render(w, "page.workflow", page)
						return
					}
					valid := len(form) == 5
					if step.ConfirmCheckpoint {
						valid = len(form) == 6 && len(form["confirmation"]) == 1 && hmac.Equal([]byte(form.Get("confirmation")), []byte(token("confirm:"+step.Proof)))
					}
					if !valid {
						http.Error(w, "invalid confirmation", http.StatusConflict)
						return
					}
					err = f.releaseCheckpoint(ctx, tx, d, p, f.Steps[i])
				} else {
					http.Error(w, "invalid decision", http.StatusConflict)
					return
				}
			case page.CanManage && op == "stop" && len(form) == 4:
				err = f.finish(tx, p, "stopped")
			case page.CanResume && op == "resume" && len(form) == 4:
				err = f.run(ctx, tx, d, p)
			default:
				http.Error(w, "decision unavailable", http.StatusConflict)
				return
			}
			if err != nil || tx.Commit() != nil {
				http.Error(w, "decision unavailable", http.StatusInternalServerError)
				return
			}
			path := "/workflows/" + f.ID
			if !f.allowed(d, p, "history") && f.Status != "pending" {
				path = "/"
			}
			http.Redirect(w, r, path, http.StatusSeeOther)
			return
		}
		rows, err := tx.Query("SELECT revision,event,issuer,subject,at FROM workflow_events WHERE workflow_id=? ORDER BY rowid", f.ID)
		if err != nil {
			http.Error(w, "history unavailable", http.StatusInternalServerError)
			return
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var event webui.AuditEvent
			if rows.Scan(&event.Revision, &event.Event, &event.Issuer, &event.Subject, &event.At) != nil {
				http.Error(w, "history unavailable", http.StatusInternalServerError)
				return
			}
			event.Alias = d.Aliases[event.Issuer][event.Subject]
			page.Events = append(page.Events, event)
		}
		if rows.Err() != nil {
			http.Error(w, "history unavailable", http.StatusInternalServerError)
			return
		}
		if err := tx.Rollback(); err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		pages.Render(w, "page.workflow", page)
	}
	mux.HandleFunc("GET /workflows/{id}", handler)
	mux.HandleFunc("POST /workflows/{id}", handler)
}

// Only consume text slots produced from this revision's authorized edit paths.
// saveEdit rejects all remaining unrecognized keys, including forged references.
func editBindingText(bindings map[string]any, fields []webui.BindingPreview, form url.Values) (bool, []fieldError) {
	changed := false
	for _, field := range fields {
		var parts []any
		modified := false
		for i, part := range field.EditParts {
			if part.Step != "" {
				parts = append(parts, schemaMap{"step": part.Step, "path": part.Path})
				continue
			}
			key := fmt.Sprintf("text:%d:%s", i, field.Path)
			text := part.Literal
			if values, ok := form[key]; ok {
				if len(values) != 1 || !utf8.ValidString(values[0]) {
					return false, []fieldError{{field.Path, "Invalid text edit"}}
				}
				form.Del(key)
				if normalizeLines(values[0]) != normalizeLines(text) {
					text = normalizeLines(values[0])
					modified = true
				}
			}
			if text != "" {
				parts = append(parts, text)
			}
		}
		if modified {
			expr := schemaMap{"concat": parts}
			if _, err := parseBinding(expr); err != nil {
				return false, []fieldError{{field.Path, "Too many text segments"}}
			}
			bindings[field.Path] = expr
			changed = true
		}
	}
	return changed, nil
}
