package proposal

import (
	"awaitok/internal/catalog"
	"context"
	"database/sql"
	"time"
)

const dayMillis = 86400000

func migrateRetention(tx *sql.Tx) error {
	_, err := tx.Exec(`
 ALTER TABLE actions ADD COLUMN unresolved_at INTEGER;
 ALTER TABLE actions ADD COLUMN completed_at INTEGER;
 ALTER TABLE actions ADD COLUMN purged INTEGER NOT NULL DEFAULT 0;
 UPDATE actions SET completed_at=expires_at WHERE status='expired';
 UPDATE actions SET completed_at=(SELECT max(at) FROM audit e WHERE e.action_id=actions.id AND e.event='rejected') WHERE status='rejected';
 CREATE TRIGGER expire_completion AFTER UPDATE OF status ON actions WHEN NEW.status='expired' BEGIN
 UPDATE actions SET completed_at=NEW.expires_at WHERE id=NEW.id;
 END;
 CREATE TRIGGER reject_completion AFTER INSERT ON audit WHEN NEW.event='rejected' BEGIN
 UPDATE actions SET completed_at=NEW.at WHERE id=NEW.action_id;
 END;
 CREATE TABLE approval_hashes(action_id TEXT PRIMARY KEY REFERENCES actions(id),hash TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS decisions(action_id TEXT,hash TEXT);
 INSERT INTO approval_hashes SELECT action_id,hash FROM decisions;
 DROP TABLE decisions;
 ALTER TABLE outbox ADD COLUMN retry_cycle INTEGER NOT NULL DEFAULT 0;
 CREATE INDEX requests_action ON proposal_requests(action_id);
 PRAGMA user_version=4;`)
	if err != nil {
		return err
	}
	// Older releases did not record acknowledgment or first suspension time.
	// Start conservative windows at upgrade for these jobs.
	now := reviewNow().UnixMilli()
	if _, err := tx.Exec(`UPDATE actions SET completed_at=? WHERE id IN (SELECT action_id FROM outbox WHERE delivery_status='delivered')`, now); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE actions SET unresolved_at=? WHERE id IN (SELECT action_id FROM outbox WHERE delivery_status IN ('suspended','exhausted'))`, now); err != nil {
		return err
	}
	var legacy bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='unbound_outbox')").Scan(&legacy); err != nil {
		return err
	}
	if legacy {
		_, err = tx.Exec("UPDATE actions SET unresolved_at=? WHERE id IN (SELECT action_id FROM unbound_outbox)", now)
	}
	return err
}

// Acknowledgment starts ordinary retention. A resume never restarts the
// unresolved clock. Record both transitions inside the outbox transaction.
func deliveryClock(ctx context.Context, tx *sql.Tx, id, state string) error {
	var q string
	switch state {
	case "delivered":
		q = "UPDATE actions SET completed_at=? WHERE id=?"
	case "suspended", "exhausted":
		q = "UPDATE actions SET unresolved_at=coalesce(unresolved_at,?) WHERE id=?"
	default:
		return nil
	}
	_, err := tx.ExecContext(ctx, q, reviewNow().UnixMilli(), id)
	return err
}

// Include retired types using global settings. Rebuild before serving so
// changes apply to existing actions without changing their approval hashes.
func (s *Store) ConfigureRetention(d *catalog.Deployment) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS retention(type TEXT PRIMARY KEY,payload INTEGER,audit_ms INTEGER,replay INTEGER,unresolved INTEGER);
 DELETE FROM retention;`); err != nil {
		return err
	}
	if err := configureDeadlines(tx, d); err != nil {
		return err
	}
	defaults := d.Retention
	deliveredMillis := d.Files.Retention.Delivered * 1000
	if deliveredMillis == 0 {
		deliveredMillis = dayMillis
	}
	if _, err := tx.Exec("INSERT INTO retention SELECT DISTINCT type,?,?,?,? FROM actions", defaults.Payload*dayMillis, defaults.Audit*dayMillis, defaults.Idempotency*dayMillis, defaults.Unresolved*dayMillis); err != nil {
		return err
	}
	for _, a := range d.Actions {
		p := a.Retention
		if _, err := tx.Exec("INSERT OR REPLACE INTO retention VALUES(?,?,?,?,?)", a.Type, p.Payload*dayMillis, p.Audit*dayMillis, p.Idempotency*dayMillis, p.Unresolved*dayMillis); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.storage.minFree = d.Files.MinFree
	s.storage.quota = d.Files.Storage
	s.deliveredFileMillis = deliveredMillis
	s.unresolvedFileMillis = d.Files.Retention.Unresolved * 1000
	if s.unresolvedFileMillis == 0 {
		s.unresolvedFileMillis = 7 * dayMillis
	}
	return nil
}

