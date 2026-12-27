package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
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
		if c.ResultURL == "" {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		var result webhook.Envelope
		var outcome, message, tokenHash string
		var output json.RawMessage
		var upload *webhook.OutputUpload
		actor := c.ExecutorAuth.Fingerprint
		switch c.ExecutorAuth.Mode {
		case "signature":
			verifier := c.ExecutorAuth.Verifier
			verifier.TargetURI = c.ResultURL
			signed, _, err := verifier.Verify(r)
			if err != nil || signed.ExecutionID == "" || signed.Type != "awaitok.result.v1" || signed.ConnectionID != id || len(signed.Files) != 0 || signed.ResultAccess.Token != "" {
				w.WriteHeader(401)
				return
			}
			// A bare string reports the outcome alone.
			if json.Unmarshal(signed.Payload, &outcome) != nil {
				outcome, message, output, upload = parseResult(signed.Payload)
			}
			if upload == nil && !webhook.ValidOutcome(outcome) {
				w.WriteHeader(401)
				return
			}
			result = signed
		case "bearer":
			if d.RequireSignedResults {
				w.WriteHeader(401)
				return
			}
			tokenHash = bearer(r, "akr_")
			if tokenHash == "" || len(r.Header.Values("AwaitOK-Execution-ID")) != 1 || r.URL.RequestURI() != "/v1/results/"+id || c.ResultURL != "https://"+r.Host+r.URL.RequestURI() || len(r.Header.Values("Signature"))+len(r.Header.Values("Signature-Input")) > 0 {
				w.WriteHeader(401)
				return
			}
			result.ConnectionID = id
			result.ExecutionID = r.Header.Get("AwaitOK-Execution-ID")
			raw, err := io.ReadAll(r.Body)
			if err == nil {
				outcome, message, output, upload = parseResult(raw)
			}
			if r.Header.Get("Content-Type") != "application/json" || (upload == nil && !webhook.ValidOutcome(outcome)) {
				w.WriteHeader(400)
				return
			}
			actor = "bearer"
		default:
			http.NotFound(w, r)
			return
		}
		ctx := r.Context()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		defer func() { _ = tx.Rollback() }()
		if tokenHash != "" {
			// Resolve the approved action only from the scoped grant. A retry of
			// the same execution may have multiple unexpired transport grants.
			err = tx.QueryRowContext(ctx, `SELECT x.action_id,x.revision FROM result_grants g
 JOIN execution_rounds x USING(execution_id) JOIN actions a ON a.id=x.action_id
 WHERE g.token_hash=? AND g.execution_id=? AND g.expires>? AND a.connection_id=?`,
				tokenHash, result.ExecutionID, time.Now().Unix(), id).Scan(&result.ActionID, &result.Revision)
			if err == sql.ErrNoRows {
				w.WriteHeader(401)
				return
			}
			if err != nil {
				w.WriteHeader(503)
				return
			}
		}
		v, err := loadDetail(ctx, tx, result.ActionID)
		if err != nil || v.Status != "approved" || result.Revision != v.Revision || v.Envelope.ConnectionID != id || (tokenHash == "" && result.ConfigSHA256 != v.Envelope.ConfigSHA256) || !v.current(actions[v.Type], d) {
			http.NotFound(w, r)
			return
		}
		if outcome == "hard_fail" {
			outcome = "failed"
		}
		normalized, ok := normalizeOutput(actions[v.Type], v.Envelope.RequestedOutputs, outcome, output)
		if !ok {
			w.WriteHeader(400)
			return
		}
		var previous []byte
		var prior sql.NullString
		var delivery string
		var attempts int
		err = tx.QueryRowContext(ctx, `SELECT r.outcome,o.delivery_status,o.attempts,(SELECT data FROM execution_outputs WHERE execution_id=r.execution_id) FROM execution_rounds r
        JOIN outbox o USING(action_id,revision) WHERE r.action_id=? AND r.revision=? AND r.execution_id=?`, v.ID, v.Revision, result.ExecutionID).Scan(&prior, &delivery, &attempts, &previous)
		switch {
		case err == sql.ErrNoRows:
			w.WriteHeader(409)
			return
		case err != nil:
			w.WriteHeader(503)
			return
		case prior.Valid:
			if prior.String != outcome || !bytes.Equal(previous, normalized) {
				w.WriteHeader(409)
				return
			}
			w.WriteHeader(200)
			return
		case delivery != "delivered":
			w.WriteHeader(409)
			return
		}
		if upload != nil {
			result.RequestedOutputs = v.Envelope.RequestedOutputs
			s.reserveOutput(w, r, tx, d, actions[v.Type], result, *upload)
			return
		}
		if normalized != nil && !sealOutputs(tx, actions[v.Type], v.Envelope, result.ExecutionID, normalized) {
			w.WriteHeader(400)
			return
		}
		// Record a missed workflow deadline even if the late callback wins
		// the race with the sweep. Updating the outcome removes the deadline.
		_, err = tx.ExecContext(ctx, `UPDATE result_deadlines SET alerted=1
 WHERE execution_id=? AND alerted=0 AND due<=?
 AND EXISTS(SELECT 1 FROM workflow_steps WHERE action_id=?)`, result.ExecutionID, reviewNow().UnixMilli(), v.ID)
		if err != nil {
			w.WriteHeader(503)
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
		if err == nil && normalized != nil {
			_, err = tx.ExecContext(ctx, "INSERT INTO execution_outputs VALUES(?,?,?)", v.ID, result.ExecutionID, normalized)
		}
		var event sql.Result
		if err == nil {
			event, err = tx.ExecContext(ctx, "INSERT INTO audit(action_id,revision,event,at,issuer,subject) VALUES(?,?,?,?,?,?)", v.ID, v.Revision, "execution_"+outcome, time.Now().UnixMilli(), "executor:"+id, actor)
		}
		if err == nil && message != "" {
			var audit int64
			if audit, err = event.LastInsertId(); err == nil {
				_, err = tx.ExecContext(ctx, "INSERT INTO execution_messages(audit_id,execution_id,message) VALUES(?,?,?)", audit, result.ExecutionID, message)
			}
		}
		if err == nil {
			err = advanceResult(ctx, tx, d, v.ID)
		}
		if err != nil || tx.Commit() != nil {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(201)
	})
	return mux
}

func parseResult(raw []byte) (string, string, json.RawMessage, *webhook.OutputUpload) {
	var fields map[string]json.RawMessage
	var outcome, message string
	if catalog.CheckJSON(raw) != nil || json.Unmarshal(raw, &fields) != nil {
		return "", "", nil, nil
	}
	if len(fields) == 1 && fields["upload"] != nil {
		var upload webhook.OutputUpload
		dec := json.NewDecoder(bytes.NewReader(fields["upload"]))
		dec.DisallowUnknownFields()
		if dec.Decode(&upload) == nil && upload.Path != "" {
			return "", "", nil, &upload
		}
	}
	for k := range fields {
		if k != "outcome" && k != "message" && k != "output" {
			return "", "", nil, nil
		}
	}
	if json.Unmarshal(fields["outcome"], &outcome) != nil || fields["message"] != nil && json.Unmarshal(fields["message"], &message) != nil {
		return "", "", nil, nil
	}
	return outcome, webhook.ResultMessage(message), fields["output"], nil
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
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM action_files WHERE action_id=? AND output=0 AND id=? AND sha=?)", v.ID, file.ID, file.SHA256).Scan(&present); err != nil {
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
