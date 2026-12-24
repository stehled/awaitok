package proposal

import (
	"awaitok/internal/catalog"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"
)

// Results is served only on the opt-in executor listener.
func (s *Store) Results(d *catalog.Deployment) http.Handler {
	mux := http.NewServeMux()
	actions := actionsByType(d)
	mux.HandleFunc("POST /v1/results/{connection}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("connection")
		c := d.Connections[id]
		if c.ResultURL == "" || c.ExecutorAuth.Mode != "signature" {
			http.NotFound(w, r)
			return
		}
		verifier := c.ExecutorAuth.Verifier
		verifier.TargetURI = c.ResultURL
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		result, _, err := verifier.Verify(r)
		var outcome string
		if err != nil || result.ExecutionID == "" || result.Type != "awaitok.result.v1" || result.ConnectionID != id || len(result.Files) != 0 || json.Unmarshal(result.Payload, &outcome) != nil || (outcome != "failed" && outcome != "succeeded" && outcome != "soft_fail" && outcome != "hard_fail") {
			w.WriteHeader(401)
			return
		}
		ctx := r.Context()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		defer func() { _ = tx.Rollback() }()
		v, err := loadDetail(ctx, tx, result.ActionID)
		if err != nil || v.Status != "approved" || result.Revision != v.Revision || v.Envelope.ConnectionID != id || result.ConfigSHA256 != v.Envelope.ConfigSHA256 || !v.current(actions[v.Type], d) {
			http.NotFound(w, r)
			return
		}
		if outcome == "hard_fail" {
			outcome = "failed"
		}
		var prior sql.NullString
		var delivery string
		var attempts int
		err = tx.QueryRowContext(ctx, `SELECT r.outcome,o.delivery_status,o.attempts FROM execution_rounds r
        JOIN outbox o USING(action_id,revision) WHERE r.action_id=? AND r.revision=? AND r.execution_id=?`, v.ID, v.Revision, result.ExecutionID).Scan(&prior, &delivery, &attempts)
		switch {
		case err == sql.ErrNoRows:
			w.WriteHeader(409)
			return
		case err != nil:
			w.WriteHeader(503)
			return
		case prior.Valid:
			if prior.String != outcome {
				w.WriteHeader(409)
				return
			}
			w.WriteHeader(200)
			return
		case delivery != "delivered":
			w.WriteHeader(409)
			return
		}
		_, err = tx.ExecContext(ctx, "UPDATE execution_rounds SET outcome=? WHERE execution_id=?", outcome, result.ExecutionID)
		if err == nil {
			if outcome == "soft_fail" {
				err = s.retryExecution(ctx, tx, v, actions[v.Type], attempts)
			} else {
				_, err = tx.ExecContext(ctx, "INSERT INTO execution_results(action_id,revision,outcome) VALUES(?,?,?)", v.ID, v.Revision, outcome)
			}
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, "INSERT INTO audit(action_id,revision,event,at,issuer,subject) VALUES(?,?,?,?,?,?)", v.ID, v.Revision, "execution_"+outcome, time.Now().UnixMilli(), "executor:"+id, c.ExecutorAuth.Fingerprint)
		}
		if err != nil || tx.Commit() != nil {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(201)
	})
	return mux
}

// Only an authenticated assertion that no effect occurred may reopen
// delivery. Never reset the transport budget or extend the unresolved window.
func (s *Store) retryExecution(ctx context.Context, tx *sql.Tx, v detail, a catalog.Action, attempts int) error {
	_, err := tx.ExecContext(ctx, "UPDATE actions SET completed_at=NULL,unresolved_at=coalesce(unresolved_at,?) WHERE id=?", reviewNow().UnixMilli(), v.ID)
	if err != nil {
		return err
	}
	state := "exhausted"
	var due int64
	if attempts < a.MaxAttempts {
		state, due, err = s.limitRetry(ctx, tx, v, "retrying", nextAttempt(time.Now().UnixNano(), a, attempts, ""))
		if err != nil {
			return err
		}
	}
	for _, file := range v.Envelope.Files {
		var present bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM uploads WHERE action_id=? AND id=? AND sha=?)", v.ID, file.ID, file.SHA256).Scan(&present); err != nil {
			return err
		}
		if !present {
			state, due = "unknown", 0
			break
		}
	}
	_, err = tx.ExecContext(ctx, "UPDATE outbox SET delivery_status=?,next_attempt_at=? WHERE action_id=? AND revision=?", state, due, v.ID, v.Revision)
	return err
}
