package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
)

// separatePresets keeps operator values apart from what the proposer wrote.
// The stored revision names them, so later configuration cannot relabel a value.
func (v detail) separatePresets(a catalog.Action, page *webui.Action) {
	paths := v.Envelope.PresetFields
	if len(paths) == 0 {
		return
	}
	var proposed []webui.Field
	for _, field := range page.Fields.Children {
		if !slices.Contains(paths, field.Path) {
			proposed = append(proposed, field)
			continue
		}
		preset := webui.Preset{Field: field}
		if v.htmlPreset(a, field.Path) {
			preset.Preview = fmt.Sprintf("/actions/%s/revisions/%d/presets/%s", v.ID, v.Revision, url.PathEscape(field.Key))
		}
		page.Presets = append(page.Presets, preset)
	}
	page.Fields.Children = proposed
}

// Only startup validation of this exact contract vouches for the markup.
func (v detail) htmlPreset(a catalog.Action, path string) bool {
	return a.SHA256 == v.Envelope.ContractSHA256 && a.HTML(path) && slices.Contains(v.Envelope.PresetFields, path)
}

// previewPreset serves stored markup as an isolated document. The policy
// blocks scripts, forms and every external request even if opened directly.
func (s *Store) previewPreset(w http.ResponseWriter, r *http.Request, d *catalog.Deployment, verify Verify) {
	p, err := verify(r)
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	markup, ok := s.readPreset(r.Context(), d, p, r.PathValue("id"), r.PathValue("revision"), r.PathValue("field"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'; frame-ancestors 'self'; sandbox")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, no-store")
	_, _ = io.WriteString(w, "<!doctype html>"+markup)
}

func (s *Store) readPreset(ctx context.Context, d *catalog.Deployment, p catalog.Principal, id, revision, field string) (string, bool) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", false
	}
	defer func() { _ = tx.Rollback() }()
	v, err := loadDetail(ctx, tx, id)
	if err != nil || revision != strconv.FormatInt(v.Revision, 10) || !canReviewPreset(ctx, tx, d, p, v) {
		return "", false
	}
	if !v.htmlPreset(actionsByType(d)[v.Type], "/"+field) {
		return "", false
	}
	var payload map[string]any
	if json.Unmarshal(v.Envelope.Payload, &payload) != nil {
		return "", false
	}
	markup, ok := payload[field].(string)
	return markup, ok
}

// Match the pages that embed the preview. A Step of a pending Workflow is
// visible to those who may approve the whole plan.
func canReviewPreset(ctx context.Context, tx *sql.Tx, d *catalog.Deployment, p catalog.Principal, v detail) bool {
	a, approver := reviewGrant(d, p, v.Type, v.Envelope.ConnectionID)
	if d.Allows(p, a, "history") && d.AllowsConnection(p, a, v.Envelope.ConnectionID, "history") {
		return true
	}
	switch v.Status {
	case "pending", "blocked":
		return approver
	case "waiting":
		var id string
		if tx.QueryRowContext(ctx, "SELECT workflow_id FROM workflow_steps WHERE action_id=?", v.ID).Scan(&id) != nil {
			return false
		}
		f, err := loadWorkflow(ctx, tx, id)
		return err == nil && f.Status == "pending" && f.allowed(d, p, "approve")
	}
	return false
}
