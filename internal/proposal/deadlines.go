package proposal

import (
	"awaitok/internal/catalog"
	"database/sql"
)

// Snapshot the connection policy at startup. Outstanding rounds keep their
// original deadline across restarts. A timeout only records an observation.
func configureDeadlines(tx *sql.Tx, d *catalog.Deployment) error {
	_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS result_timeouts(connection TEXT PRIMARY KEY,ms INTEGER NOT NULL);
 DELETE FROM result_timeouts;
 CREATE TRIGGER IF NOT EXISTS watch_result AFTER UPDATE OF completed_at ON actions
 WHEN NEW.completed_at IS NOT NULL AND NEW.status='approved' BEGIN
 INSERT OR IGNORE INTO result_deadlines(execution_id,due)
 SELECT x.execution_id,NEW.completed_at+t.ms FROM execution_rounds x JOIN result_timeouts t ON t.connection=NEW.connection_id
 WHERE x.action_id=NEW.id AND x.revision=NEW.current_revision AND x.outcome IS NULL;
 END;
 CREATE TRIGGER IF NOT EXISTS audit_overdue AFTER UPDATE OF alerted ON result_deadlines
 WHEN NEW.alerted=1 AND OLD.alerted=0 BEGIN
 INSERT INTO audit(action_id,revision,event,at,issuer,subject)
 SELECT action_id,revision,'execution_overdue',NEW.due,'','' FROM execution_rounds WHERE execution_id=NEW.execution_id;
 END;`)
	if err != nil {
		return err
	}
	for id, c := range d.Connections {
		if c.ResultTimeout > 0 {
			if _, err = tx.Exec("INSERT INTO result_timeouts VALUES(?,?)", id, c.ResultTimeout*1000); err != nil {
				return err
			}
		}
	}
	return nil
}

// Observe every outstanding result in this workflow in the same transaction
// as dispatch. The workflow_overdue trigger pauses it before we release work.
func observeWorkflowDeadlines(tx *sql.Tx, id string) (bool, error) {
	result, err := tx.Exec(`UPDATE result_deadlines SET alerted=1
 WHERE alerted=0 AND due<=? AND execution_id IN (
 SELECT x.execution_id FROM workflow_steps s JOIN execution_rounds x ON x.action_id=s.action_id
 WHERE s.workflow_id=? AND x.outcome IS NULL)`, reviewNow().UnixMilli(), id)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}
