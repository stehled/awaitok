package proposal

import (
	"awaitok/internal/activity"
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"
)

// Deliver runs once per process. Only approved revisions have an outbox row.
// Release the SQLite connection before doing any network I/O.
func (s *Store) Deliver(ctx, active context.Context, d *catalog.Deployment, signers map[string]webhook.Signer) error {
	return s.DeliverWithKeys(ctx, active, d, func(profile string) webhook.Signer { return signers[profile] })
}

// DeliverWithKeys obtains one immutable signing snapshot per attempt.
func (s *Store) DeliverWithKeys(ctx, active context.Context, d *catalog.Deployment, signer func(string) webhook.Signer) error {
	actions := actionsByType(d)
	transport := &http.Transport{DisableKeepAlives: true}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	gates := map[string]*destinationGate{}
	for _, c := range d.Connections {
		gates[c.Destination] = &destinationGate{policy: c.Delivery}
	}
	const maxWorkers = 32
	done := make(chan attemptResult, maxWorkers)
	running := map[string]bool{}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var failure error
	for {
		stopping := ctx.Err() != nil || failure != nil
		if stopping && len(running) == 0 {
			return failure
		}
		if !stopping && len(running) < maxWorkers {
			blocked := []string{}
			for url, g := range gates {
				if !g.ready(time.Now()) {
					blocked = append(blocked, url)
				}
			}
			blockedJSON, _ := json.Marshal(blocked)
			ids, _ := json.Marshal(running)
			v, attempt, err := s.claim(ctx, d, actions, string(blockedJSON), string(ids))
			switch {
			case err == sql.ErrNoRows:
			case err != nil:
				if ctx.Err() == nil {
					failure = err
				}
				continue
			case attempt == 0:
				continue
			default:
				c := d.Connections[v.Envelope.ConnectionID]
				running[v.ID] = true
				gates[c.Destination].active++
				go func() {
					r := attemptResult{target: c.Destination, id: v.ID}
					r.err = activity.Run(func() error {
						a := actions[v.Type]
						activity.Log(slog.LevelInfo, "delivery", "delivery_attempt", slog.String("action_id", v.ID), slog.Int64("revision", v.Revision), slog.Int("attempt", attempt))
						code, retry := s.send(active, client, v, c, signer(c.SignatureProfile), seconds(uint64(a.TimeoutSeconds)))
						r.ok = code == http.StatusOK || code == http.StatusCreated
						state := "delivered"
						var due int64
						if !r.ok {
							state = "exhausted"
							if attempt < a.MaxAttempts {
								state = "retrying"
								due = nextAttempt(time.Now().UnixNano(), a, attempt, retry)
							}
						}
						return s.finishAttempt(active, v, attempt, state, due, code)
					})
					done <- r
				}()
				continue
			}
		}
		select {
		case r := <-done:
			delete(running, r.id)
			gates[r.target].finish(time.Now(), r.ok)
			if r.err != nil && failure == nil {
				failure = r.err
			}
		case <-ticker.C:
		}
	}
}

type attemptResult struct {
	target, id string
	ok         bool
	err        error
}
type destinationGate struct {
	policy           catalog.DeliveryPolicy
	active, failures int
	until            time.Time
}

func (g *destinationGate) ready(now time.Time) bool {
	if !g.until.IsZero() {
		return !now.Before(g.until) && g.active == 0
	}
	return g.active < max(1, g.policy.Parallel)
}
func (g *destinationGate) finish(now time.Time, ok bool) {
	g.active--
	if g.policy.Failures == 0 || now.Before(g.until) {
		return
	}
	if ok {
		g.failures = 0
		g.until = time.Time{}
		return
	}
	g.failures++
	if g.failures >= g.policy.Failures {
		g.until = now.Add(time.Duration(g.policy.Cooldown) * time.Second)
	}
}

// Do not schedule a resumed attempt past its original retention boundary.
// Network leases run on real time even when tests advance the review clock.
func (s *Store) limitRetry(ctx context.Context, tx *sql.Tx, v detail, state string, due int64) (string, int64, error) {
	if state == "retrying" {
		var cutoff sql.NullInt64
		if err := tx.QueryRowContext(ctx, `SELECT unresolved_at+CASE WHEN ? THEN min(unresolved,?) ELSE unresolved END FROM actions JOIN retention USING(type) WHERE id=?`, len(v.Envelope.Files) > 0, s.unresolvedFileMillis, v.ID).Scan(&cutoff); err != nil {
			return "", 0, err
		}
		if cutoff.Valid && reviewNow().Add(time.Until(time.Unix(0, due))).UnixMilli() >= cutoff.Int64 {
			return "exhausted", 0, nil
		}
	}
	return state, due, nil
}

