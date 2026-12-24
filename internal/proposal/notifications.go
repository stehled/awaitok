package proposal

import (
	"awaitok/internal/activity"
	"awaitok/internal/catalog"
	"awaitok/internal/notify"
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// Use the original authenticated proposer and frozen Connection at enqueue
// and at dispatch. Never infer an agent identity from a delegated user.
const notificationScope = `(s.issuer='' OR (a.issuer=s.issuer AND a.subject=s.subject))
 AND (s.connections='null' OR a.connection_id IN (SELECT value FROM json_each(s.connections)))`

// Capture transitions in the same transaction, including bulk expiry and
// startup drift checks. Store only destination fingerprints, never URLs.
func (s *Store) ConfigureNotifications(d *catalog.Deployment) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`
 DROP TRIGGER IF EXISTS notify_created;
 DROP TRIGGER IF EXISTS notify_review;
 DROP TRIGGER IF EXISTS notify_delivery;
 DROP TRIGGER IF EXISTS notify_execution;
 DROP TRIGGER IF EXISTS notify_overdue;
 DROP TRIGGER IF EXISTS notify_soft_failure;
 DROP TABLE IF EXISTS subscriptions;
 CREATE TABLE subscriptions(
 name TEXT, target TEXT, type TEXT, event TEXT, editing INTEGER, creates INTEGER, issuer TEXT, subject TEXT, connections TEXT, PRIMARY KEY(type,event,name));
 CREATE TABLE IF NOT EXISTS discord_messages(
 action_id TEXT REFERENCES actions(id) ON DELETE CASCADE,name TEXT,target TEXT,message TEXT NOT NULL DEFAULT '',deleted INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(action_id,name));
 CREATE TABLE IF NOT EXISTS notification_sequences(
 action_id TEXT PRIMARY KEY REFERENCES actions(id) ON DELETE CASCADE, seq INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS notifications(
 action_id TEXT REFERENCES actions(id) ON DELETE CASCADE, seq INTEGER, name TEXT, target TEXT, event TEXT,
 attempts INTEGER NOT NULL DEFAULT 0, next_attempt_at INTEGER NOT NULL DEFAULT 0, lease_until INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(action_id,seq,name));
 CREATE INDEX IF NOT EXISTS notification_due ON notifications(name,next_attempt_at);
 `)
	if err != nil {
		return err
	}
	for name, n := range d.Notifications {
		events, target := n.Events, digest([]byte(n.URL))
		var owner catalog.Principal
		if n.Proposer != nil {
			owner = *n.Proposer
		}
		ids := slices.Clone(n.Connections)
		slices.Sort(ids)
		connections, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		if n.Proposer != nil || len(ids) > 0 {
			scope, err := json.Marshal([]any{"webhook", n.URL, owner, ids})
			if err != nil {
				return err
			}
			target = digest(scope)
		}
		if n.Provider == "discord" {
			target = digest([]byte("discord:" + n.Mode + ":" + n.URL))
		}
		if n.Mode == "update" {
			// Subscriptions trigger creation. Once created, refresh all public transitions.
			events = []string{"action.pending", "action.blocked", "action.approved", "action.rejected", "action.expired", "delivery.delivered", "delivery.exhausted", "delivery.suspended"}
			for _, event := range n.Events {
				if !slices.Contains(events, event) {
					events = append(events, event)
				}
			}
		}
		for _, kind := range n.Types {
			for _, event := range events {
				if _, err := tx.Exec("INSERT INTO subscriptions VALUES(?,?,?,?,?,?,?,?,?)", name, target, kind, event, n.Mode == "update", slices.Contains(n.Events, event), owner.Issuer, owner.Subject, string(connections)); err != nil {
					return err
				}
			}
		}
	}
	for _, transition := range []struct{ trigger, id, event string }{
		{"notify_overdue AFTER INSERT ON audit WHEN NEW.event='execution_overdue'", "NEW.action_id", "'execution.overdue'"},
		{"notify_soft_failure AFTER UPDATE OF outcome ON execution_rounds WHEN OLD.outcome IS NULL AND NEW.outcome='soft_fail'", "NEW.action_id", "'execution.soft_fail'"},
		{"notify_execution AFTER INSERT ON execution_results", "NEW.action_id", "'execution.'||NEW.outcome"},
		{"notify_created AFTER INSERT ON actions", "NEW.id", "'action.'||NEW.status"},
		{"notify_review AFTER UPDATE OF status ON actions WHEN OLD.status<>NEW.status", "NEW.id", "'action.'||NEW.status"},
		{"notify_delivery AFTER UPDATE OF delivery_status ON outbox WHEN OLD.delivery_status<>NEW.delivery_status", "NEW.action_id", "'delivery.'||NEW.delivery_status"},
	} {
		_, err = tx.Exec(`CREATE TRIGGER IF NOT EXISTS ` + transition.trigger + ` BEGIN
 INSERT INTO notification_sequences(action_id,seq)
 SELECT a.id,1 FROM actions a WHERE a.id=` + transition.id + `
 AND EXISTS(SELECT 1 FROM subscriptions s WHERE s.type=a.type AND ` + notificationScope + ` AND s.event=` + transition.event + `)
 ON CONFLICT(action_id) DO UPDATE SET seq=seq+1;
 INSERT OR IGNORE INTO discord_messages(action_id,name,target)
 SELECT a.id,s.name,s.target FROM actions a JOIN subscriptions s ON s.type=a.type
 WHERE a.id=` + transition.id + ` AND ` + notificationScope + ` AND s.event=` + transition.event + ` AND s.editing AND s.creates;
 -- Preserve any in-flight lease or scheduled retry while replacing its desired state.
 UPDATE notifications SET event=` + transition.event + `, seq=(SELECT seq FROM notification_sequences WHERE action_id=notifications.action_id)
 WHERE notifications.action_id=` + transition.id + ` AND EXISTS(
 SELECT 1 FROM actions a JOIN subscriptions s ON s.type=a.type
 WHERE a.id=notifications.action_id AND s.event=` + transition.event + ` AND s.editing AND s.name=notifications.name AND s.target=notifications.target);
 INSERT INTO notifications(action_id,seq,name,target,event)
 SELECT a.id,q.seq,s.name,s.target,s.event FROM actions a
 JOIN notification_sequences q ON q.action_id=a.id JOIN subscriptions s ON s.type=a.type
 WHERE a.id=` + transition.id + ` AND ` + notificationScope + ` AND s.event=` + transition.event + `
 AND (NOT s.editing OR (EXISTS (SELECT 1 FROM discord_messages m WHERE m.action_id=a.id AND m.name=s.name AND m.target=s.target AND NOT m.deleted)
 AND NOT EXISTS (SELECT 1 FROM notifications n WHERE n.action_id=a.id AND n.name=s.name AND n.target=s.target)));
 END;`)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Serialize work per destination. A stalled provider cannot block other
// providers or the executor. The deployment limits the number of workers.
func (s *Store) Notify(ctx context.Context, d *catalog.Deployment) error {
	ctx, cancel := context.WithCancel(ctx)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	failures := make(chan error, len(d.Notifications))
	for name, n := range d.Notifications {
		workers.Go(func() { failures <- activity.Run(func() error { return s.publish(ctx, d.Access.UI.Host, name, n) }) })
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-failures:
		return err
	}
}

type notificationJob struct {
	notify.Event
	id                int64
	message           string
	deleted           bool
	rateLimit         time.Duration
	sequence, attempt int
}

func (s *Store) publish(ctx context.Context, host, name string, n catalog.Notification) error {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		job, err := s.claimNotification(ctx, host, name, n)
		if err == sql.ErrNoRows {
			select {
			case <-ctx.Done():
				return nil
			case <-ticker.C:
				continue
			}
		}
		if err != nil {
			return err
		}
		if job.attempt == 0 {
			continue
		}
		attempt, cancel := context.WithTimeout(ctx, seconds(uint64(n.TimeoutSeconds)))
		var ok bool
		var after string
		if n.Provider == "discord" {
			result := notify.Discord(attempt, n.URL, job.Event, n.Templates[job.Event.Event], job.message)
			job.deleted = result.Deleted
			job.rateLimit = result.RateLimit
			ok, after = result.MessageID != "", result.RetryAfter
			if ok {
				job.message = result.MessageID
			}
		} else {
			ok, after = notify.Send(attempt, n.URL, job.Event, job.sequence)
		}
		cancel()
		if err := s.finishNotification(ctx, job, n, ok, time.Now().UnixNano(), after); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) claimNotification(ctx context.Context, host, name string, n catalog.Notification) (notificationJob, error) {
	var j notificationJob
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return j, err
	}
	defer tx.Rollback()
	now := time.Now().UnixNano()
	var expires, lease int64
	err = tx.QueryRowContext(ctx, `SELECT n.rowid,n.seq,n.event,a.id,a.type,a.expires_at,n.attempts,n.lease_until,coalesce(m.message,'')
 FROM notifications n JOIN actions a ON n.action_id=a.id
 JOIN subscriptions s ON s.name=n.name AND s.event=n.event AND s.type=a.type AND s.target=n.target
 LEFT JOIN discord_messages m ON m.action_id=n.action_id AND m.name=n.name AND m.target=n.target
 WHERE `+notificationScope+` AND n.name=?1 AND n.next_attempt_at<=?2 AND n.lease_until<=?2
 ORDER BY n.next_attempt_at,n.rowid LIMIT 1`, name, now).Scan(&j.id, &j.sequence, &j.Event.Event, &j.ActionID, &j.Type, &expires, &j.attempt, &lease, &j.message)
	if err != nil {
		return j, err
	}
	if lease != 0 || j.attempt >= n.MaxAttempts {
		// A previous process exited before recording an outcome.
		tx.Rollback()
		return notificationJob{}, s.finishNotification(ctx, j, n, false, lease, "")
	}
	until := deadline(now, seconds(uint64(n.TimeoutSeconds)))
	if _, err := tx.ExecContext(ctx, "UPDATE notifications SET attempts=attempts+1,lease_until=? WHERE rowid=?", until, j.id); err != nil {
		return j, err
	}
	j.attempt++
	j.ExpiresAt = time.UnixMilli(expires).UTC().Format(time.RFC3339Nano)
	j.ReviewURL = "https://" + host + "/actions/" + j.ActionID
	return j, tx.Commit()
}

