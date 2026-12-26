package proposal

import (
	"awaitok/internal/catalog"
	"context"
	"database/sql"
	"errors"
)

func (f workflow) blocked() bool {
	for _, step := range f.Steps {
		switch step.State {
		case "invalid_input", "overdue", "failed", "exhausted", "unknown", "suspended":
			return true
		}
	}
	return false
}

// A reviewer who resumes a workflow does not replace the original approver.
func (f *workflow) run(ctx context.Context, tx *sql.Tx, d *catalog.Deployment, actor catalog.Principal) error {
	event := "resumed"
	switch f.Status {
	case "pending":
		f.Approver = actor
		event = "approved"
	case "paused":
	default:
		return errors.New("workflow is not pending or paused")
	}
	if _, err := tx.ExecContext(ctx, "UPDATE workflows SET status='running',approver_issuer=?,approver_subject=? WHERE id=?", f.Approver.Issuer, f.Approver.Subject, f.ID); err != nil {
		return err
	}
	f.Status = "running"
	if err := f.record(tx, actor, event); err != nil {
		return err
	}
	return f.advance(ctx, tx, d)
}

// Only approval, resume, startup and authenticated result processing call
// advance. Each caller owns the same transaction as the triggering event.
func (f *workflow) advance(ctx context.Context, tx *sql.Tx, d *catalog.Deployment) error {
	if f.Status != "running" {
		return nil
	}
	if overdue, err := observeWorkflowDeadlines(tx, f.ID); err != nil || overdue {
		return err
	}
	var approved string
	if err := tx.QueryRow("SELECT digest FROM workflow_events WHERE workflow_id=? AND event='approved'", f.ID).Scan(&approved); err != nil {
		return err
	}
	if f.hash() != approved || f.blocked() || !f.current(d) || !f.allowed(d, f.Approver, "approve") {
		_, err := tx.Exec("UPDATE workflows SET status='paused' WHERE id=?", f.ID)
		return err
	}
	done := map[string]bool{}
	for _, st := range f.Steps {
		if st.State == "executed" {
			done[st.Name] = true
		}
	}
	if len(done) == len(f.Steps) {
		return f.finish(tx, catalog.Principal{}, "succeeded")
	}
	for _, st := range f.Steps {
		if st.State != "waiting" {
			continue
		}
		ready := true
		for _, id := range st.Parents {
			ready = ready && done[id]
		}
		if ready {
			v := st.View
			if len(st.Bindings) > 0 {
				if _, err := tx.Exec("SAVEPOINT resolve_step"); err != nil {
					return err
				}
				var err error
				v, err = f.resolve(ctx, tx, d, st)
				if errors.Is(err, errResolution) {
					if _, err = tx.Exec("ROLLBACK TO resolve_step; RELEASE resolve_step"); err != nil {
						return err
					}
					if _, err = tx.Exec("UPDATE workflow_bindings SET error=? WHERE action_id=?", errResolution.Error(), st.View.ID); err != nil {
						return err
					}
					_, err = tx.Exec("UPDATE workflows SET status='paused' WHERE id=?", f.ID)
					return err
				}
				if err != nil {
					return err
				}
				if _, err = tx.Exec("RELEASE resolve_step"); err != nil {
					return err
				}
			}
			if err := recordDecision(ctx, tx, f.Approver, v, reviewNow().UnixMilli(), "approved"); err != nil {
				return err
			}
		}
	}
	return nil
}

func advanceResult(ctx context.Context, tx *sql.Tx, d *catalog.Deployment, actionID string) error {
	var id string
	err := tx.QueryRow("SELECT workflow_id FROM workflow_steps WHERE action_id=?", actionID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	f, err := loadWorkflow(ctx, tx, id)
	if err != nil {
		return err
	}
	if f.Status == "stopped" {
		// A late success has now sealed its files. No consumer will run.
		_, err = tx.ExecContext(ctx, `DELETE FROM uploads WHERE action_id IS NULL AND id IN (
 SELECT f.file_id FROM output_files f JOIN execution_outputs x USING(execution_id) WHERE x.action_id=?)`, actionID)
		return err
	}
	return f.advance(ctx, tx, d)
}

func (s *Store) reconcileWorkflows(d *catalog.Deployment) error {
	rows, err := s.db.Query("SELECT id FROM workflows WHERE status IN ('pending','running')")
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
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
		if err := s.reconcileWorkflow(d, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) reconcileWorkflow(d *catalog.Deployment, id string) error {
	ctx := context.Background()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	f, err := loadWorkflow(ctx, tx, id)
	if err != nil {
		return err
	}
	if f.Status == "pending" && !f.current(d) {
		err = f.finish(tx, catalog.Principal{}, "stopped")
	} else {
		err = f.advance(ctx, tx, d)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}
