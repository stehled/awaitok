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
	"errors"
	"fmt"
	"maps"
	"net/http"
	"time"
)

type actionConnection struct{ actionType, connectionID string }

func grantedActions(d *catalog.Deployment, p catalog.Principal, permission string) map[actionConnection]catalog.Action {
	grants := map[actionConnection]catalog.Action{}
	for _, a := range d.Actions {
		if d.Allows(p, a, permission) {
			for _, id := range a.Connections {
				if d.AllowsConnection(p, a, id, permission) {
					grants[actionConnection{a.Type, id}] = a
				}
			}
		}
	}
	return grants
}

// History admits both auditors and operators who may only retry deliveries.
// The latter see delivery state without payloads, identities or decisions.
func (s *Store) operations(mux *http.ServeMux, d *catalog.Deployment, verify Verify, secret []byte, pages *webui.Renderer) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		p, err := verify(r)
		if err != nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		audited, retryable := grantedActions(d, p, "history"), grantedActions(d, p, "retry")
		grants := maps.Clone(audited)
		maps.Copy(grants, retryable)
		if len(grants) == 0 {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost && (r.Header.Get("Origin") != d.Access.ReviewOrigin() || r.URL.RawQuery != "" || r.ParseForm() != nil || len(r.PostForm) != 1 || len(r.PostForm["csrf"]) != 1) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if r.PathValue("id") == "" {
			s.renderList(w, r, pages, webui.HistoryPage, grants, audited, d)
			return
		}
		ctx := r.Context()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		defer func() { _ = tx.Rollback() }()
		v, err := loadOperation(ctx, tx, r.PathValue("id"))
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		key := actionConnection{v.Type, v.Connection}
		a, canRetry := retryable[key]
		_, v.Audited = audited[key]
		if canRetry {
			var managed bool
			if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM workflow_steps WHERE action_id=?)", v.ID).Scan(&managed); err != nil {
				http.Error(w, "unavailable", 500)
				return
			}
			canRetry = !managed && v.Delivery != ""
		}
		if err != nil || !v.Audited && !canRetry || r.Method == http.MethodPost && !canRetry {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		if canRetry {
			if err := s.prepareRetry(&v, r, tx, d, a, secret); err != nil {
				http.Error(w, "unavailable", http.StatusInternalServerError)
				return
			}
		}
		if r.Method == http.MethodPost {
			resumeDelivery(&v, w, r, tx, p)
			return
		}
		v.ReportsResults = d.Connections[v.Connection].ResultURL != ""
		if v.Audited {
			v.CanReadFiles = canRead(d, p, v.Type, v.Connection)
			err = loadHistory(&v, ctx, tx, d)
		}
		if err == nil && v.Delivery != "" {
			err = loadAttempts(&v, ctx, tx)
		}
		if err != nil {
			http.Error(w, "unavailable", http.StatusInternalServerError)
			return
		}
		_ = tx.Rollback()
		pages.Render(w, webui.HistoryDetailPage, v)
	}
	mux.HandleFunc("GET "+webui.HistoryPath, handler)
	mux.HandleFunc("GET "+webui.HistoryPath+"/{id}", handler)
	mux.HandleFunc("POST "+webui.HistoryPath+"/{id}/retry", handler)
}

// Resolve permissions from the frozen Connection, never a request parameter.
func loadOperation(ctx context.Context, tx *sql.Tx, id string) (webui.Operation, error) {
	var v webui.Operation
	err := tx.QueryRowContext(ctx, `SELECT a.id,a.type,`+reviewStatus+`,a.current_revision,a.purged,
 coalesce(json_extract(CAST(r.envelope AS TEXT),'$.connection_id'),''),
 coalesce(o.delivery_status,''),`+executionState+`,a.status='blocked' AND NOT `+decidable+`
 FROM actions a JOIN revisions r ON r.action_id=a.id AND r.revision=a.current_revision
 LEFT JOIN outbox o ON o.action_id=a.id AND o.revision=a.current_revision
 WHERE a.id=?2`, reviewNow().UnixMilli(), id).Scan(&v.ID, &v.Type, &v.Status, &v.Revision, &v.Purged, &v.Connection, &v.Delivery, &v.Execution, &v.Stale)
	return v, err
}

