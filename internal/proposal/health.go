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
	var out string
	for _, m := range []struct {
		name  string
		value int64
	}{
		{"actions_pending", pending}, {"actions_approved", approved}, {"actions_rejected", rejected},
		{"webhook_attempts", attempts}, {"webhook_failures", failures}, {"outbox_pending", queued}, {"outbox_oldest_age_seconds", age},
	} {
		out += fmt.Sprintf("# TYPE awaitok_%[1]s gauge\nawaitok_%[1]s %[2]d\n", m.name, m.value)
	}
	return out, nil
}
