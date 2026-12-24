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

func (s *Store) operations(mux *http.ServeMux, d *catalog.Deployment, verify Verify, secret []byte, pages *webui.Renderer) {
	for _, route := range []struct{ path, permission, list, detail string }{
		{"/history", "history", webui.HistoryPage, webui.HistoryDetailPage},
		{"/delivery", "retry", webui.DeliveriesPage, webui.DeliveryDetailPage},
	} {
		path, permission := route.path, route.permission
		handler := func(w http.ResponseWriter, r *http.Request) {
			p, err := verify(r)
			if err != nil {
				http.Error(w, "unauthorized", 401)
				return
			}
			grants := grantedActions(d, p, permission)
			if len(grants) == 0 {
				http.Error(w, "forbidden", 403)
				return
			}
			if r.Method == http.MethodPost && (r.Header.Get("Origin") != d.Access.ReviewOrigin() || r.URL.RawQuery != "" || r.ParseForm() != nil || len(r.PostForm) != 1 || len(r.PostForm["csrf"]) != 1) {
				http.Error(w, "forbidden", 403)
				return
			}
			if r.PathValue("id") == "" {
				s.renderList(w, r, pages, route.list, grants, false)
				return
			}
			ctx := r.Context()
			tx, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				http.Error(w, "unavailable", 500)
				return
			}
			defer tx.Rollback()
			id := r.PathValue("id")
			list, err := operationList(ctx, tx, grants, id, permission)
			if err != nil {
				http.Error(w, "unavailable", 500)
				return
			}
			if len(list) == 0 {
				http.Error(w, "forbidden", 403)
				return
			}
			v := list[0]
			v.CanReadFiles = canRead(d, p, v.Type, v.Connection)
			if permission == "history" {
				if err := loadHistory(&v, ctx, tx); err != nil {
					http.Error(w, "unavailable", 500)
					return
				}
			}
			if v.Delivery != "" && r.Method != http.MethodPost {
				if err := loadAttempts(&v, ctx, tx); err != nil {
					http.Error(w, "unavailable", 500)
					return
				}
			}
			if permission == "retry" {
				a := grants[actionConnection{v.Type, v.Connection}]
				if err := s.prepareRetry(&v, r, tx, d, a, secret); err != nil {
					http.Error(w, "unavailable", 500)
					return
				}
				if r.Method == http.MethodPost {
					resumeDelivery(&v, w, r, tx, p)
					return
				}
			}
			tx.Rollback()
			pages.Render(w, route.detail, v)
		}
		mux.HandleFunc("GET "+path, handler)
		mux.HandleFunc("GET "+path+"/{id}", handler)
		if permission == "retry" {
			mux.HandleFunc("POST /delivery/{id}/retry", handler)
		}
	}
}

// Resolve permissions from the frozen Connection, never a request parameter.
func operationList(ctx context.Context, tx *sql.Tx, grants map[actionConnection]catalog.Action, id, permission string) ([]webui.Operation, error) {
	rows, err := tx.QueryContext(ctx, `SELECT a.id,a.type,`+reviewStatus+`,a.current_revision,a.purged,
 coalesce(json_extract(CAST(r.envelope AS TEXT),'$.connection_id'),''),
 coalesce(o.delivery_status,'')
 FROM actions a JOIN revisions r ON r.action_id=a.id AND r.revision=a.current_revision
 LEFT JOIN outbox o ON o.action_id=a.id AND o.revision=a.current_revision
 WHERE a.id=?2 AND (?3='history' OR o.action_id IS NOT NULL)
 ORDER BY a.rowid DESC`, reviewNow().UnixMilli(), id, permission)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []webui.Operation
	for rows.Next() {
		var v webui.Operation
		if err := rows.Scan(&v.ID, &v.Type, &v.Status, &v.Revision, &v.Purged, &v.Connection, &v.Delivery); err != nil {
			return nil, err
		}
		if _, ok := grants[actionConnection{v.Type, v.Connection}]; ok {
			list = append(list, v)
		}
	}
	return list, rows.Err()
}

func loadHistory(v *webui.Operation, ctx context.Context, tx *sql.Tx) error {
	if err := tx.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM uploads WHERE action_id=?)", v.ID).Scan(&v.FilesExpired); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.event,a.at,a.issuer,a.subject,a.revision,r.hash,r.envelope
 FROM audit a JOIN revisions r ON r.action_id=a.action_id AND r.revision=a.revision
 WHERE a.action_id=? ORDER BY a.id`, v.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e webui.AuditEvent
		var rev detail
		if err := rows.Scan(&e.Event, &e.At, &e.Issuer, &e.Subject, &e.Revision, &e.Hash, &rev.Bytes); err != nil {
			return err
		}
		if err := json.Unmarshal(rev.Bytes, &rev.Envelope); err != nil {
			return err
		}
		e.Files = rev.Envelope.Files
		e.Contract, e.Config, e.Payload = rev.Envelope.ContractSHA256, rev.Envelope.ConfigSHA256, string(rev.Envelope.Payload)
		v.Events = append(v.Events, e)
	}
	return rows.Err()
}

func loadAttempts(v *webui.Operation, ctx context.Context, tx *sql.Tx) error {
	if err := tx.QueryRowContext(ctx, "SELECT coalesce((SELECT outcome FROM execution_results WHERE action_id=?1 AND revision=?2),(SELECT 'overdue' FROM execution_rounds JOIN result_deadlines USING(execution_id) WHERE action_id=?1 AND revision=?2 AND alerted=1),'')", v.ID, v.Revision).Scan(&v.Execution); err != nil {
		return err
	}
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
	http.Redirect(w, r, "/delivery/"+v.ID, http.StatusSeeOther)
}