func loadHistory(v *webui.Operation, ctx context.Context, tx *sql.Tx, d *catalog.Deployment) error {
	if v.Execution == "executed" && !v.Purged {
		if err := loadHistoryOutputs(ctx, tx, v, d); err != nil {
			return err
		}
	}
	if err := filesExpired(ctx, tx, v.ID, false, &v.FilesExpired); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.event,a.at,a.issuer,a.subject,a.revision,r.hash,r.envelope,coalesce(n.message,'')
 FROM audit a JOIN revisions r ON r.action_id=a.action_id AND r.revision=a.revision
 LEFT JOIN execution_messages n ON n.audit_id=a.id
 WHERE a.action_id=? ORDER BY a.id`, v.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e webui.AuditEvent
		var rev detail
		if err := rows.Scan(&e.Event, &e.At, &e.Issuer, &e.Subject, &e.Revision, &e.Hash, &rev.Bytes, &e.Message); err != nil {
			return err
		}
		if err := json.Unmarshal(rev.Bytes, &rev.Envelope); err != nil {
			return err
		}
		e.Alias = d.Aliases[e.Issuer][e.Subject]
		e.Files = rev.Envelope.Files
		e.Contract, e.Config, e.Payload = rev.Envelope.ContractSHA256, rev.Envelope.ConfigSHA256, string(rev.Envelope.Payload)
		v.Events = append(v.Events, e)
	}
	return rows.Err()
}

func loadAttempts(v *webui.Operation, ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT started,code FROM delivery_attempts WHERE action_id=? AND revision=? ORDER BY id DESC", v.ID, v.Revision)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at int64
		var code sql.NullInt64
		if err := rows.Scan(&at, &code); err != nil {
			return err
		}
		outcome := "Outcome unknown"
		if code.Int64 != 0 {
			outcome = fmt.Sprintf("HTTP %d", code.Int64)
		} else if code.Valid {
			outcome = "No response"
		}
		v.Attempts = append(v.Attempts, webui.Attempt{At: at, Timestamp: time.UnixMilli(at).UTC().Format(time.RFC3339Nano), Outcome: outcome})
	}
	return rows.Err()
}

func (s *Store) prepareRetry(v *webui.Operation, r *http.Request, tx *sql.Tx, d *catalog.Deployment, a catalog.Action, secret []byte) error {
	var frozen detail
	frozen.item = item(v.Item)
	var target string
	var cycle, due int64
	var unresolved sql.NullInt64
	err := tx.QueryRowContext(r.Context(), `SELECT o.destination,o.envelope,d.hash,o.next_attempt_at,
 o.retry_cycle,a.unresolved_at
 FROM outbox o JOIN actions a ON a.id=o.action_id JOIN approval_hashes d ON d.action_id=o.action_id
 WHERE o.action_id=? AND o.revision=?`, v.ID, v.Revision).Scan(&target, &frozen.Bytes, &frozen.Hash, &due, &cycle, &unresolved)
	if err != nil {
		return err
	}
	if due > 0 {
		v.Next = time.Unix(0, due).UTC().Format(time.RFC3339)
	}
	if unresolved.Valid && unresolved.Int64 <= reviewNow().UnixMilli()-a.Retention.Unresolved*dayMillis {
		return nil
	}
	if v.Status != "approved" || (v.Delivery != "exhausted" && v.Delivery != "suspended") {
		return nil
	}
	if json.Unmarshal(frozen.Bytes, &frozen.Envelope) != nil || frozen.Envelope.ConnectionID != v.Connection || frozen.Envelope.Destination != target || !frozen.current(a, d) {
		v.Changed = true
		return nil
	}
	if unresolved.Valid && len(frozen.Envelope.Files) > 0 && unresolved.Int64 <= reviewNow().UnixMilli()-s.unresolvedFileMillis {
		return nil
	}
	// Bind to the retry cycle so a second exhaustion cannot revive a spent form.
	mac := hmac.New(sha256.New, secret)
	json.NewEncoder(mac).Encode([]any{"retry", r.Header.Get(d.Access.AssertionHeader()), v.ID, frozen.Hash, cycle})
	v.CSRF = hex.EncodeToString(mac.Sum(nil))
	return nil
}

func resumeDelivery(v *webui.Operation, w http.ResponseWriter, r *http.Request, tx *sql.Tx, p catalog.Principal) {
	if v.CSRF == "" || !hmac.Equal([]byte(r.PostForm.Get("csrf")), []byte(v.CSRF)) {
		http.Error(w, "forbidden", 403)
		return
	}
	ctx := r.Context()
	// Only the retry budget changes. Keep the approved outbox bytes and key.
	_, err := tx.ExecContext(ctx, `UPDATE outbox SET retry_cycle=retry_cycle+1,delivery_status='queued',attempts=0,next_attempt_at=0,lease_until=0 WHERE action_id=? AND revision=?`, v.ID, v.Revision)
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO audit(action_id,revision,event,at,issuer,subject) VALUES(?,?,'resumed',?,?,?)`, v.ID, v.Revision, reviewNow().UnixMilli(), p.Issuer, p.Subject)
	}
	if err != nil || tx.Commit() != nil {
		http.Error(w, "retry unavailable", 500)
		return
	}
	http.Redirect(w, r, webui.HistoryPath+"/"+v.ID, http.StatusSeeOther)
}