// An interrupted attempt keeps
// its NULL result so the operator can distinguish an unknown outcome.
func (s *Store) finishAttempt(ctx context.Context, v detail, attempt int, state string, due int64, code int) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	state, due, err = s.limitRetry(ctx, tx, v, state, due)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE outbox SET delivery_status=?,lease_until=0,next_attempt_at=? WHERE action_id=? AND revision=? AND attempts=?", state, due, v.ID, v.Revision, attempt); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE delivery_attempts SET code=? WHERE id=(SELECT max(id) FROM delivery_attempts WHERE action_id=? AND revision=?)", code, v.ID, v.Revision); err != nil {
		return err
	}
	if err := deliveryClock(ctx, tx, v.ID, state); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	level := slog.LevelInfo
	if state != "delivered" {
		level = slog.LevelWarn
	}
	activity.Log(level, "delivery", "delivery_result", slog.String("action_id", v.ID), slog.Int64("revision", v.Revision), slog.Int("attempt", attempt), slog.String("status", state), slog.Int("http_status", code))
	return nil
}

// Debit the attempt before sending. If the process exits with the request
// in flight, the next worker waits for the lease and counts that attempt.
func (s *Store) claim(ctx context.Context, d *catalog.Deployment, actions map[string]catalog.Action, blocked, running string) (detail, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return detail{}, 0, err
	}
	defer tx.Rollback()
	var attempts int
	var lease int64
	var unresolved sql.NullInt64
	var v detail
	var destination string
	var workflowID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT ws.workflow_id,a.id,a.type,o.revision,o.destination,o.envelope,d.hash,o.attempts,o.lease_until,a.unresolved_at
 FROM outbox o JOIN actions a ON a.id=o.action_id AND a.current_revision=o.revision
 JOIN approval_hashes d ON d.action_id=a.id
 LEFT JOIN workflow_steps ws ON ws.action_id=a.id
 LEFT JOIN workflows w ON w.id=ws.workflow_id
 WHERE a.status='approved' AND o.delivery_status IN ('queued','retrying') AND o.lease_until<=?1 AND o.next_attempt_at<=?1
 AND (ws.workflow_id IS NULL OR w.status='running')
 AND o.destination NOT IN (SELECT value FROM json_each(?2))
 AND a.id NOT IN (SELECT key FROM json_each(?3))
 ORDER BY o.rowid LIMIT 1`, time.Now().UnixNano(), blocked, running).Scan(&workflowID, &v.ID, &v.Type, &v.Revision, &destination, &v.Bytes, &v.Hash, &attempts, &lease, &unresolved)

	if err != nil {
		return v, 0, err
	}
	if workflowID.Valid {
		overdue, err := observeWorkflowDeadlines(tx, workflowID.String)
		if err != nil {
			return detail{}, 0, err
		}
		if overdue {
			if err := tx.Commit(); err != nil {
				return detail{}, 0, err
			}
			return detail{}, 0, sql.ErrNoRows
		}
	}
	a := actions[v.Type]
	state := "queued"
	var due int64
	switch {
	case unresolved.Valid && unresolved.Int64 <= reviewNow().UnixMilli()-a.Retention.Unresolved*dayMillis:
		state = "exhausted"
	case json.Unmarshal(v.Bytes, &v.Envelope) != nil || destination != v.Envelope.Destination || !v.current(a, d):
		state = "suspended"
	case unresolved.Valid && len(v.Envelope.Files) > 0 && unresolved.Int64 <= reviewNow().UnixMilli()-s.unresolvedFileMillis:
		state = "exhausted"
	case attempts >= a.MaxAttempts:
		state = "exhausted"
	case lease != 0:
		// A crashed sender could not record its outcome. Use the end of
		// its lease as the failure time, even if we started much later.
		state = "retrying"
		state, due, err = s.limitRetry(ctx, tx, v, state, nextAttempt(lease, a, attempts, ""))
		if err != nil {
			return v, 0, err
		}
	}
	if state != "queued" {
		if _, err := tx.ExecContext(ctx, "UPDATE outbox SET delivery_status=?,lease_until=0,next_attempt_at=? WHERE action_id=? AND revision=?", state, due, v.ID, v.Revision); err != nil {
			return v, 0, err
		}
		if err := deliveryClock(ctx, tx, v.ID, state); err != nil {
			return v, 0, err
		}
		if err := tx.Commit(); err != nil {
			return v, 0, err
		}
		activity.Log(slog.LevelWarn, "delivery", "delivery_deferred", slog.String("action_id", v.ID), slog.Int64("revision", v.Revision), slog.String("status", state))
		return v, 0, nil
	}
	if d.Connections[v.Envelope.ConnectionID].ResultURL != "" {
		// The same round survives transport retries, restarts and manual resumes.
		err = tx.QueryRowContext(ctx, "SELECT execution_id FROM execution_rounds WHERE action_id=? AND revision=? AND outcome IS NULL", v.ID, v.Revision).Scan(&v.Envelope.ExecutionID)
		if err == sql.ErrNoRows {
			v.Envelope.ExecutionID = newToken("ake_")
			_, err = tx.ExecContext(ctx, "INSERT INTO execution_rounds(action_id,revision,execution_id) VALUES(?,?,?)", v.ID, v.Revision, v.Envelope.ExecutionID)
		}
		if err != nil {
			return v, 0, err
		}
	}
	until := deadline(time.Now().UnixNano(), seconds(uint64(a.TimeoutSeconds)))
	if _, err := tx.ExecContext(ctx, "UPDATE outbox SET attempts=attempts+1,next_attempt_at=0,lease_until=? WHERE action_id=? AND revision=?", until, v.ID, v.Revision); err != nil {
		return v, 0, err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO delivery_attempts(action_id,revision,started) VALUES(?,?,?)", v.ID, v.Revision, reviewNow().UnixMilli()); err != nil {
		return v, 0, err
	}
	return v, attempts + 1, tx.Commit()
}

func (s *Store) send(ctx context.Context, client *http.Client, v detail, c catalog.Connection, signer webhook.Signer, timeout time.Duration) (int, string) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var access webhook.FileAccess
	if len(v.Envelope.Files) > 0 {
		if !c.Files.Enabled {
			return 0, ""
		}
		access = webhook.FileAccess{Token: newToken("akd_"), Expires: time.Now().Unix() + c.Files.TTL}
		_, err := s.db.ExecContext(ctx, "INSERT INTO file_grants(token_hash,action_id,revision,connection,expires,executor_pin) VALUES(?,?,?,?,?,?)", digest([]byte(access.Token)), v.ID, v.Revision, v.Envelope.ConnectionID, access.Expires, c.ExecutorAuth.Fingerprint)
		if err != nil {
			return 0, ""
		}
	}
	var grant webhook.ResultAccess
	now := time.Now()
	if c.ResultURL != "" && c.ExecutorAuth.Mode == "bearer" {
		grant = webhook.ResultAccess{Token: newToken("akr_"), Expires: now.Unix() + c.ResultTokenTTL}
		_, err := s.db.ExecContext(ctx, "INSERT INTO result_grants(token_hash,execution_id,expires) VALUES(?,?,?)", digest([]byte(grant.Token)), v.Envelope.ExecutionID, grant.Expires)
		if err != nil {
			return 0, ""
		}
	}
	req, err := signer.NewDeliveryRequest(ctx, c.Destination, fmt.Sprintf("%s.%d", v.ID, v.Revision), v.Bytes, now, access, v.Envelope.ExecutionID, grant)
	if err != nil || c.Auth.Apply(req.Header) != nil {
		return 0, ""
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, ""
	}
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header.Get("Retry-After")
}

// Saturate large delays instead of wrapping a future deadline into the past.
func seconds(n uint64) time.Duration {
	if n > math.MaxInt64/uint64(time.Second) {
		return math.MaxInt64
	}
	return time.Duration(n) * time.Second
}

func deadline(start int64, delay time.Duration) int64 {
	return start + min(int64(delay), math.MaxInt64-start)
}

func nextAttempt(start int64, a catalog.Action, attempt int, retryAfter string) int64 {
	return retryAt(start, a.InitialBackoffSeconds, a.MaxBackoffSeconds, attempt, retryAfter)
}

func retryAt(start int64, initial, maximum, attempt int, retryAfter string) int64 {
	limit := seconds(uint64(maximum))
	window := min(limit, seconds(uint64(initial)))
	for n := 1; n < attempt && window < limit; n++ {
		window += min(window, limit-window)
	}
	due := deadline(start, window-rand.N(window/2+1))
	if n, err := strconv.ParseUint(retryAfter, 10, 64); err == nil {
		return max(due, deadline(start, seconds(n)))
	}
	if when, err := http.ParseTime(retryAfter); err == nil && when.After(time.Unix(0, due)) {
		return deadline(start, when.Sub(time.Unix(0, start)))
	}
	return due
}
