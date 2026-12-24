package proposal

import (
	"awaitok/internal/catalog"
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
		if err != nil || result.Type != "awaitok.result.v1" || result.ConnectionID != id || len(result.Files) != 0 || json.Unmarshal(result.Payload, &outcome) != nil || (outcome != "failed" && outcome != "succeeded") {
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
		var delivery string
		if err = tx.QueryRowContext(ctx, "SELECT delivery_status FROM outbox WHERE action_id=? AND revision=?", v.ID, v.Revision).Scan(&delivery); err != nil || delivery != "delivered" {
			w.WriteHeader(409)
			return
		}
		var prior string
		err = tx.QueryRowContext(ctx, "SELECT outcome FROM execution_results WHERE action_id=?", v.ID).Scan(&prior)
		if err == nil {
			if prior != outcome {
				w.WriteHeader(409)
				return
			}
			w.WriteHeader(200)
			return
		}
		if err != sql.ErrNoRows {
			w.WriteHeader(503)
			return
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO execution_results(action_id,revision,outcome) VALUES(?,?,?)", v.ID, v.Revision, outcome)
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
