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

func (s workflowStep) needsCheckpoint() bool {
	return s.Checkpoint == "always" || s.Checkpoint == "after_resolution" && len(s.Bindings) > 0
}

func (f *workflow) addCheckpoint(ctx context.Context, tx *sql.Tx, p catalog.Principal, st workflowStep) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO reviewer_checkpoints(action_id,proposed) VALUES(?,?)", st.View.ID, st.Checkpoint); err != nil {
		return err
	}
	if err := setCheckpoint(ctx, tx, st, "always"); err != nil {
		return err
	}
	return f.revise(ctx, tx, p, "checkpoint_added · "+st.Name)
}

// removableCheckpoint reports whether a reviewer added the checkpoint and the
// current policy does not require it anyway.
func (s workflowStep) removableCheckpoint(a catalog.Action) bool {
	return s.ProposedCheckpoint != "" && a.Checkpoint(s.ProposedCheckpoint) != s.Checkpoint
}

func (f *workflow) removeCheckpoint(ctx context.Context, tx *sql.Tx, p catalog.Principal, st workflowStep, a catalog.Action) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM reviewer_checkpoints WHERE action_id=?", st.View.ID); err != nil {
		return err
	}
	if err := setCheckpoint(ctx, tx, st, a.Checkpoint(st.ProposedCheckpoint)); err != nil {
		return err
	}
	return f.revise(ctx, tx, p, "checkpoint_removed · "+st.Name)
}

func setCheckpoint(ctx context.Context, tx *sql.Tx, st workflowStep, mode string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO workflow_checkpoints(action_id,mode) VALUES(?,?)
 ON CONFLICT(action_id) DO UPDATE SET mode=excluded.mode`, st.View.ID, mode)
	return err
}

func (f workflow) expiredCheckpoint() bool {
	now := reviewNow().UnixMilli()
	for _, s := range f.Steps {
		if s.State == "checkpoint" && s.Due <= now {
			return true
		}
	}
	return false
}

// Only approval, resume, startup and authenticated result processing call
// advance. Each caller owns the same transaction as the triggering event.
func (f *workflow) advance(ctx context.Context, tx *sql.Tx, d *catalog.Deployment) error {
	if f.Status != "running" {
		return nil
	}
	if f.expiredCheckpoint() {
		return f.finish(tx, catalog.Principal{}, "stopped")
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
			if st.needsCheckpoint() {
				due := reviewNow().UnixMilli() + int64(actionsByType(d)[v.Type].ApprovalTTLSeconds)*1000
				if _, err := tx.Exec("UPDATE workflow_checkpoints SET due=?,digest=? WHERE action_id=?", due, v.Hash, v.ID); err != nil {
					return err
				}
				if err := f.record(tx, catalog.Principal{}, "checkpoint_requested · "+st.Name); err != nil {
					return err
				}
				continue
			}
			if err := recordDecision(ctx, tx, f.Approver, v, reviewNow().UnixMilli(), "approved"); err != nil {
				return err
			}
		}
	}
	return nil
}

// Recheck the approved plan, permissions and deadlines in the same transaction
// as dispatch. advance skips materialized checkpoints, including this one.
func (f *workflow) releaseCheckpoint(ctx context.Context, tx *sql.Tx, d *catalog.Deployment, p catalog.Principal, st workflowStep) error {
	if err := f.advance(ctx, tx, d); err != nil {
		return err
	}
	var status string
	if err := tx.QueryRow("SELECT status FROM workflows WHERE id=?", f.ID).Scan(&status); err != nil {
		return err
	}
	if status != "running" {
		return nil
	} // Commit an observed pause or expiry.
	now := reviewNow().UnixMilli()
	if now >= st.Due {
		return f.finish(tx, catalog.Principal{}, "stopped")
	}
	if err := recordDecision(ctx, tx, p, st.View, now, "approved"); err != nil {
		return err
	}
	return f.record(tx, p, "checkpoint_approved · "+st.Name)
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
	defer func() { _ = tx.Rollback() }()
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