// Sweep small batches independently of reads and replays.
func (s *Store) Retain(ctx context.Context) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := s.cleanup(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}

// End retries only when the approved revision requires the deleted files.
// An edited revision can have no files while the original still owns uploads.
func (s *Store) expireUnresolvedFiles(ctx context.Context, tx *sql.Tx, now int64) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT u.action_id FROM action_files u
 JOIN actions a ON a.id=u.action_id
 LEFT JOIN outbox o ON o.action_id=a.id AND o.revision=a.current_revision
 WHERE a.completed_at IS NULL AND a.unresolved_at<=? AND coalesce(o.lease_until,0)=0
 LIMIT 16`, now-s.unresolvedFileMillis)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET delivery_status='unknown',next_attempt_at=0
 WHERE action_id=? AND lease_until=0 AND CASE WHEN json_valid(CAST(envelope AS TEXT)) THEN json_array_length(CAST(envelope AS TEXT),'$.files')>0 ELSE 1 END`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM file_grants WHERE action_id=?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM action_files WHERE action_id=?", id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) cleanup(ctx context.Context) error {
	if err := s.expireMetadata(ctx); err != nil {
		return err
	}
	s.drainDeletes(ctx)
	return nil
}

func (s *Store) expireMetadata(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Stopped workflows never re-enter claim, so their abandoned leases
	// must expire here. Lease timestamps are transport time in nanoseconds.
	if _, err := tx.ExecContext(ctx, `UPDATE outbox SET lease_until=0
 WHERE rowid IN (SELECT o.rowid FROM outbox o JOIN workflow_steps s ON s.action_id=o.action_id
 JOIN workflows w ON w.id=s.workflow_id
 WHERE o.lease_until>0 AND o.lease_until<=? AND w.status='stopped' LIMIT 64)`, time.Now().UnixNano()); err != nil {
		return err
	}
	now := reviewNow().UnixMilli()
	for _, q := range []string{
		`UPDATE workflows SET status='expired',ended=expires WHERE status='pending' AND expires<=?`,
		`UPDATE workflows SET status='stopped',ended=?1 WHERE status IN ('running','paused') AND EXISTS (
 SELECT 1 FROM workflow_steps s JOIN workflow_checkpoints c USING(action_id) JOIN actions a ON a.id=s.action_id
 WHERE s.workflow_id=workflows.id AND a.status='waiting' AND c.due<=?1)`,
		`UPDATE workflows SET status='stopped',ended=?1 WHERE status='paused' AND paused_at<=?1-
 (SELECT min(r.unresolved) FROM workflow_steps s JOIN actions a ON a.id=s.action_id JOIN retention r USING(type) WHERE s.workflow_id=workflows.id)`,
		`UPDATE workflows SET replay_until=ended+(SELECT min(r.replay) FROM workflow_steps s JOIN actions a ON a.id=s.action_id JOIN retention r USING(type) WHERE s.workflow_id=workflows.id),
 audit_until=ended+(SELECT min(r.audit_ms) FROM workflow_steps s JOIN actions a ON a.id=s.action_id JOIN retention r USING(type) WHERE s.workflow_id=workflows.id)
 WHERE ended<=? AND replay_until IS NULL`,
		`UPDATE workflows SET request_id=NULL WHERE request_id IS NOT NULL AND replay_until<=?`,
		`DELETE FROM workflow_events WHERE workflow_id IN (SELECT id FROM workflows WHERE audit_until<=?)`,
		`UPDATE workflows SET audit_until=NULL,approver_subject='',approver_issuer='' WHERE audit_until<=?`,
		`UPDATE result_deadlines SET alerted=1 WHERE execution_id IN
 (SELECT execution_id FROM result_deadlines WHERE alerted=0 AND due<=? ORDER BY due LIMIT 64)`,
		`DELETE FROM download_nonces WHERE expires<=?/1000`,
		`DELETE FROM file_grants WHERE expires<=?/1000`,
		`DELETE FROM result_grants WHERE expires<=?/1000`,
		`DELETE FROM uploads WHERE id IN (SELECT id FROM uploads WHERE action_id IS NULL AND expires<=?/1000 AND NOT EXISTS(SELECT 1 FROM generated_files WHERE file_id=uploads.id) LIMIT 16)`,
		`UPDATE actions SET status='expired' WHERE id IN (SELECT id FROM actions WHERE status IN ('pending','blocked') AND expires_at<=? LIMIT 64)`,
		`DELETE FROM audit WHERE id IN (SELECT e.id FROM audit e JOIN actions a ON a.id=e.action_id JOIN retention USING(type) WHERE at<=?-audit_ms LIMIT 64)`,
		`DELETE FROM delivery_attempts WHERE id IN (SELECT e.id FROM delivery_attempts e JOIN actions a ON a.id=e.action_id JOIN retention USING(type) WHERE started<=?-audit_ms AND (code IS NOT NULL OR NOT EXISTS(SELECT 1 FROM outbox o WHERE o.action_id=a.id AND o.lease_until<>0)) LIMIT 64)`,
		`DELETE FROM proposal_requests WHERE action_id IN (SELECT action_id FROM proposal_requests p JOIN actions a ON action_id=a.id JOIN retention w ON w.type=a.type WHERE completed_at<=?-w.replay LIMIT 64)`,
	} {
		if _, err := tx.ExecContext(ctx, q, now); err != nil {
			return err
		}
	}
	// Include terminal actions retained by previous versions.
	if _, err := tx.ExecContext(ctx, `DELETE FROM action_files WHERE action_id IN (
 SELECT DISTINCT u.action_id FROM action_files u JOIN actions a ON a.id=u.action_id
 WHERE a.status IN ('expired','rejected') LIMIT 64)`); err != nil {
		return err
	}
	if err := s.expireUnresolvedFiles(ctx, tx, now); err != nil {
		return err
	}
	// Generated outputs start their own window when the result is accepted.
	// Input grants only protect input files. Payload purge still caps both.
	if _, err := tx.ExecContext(ctx, `DELETE FROM generated_files WHERE output=1 AND action_id IN (
 SELECT DISTINCT g.action_id FROM generated_files g JOIN output_manifests m USING(file_id)
 WHERE g.output=1 AND m.sealed_at<=? LIMIT 16)`, now-s.deliveredFileMillis); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM action_files WHERE output=0 AND action_id IN (
 SELECT DISTINCT u.action_id FROM action_files u JOIN actions a ON a.id=u.action_id
 WHERE u.output=0 AND a.delivery_state='delivered' AND a.completed_at<=?
 AND NOT EXISTS (SELECT 1 FROM file_grants g WHERE g.action_id=u.action_id)
 LIMIT 16)`, now-s.deliveredFileMillis); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT a.id,unresolved FROM actions a JOIN retention USING(type) LEFT JOIN outbox o ON a.id=o.action_id
 WHERE a.purged=0 AND coalesce(o.lease_until,0)=0 AND
 (a.completed_at<=?1-payload OR (a.completed_at IS NULL AND a.unresolved_at<=?1-unresolved)) LIMIT 64`, now)
	if err != nil {
		return err
	}
	ids := map[string]int64{}
	for rows.Next() {
		var id string
		var window int64
		if err := rows.Scan(&id, &window); err != nil {
			rows.Close()
			return err
		}
		ids[id] = window
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return tx.Commit()
	}
	var legacy bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='unbound_outbox')").Scan(&legacy); err != nil {
		return err
	}
	for id, window := range ids {
		if _, err := tx.ExecContext(ctx, "DELETE FROM action_files WHERE action_id=?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM file_grants WHERE action_id=?", id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM execution_rounds WHERE action_id=?", id); err != nil {
			return err
		}
		if legacy {
			if _, err := tx.ExecContext(ctx, "DELETE FROM unbound_outbox WHERE action_id=?", id); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE outbox SET envelope=x'',next_attempt_at=0,
 delivery_status=CASE WHEN delivery_status='delivered' THEN 'delivered' ELSE 'unknown' END WHERE action_id=?`, id); err != nil {
			return err
		}
		// Keep the frozen account binding and fingerprints for history authorization.
		if _, err := tx.ExecContext(ctx, `UPDATE revisions SET envelope=CAST(json_remove(CAST(envelope AS TEXT),'$.payload','$.files') AS BLOB) WHERE action_id=?`, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE actions SET purged=1,completed_at=coalesce(completed_at,unresolved_at+?) WHERE id=?`, window, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