func (s *Store) finishNotification(ctx context.Context, j notificationJob, n catalog.Notification, ok bool, start int64, after string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if (ok || j.deleted) && n.Mode == "update" {
		if _, err := tx.ExecContext(ctx, "UPDATE discord_messages SET message=?,deleted=? WHERE action_id=? AND name=(SELECT name FROM notifications WHERE rowid=?)", j.message, j.deleted, j.ActionID, j.id); err != nil {
			return err
		}
	}
	if j.deleted {
		activity.Log(slog.LevelWarn, "notification", "message_deleted", slog.String("action_id", j.ActionID))
		if _, err := tx.ExecContext(ctx, "DELETE FROM notifications WHERE rowid=?", j.id); err != nil {
			return err
		}
		return tx.Commit()
	}
	if ok || j.attempt >= n.MaxAttempts {
		if _, err := tx.ExecContext(ctx, "DELETE FROM notifications WHERE rowid=? AND seq=?", j.id, j.sequence); err != nil {
			return err
		}
		// A newer transition arrived during the request. Send it against the saved message.
		if _, err := tx.ExecContext(ctx, "UPDATE notifications SET lease_until=0,next_attempt_at=0,attempts=0 WHERE rowid=?", j.id); err != nil {
			return err
		}
		return tx.Commit()
	}
	due := retryAt(start, n.InitialBackoffSeconds, n.MaxBackoffSeconds, j.attempt, after)
	due = max(due, deadline(start, j.rateLimit))
	if _, err := tx.ExecContext(ctx, "UPDATE notifications SET lease_until=0,next_attempt_at=? WHERE rowid=?", due, j.id); err != nil {
		return err
	}
	return tx.Commit()
}
