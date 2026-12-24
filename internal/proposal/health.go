package proposal

import (
	"context"
	"fmt"
	"time"
)

// Check the actual database, including access to the outbox schema.
func (s *Store) Ready(ctx context.Context) error {
	var n int
	return s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM outbox)").Scan(&n)
}

// These are gauges over retained records. Retention and redelivery can decrease them.
func (s *Store) Metrics(ctx context.Context) (string, error) {
	var pending, approved, rejected, attempts, failures, queued, age int64
	err := s.db.QueryRowContext(ctx, `
 SELECT (SELECT count(*) FROM actions WHERE status='pending' AND expires_at>?1),
 (SELECT count(*) FROM actions WHERE status='approved'),
 (SELECT count(*) FROM actions WHERE status='rejected'),
 (SELECT count(*) FROM delivery_attempts),
 (SELECT count(*) FROM delivery_attempts WHERE code NOT IN (200,201)),
 count(*), max(0,coalesce((?1-min(approval.at))/1000,0))
 FROM outbox o LEFT JOIN audit approval
 ON approval.action_id=o.action_id AND approval.revision=o.revision AND approval.event='approved'
 WHERE o.delivery_status IN ('queued','retrying')`, time.Now().UnixMilli()).Scan(&pending, &approved, &rejected, &attempts, &failures, &queued, &age)
	if err != nil {
		return "", err
	}
	var overdue int64
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM result_deadlines WHERE alerted=1").Scan(&overdue); err != nil {
		return "", err
	}
	var files, stored, reserved, deletes, retries int64
	err = s.db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE sha!=''),coalesce(sum(size) FILTER(WHERE sha!=''),0),
 coalesce(sum(size) FILTER(WHERE sha=''),0),(SELECT count(*) FROM pending_file_deletes),
 (SELECT count(*) FROM pending_file_deletes WHERE attempts>0) FROM uploads`).Scan(&files, &stored, &reserved, &deletes, &retries)
	if err != nil {
		return "", err
	}
	free, err := s.blobs.AvailableBytes()
	if err != nil {
		free = -1
	}
	var out string
	for _, m := range []struct {
		name  string
		value int64
	}{
		{"executions_overdue", overdue},
		{"files_min_free_bytes", s.storage.minFree}, {"files_quota_bytes", s.storage.quota},
		{"files_stored", files}, {"files_stored_bytes", stored}, {"files_reserved_bytes", reserved},
		{"files_pending_deletes", deletes}, {"files_retrying_deletes", retries}, {"files_available_bytes", free},
		{"actions_pending", pending}, {"actions_approved", approved}, {"actions_rejected", rejected},
		{"webhook_attempts", attempts}, {"webhook_failures", failures}, {"outbox_pending", queued}, {"outbox_oldest_age_seconds", age},
	} {
		out += fmt.Sprintf("# TYPE awaitok_%[1]s gauge\nawaitok_%[1]s %[2]d\n", m.name, m.value)
	}
	return out + s.storageCounters(), nil
}
