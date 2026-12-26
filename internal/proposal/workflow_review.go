package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"awaitok/pkg/webhook"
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

func workflowList(ctx context.Context, tx *sql.Tx, inbox bool, scope string, now int64, offset int) ([]webui.Entry, int, error) {
	where := "w.status<>'pending' OR w.expires<=?1"
	order := "w.rowid DESC"
	if inbox {
		where = "w.status='pending' AND w.expires>?1"
		order = "w.expires,w.id"
	}
	rows, err := tx.QueryContext(ctx, scopeSQL+`
 SELECT count(*) OVER(),w.id,w.title,w.issuer,w.subject,w.revision,w.expires,CASE WHEN w.status='pending' AND w.expires<=?1 THEN 'expired' ELSE w.status END
 FROM workflows w WHERE (`+where+`) AND NOT EXISTS (
 SELECT 1 FROM workflow_steps s JOIN actions a ON a.id=s.action_id WHERE s.workflow_id=w.id
 AND (a.type,a.connection_id) NOT IN (SELECT kind,account FROM allowed))
 ORDER BY `+order+" LIMIT ?3 OFFSET ?4", now, scope, webui.PageSize, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var total int
	var entries []webui.Entry
	for rows.Next() {
		var v webui.Entry
		if err := rows.Scan(&total, &v.ID, &v.Title, &v.Issuer, &v.Proposer, &v.Revision, &v.Expires, &v.Status); err != nil {
			return nil, 0, err
		}
		entries = append(entries, v)
	}
	return entries, total, rows.Err()
}

// Render literals and references separately. A literal that looks like a
// reference must still be distinguishable from an approved substitution.
func (f workflow) preview(bindings map[string]any, editPaths []string) ([]webui.BindingPreview, error) {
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
				text, _ := json.Marshal(term.literal)
				field.Parts = append(field.Parts, webui.BindingPart{Literal: string(text)})
				continue
			}
			i := slices.IndexFunc(f.Steps, func(s workflowStep) bool { return s.Name == ref.Step })
			if i < 0 {
				return nil, errResolution
			}
			source := webui.BindingPart{Step: ref.Step, Account: f.Steps[i].View.Envelope.ConnectionID, Path: ref.Path}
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
			http.Error(w, "unauthorized", 401)
			return
		}
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
			if r.Header.Get("Origin") != d.Access.ReviewOrigin() || r.URL.RawQuery != "" || r.ParseForm() != nil {
				http.Error(w, "forbidden", 403)
				return
			}
		}
		ctx := r.Context()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			http.Error(w, "unavailable", 500)
			return
		}
		defer tx.Rollback()
		f, err := loadWorkflow(ctx, tx, r.PathValue("id"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		pending := f.Status == "pending"
		canApprove := f.allowed(d, p, "approve")
		if pending && !canApprove || !pending && !f.allowed(d, p, "history") {
			http.Error(w, "forbidden", 403)
			return
		}
		hash := f.hash()
		token := func(purpose string) string {
			mac := hmac.New(sha256.New, secret)
			json.NewEncoder(mac).Encode([]any{purpose, p, r.Header.Get(d.Access.AssertionHeader()), hash, f.Status})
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
				http.Error(w, "invalid step", 500)
				return
			}
			var editPaths []string
			if pending {
				editPaths = actions[v.Type].EditPaths
			}
			bindings, err := f.preview(st.Bindings, editPaths)
			if err != nil {
				http.Error(w, "invalid binding", 500)
				return
			}
			page.Steps = append(page.Steps, webui.WorkflowStepPage{
				Name: st.Name, Parents: strings.Join(st.Parents, ", "), State: st.State, Problem: st.Problem,
				Bindings: bindings, Action: view,
				CanEdit: len(view.Editors) > 0 || slices.ContainsFunc(bindings, func(b webui.BindingPreview) bool { return len(b.EditParts) > 0 }),
			})
			page.Confirm = page.Confirm || a.Approval.RequireConfirmation
		}
		if r.Method == http.MethodPost {
			if !canApprove {
				http.Error(w, "forbidden", 403)
				return
			}
			form := r.PostForm
			for _, key := range []string{"revision", "hash", "csrf", "decision"} {
				if len(form[key]) != 1 {
					http.Error(w, "invalid form", 400)
					return
				}
			}
			if form.Get("revision") != strconv.FormatInt(f.Revision, 10) || form.Get("hash") != hash {
				http.Error(w, "stale revision", 409)
				return
			}
			if !hmac.Equal([]byte(form.Get("csrf")), []byte(page.CSRF)) {
				http.Error(w, "forbidden", 403)
				return
			}
			op := form.Get("decision")
			confirmed := !page.Confirm && len(form) == 4
			if page.Confirm {
				confirmed = len(form) == 5 && len(form["confirmation"]) == 1 && hmac.Equal([]byte(form.Get("confirmation")), []byte(token("confirm")))
			}
			if pending && (reviewNow().UnixMilli() >= f.Expires || !f.current(d)) {
				http.Error(w, "workflow unavailable", 409)
				return
			}
			switch {
			case pending && op == "confirm" && page.Confirm && len(form) == 4:
				page.Confirmation = token("confirm")
				tx.Rollback()
				pages.Render(w, "page.workflow", page)
				return
			case pending && op == "approve" && confirmed:
				err = f.run(ctx, tx, d, p)
			case pending && op == "reject" && len(form) == 4:
				err = f.finish(tx, p, "rejected")
			case pending && strings.HasPrefix(op, "edit:") && !form.Has("remove"):
				var target *workflowStep
				var bindings []webui.BindingPreview
				for i, st := range f.Steps {
					if op == "edit:"+st.Name {
						target = &f.Steps[i]
						bindings = page.Steps[i].Bindings
					}
				}
				if target == nil {
					http.Error(w, "unknown step", 400)
					return
				}
				changed, fields := editBindingText(target.Bindings, bindings, form)
				if len(fields) == 0 {
					fields, err = saveEdit(ctx, tx, p, target.View, partialAction(actions[target.View.Type], target.Bindings), d.RolesFor(f.Owner), form, changed)
				}
				if len(fields) > 0 {
					http.Error(w, fields[0].Pointer+" "+fields[0].Reason, 422)
					return
				}
				if err == nil && changed {
					var raw []byte
					raw, err = json.Marshal(target.Bindings)
					if len(raw) > webhook.MaxEnvelopeBytes {
						http.Error(w, "Binding too large", 422)
						return
					}
					if err == nil {
						_, err = tx.ExecContext(ctx, "UPDATE workflow_bindings SET expression=? WHERE action_id=?", raw, target.View.ID)
					}
				}
				if err == nil {
					_, err = tx.Exec("UPDATE workflows SET revision=revision+1 WHERE id=?", f.ID)
				}
				if err == nil {
					f, err = loadWorkflow(ctx, tx, f.ID)
				}
				if err == nil {
					err = f.record(tx, p, "edited")
				}
			case page.CanManage && op == "stop" && len(form) == 4:
				err = f.finish(tx, p, "stopped")
			case page.CanResume && op == "resume" && len(form) == 4:
				err = f.run(ctx, tx, d, p)
			default:
				http.Error(w, "decision unavailable", 409)
				return
			}
			if err != nil || tx.Commit() != nil {
				http.Error(w, "decision unavailable", 500)
				return
			}
			path := "/workflows/" + f.ID
			if !f.allowed(d, p, "history") && f.Status != "pending" {
				path = "/"
			}
			http.Redirect(w, r, path, 303)
			return
		}
		rows, err := tx.Query("SELECT revision,event,issuer,subject,at FROM workflow_events WHERE workflow_id=? ORDER BY rowid", f.ID)
		if err != nil {
			http.Error(w, "history unavailable", 500)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var event webui.AuditEvent
			if rows.Scan(&event.Revision, &event.Event, &event.Issuer, &event.Subject, &event.At) != nil {
				http.Error(w, "history unavailable", 500)
				return
			}
			event.Alias = d.Aliases[event.Issuer][event.Subject]
			page.Events = append(page.Events, event)
		}
		if rows.Err() != nil {
			http.Error(w, "history unavailable", 500)
			return
		}
		tx.Rollback()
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
