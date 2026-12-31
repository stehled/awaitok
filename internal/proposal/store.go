package proposal

import (
	"awaitok/internal/activity"
	"awaitok/internal/blob"
	"awaitok/internal/catalog"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"log/slog"
	_ "modernc.org/sqlite"
	"path/filepath"
	"sync"
	"time"
)

var reviewNow = time.Now

type Store struct {
	blobs                blob.Store
	writing              sync.Map
	storage              storageStats
	deleting             sync.Mutex
	db                   *sql.DB
	deliveredFileMillis  int64
	unresolvedFileMillis int64
}

func Open(path string) (*Store, error) {
	objects, err := blob.NewFilesystem(filepath.Join(filepath.Dir(path), "files"))
	if err != nil {
		return nil, err
	}
	return OpenWithBlobs(path, objects)
}

// OpenWithBlobs takes ownership of objects even on failure.
func OpenWithBlobs(path string, objects blob.Store) (*Store, error) {
	s, err := openMetadata(path, objects)
	if err != nil {
		_ = objects.Close()
		return nil, err
	}
	if err = s.recoverFiles(); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func openMetadata(path string, objects blob.Store) (*Store, error) {
	// A live backup holds a read lock. Let every writer connection wait for it
	// to finish before committing, up to the same limit as the backup CLI.
	// The pool replaces a connection when a client disconnects during a query.
	// Pragmas in the DSN apply to every connection, not only to the first.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=secure_delete(1)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := migrate(db, objects); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, blobs: objects, deliveredFileMillis: dayMillis, unresolvedFileMillis: 7 * dayMillis}, nil
}

func (s *Store) Close() error { return errors.Join(s.db.Close(), s.blobs.Close()) }

// Pre-Connection databases have user_version zero. Preserve their entire
// outbox separately so no worker can claim a job without an account.
func migrate(db *sql.DB, objects blob.Store) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var version int
	if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	var initialized bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='outbox')").Scan(&initialized); err != nil {
		return err
	}
	if version == 0 && initialized {
		if _, err := tx.Exec(`
 UPDATE actions SET status='blocked' WHERE status='pending';
 ALTER TABLE outbox RENAME TO unbound_outbox;
`); err != nil {
			return err
		}
	}
	if version > 11 {
		return fmt.Errorf("unsupported database version %d", version)
	}
	if _, err := tx.Exec(schema); err != nil {
		return err
	}
	if version < 2 {
		if _, err := tx.Exec(`ALTER TABLE outbox ADD COLUMN delivery_status TEXT NOT NULL DEFAULT 'queued';
        CREATE INDEX queued_delivery ON outbox(delivery_status);
        PRAGMA user_version=2;`); err != nil {
			return err
		}
	}
	if version < 3 {
		if _, err := tx.Exec(`ALTER TABLE outbox ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE outbox ADD COLUMN next_attempt_at INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE outbox ADD COLUMN lease_until INTEGER NOT NULL DEFAULT 0;
 UPDATE outbox SET attempts=1,delivery_status='exhausted' WHERE delivery_status='unacknowledged';
 PRAGMA user_version=3;`); err != nil {
			return err
		}
	}
	if version < 4 {
		if err := migrateRetention(tx); err != nil {
			return err
		}
	}
	if version < 5 {
		if _, err := tx.Exec(reviewIndexes); err != nil {
			return err
		}
	}
	if version < 6 {
		if _, err := tx.Exec(fileTables); err != nil {
			return err
		}
	}
	if version < 7 {
		if _, err := tx.Exec(`ALTER TABLE file_grants ADD COLUMN executor_pin TEXT NOT NULL DEFAULT '';
 CREATE TABLE download_nonces(executor_pin TEXT NOT NULL,nonce TEXT NOT NULL,expires INTEGER NOT NULL,PRIMARY KEY(executor_pin,nonce)) WITHOUT ROWID;
 CREATE INDEX download_nonce_expiry ON download_nonces(expires);
 PRAGMA user_version=7;`); err != nil {
			return err
		}
	}
	if version < 8 {
		if version == 6 || version == 7 {
			if err := exportLegacyFiles(tx, objects); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`CREATE TABLE pending_file_deletes(id TEXT PRIMARY KEY);
 CREATE TRIGGER queue_file_delete AFTER DELETE ON uploads BEGIN
 INSERT OR IGNORE INTO pending_file_deletes(id) VALUES(OLD.id);
 END;
 PRAGMA user_version=8;`); err != nil {
			return err
		}
	}
	if version < 9 {
		if _, err := tx.Exec(`ALTER TABLE pending_file_deletes ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0;
 ALTER TABLE pending_file_deletes ADD COLUMN retry_at INTEGER NOT NULL DEFAULT 0;
 CREATE INDEX file_delete_due ON pending_file_deletes(retry_at);
 PRAGMA user_version=9;`); err != nil {
			return err
		}
	}
	if version < 11 {
		if _, err := tx.Exec(workflowSchemaSQL + sharedFilesSQL); err != nil {
			return err
		}
	}
	var manifests bool
	if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='output_manifests')").Scan(&manifests); err != nil {
		return err
	}
	if !manifests || version < 11 {
		if _, err := tx.Exec(outputManifestSQL); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(reviewerCheckpointSQL); err != nil {
		return err
	}
	if err := deleteOrphans(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Earlier versions could lose foreign_keys when a connection was replaced. A
// purge then left dependent rows behind, such as executor messages. Delete the
// rows that ON DELETE CASCADE would have removed.
func deleteOrphans(tx *sql.Tx) error {
	rows, err := tx.Query("PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type orphan struct {
		table string
		row   sql.NullInt64
		key   int
	}
	var orphans []orphan
	for rows.Next() {
		var o orphan
		var parent string
		if err := rows.Scan(&o.table, &o.row, &parent, &o.key); err != nil {
			return err
		}
		orphans = append(orphans, o)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, o := range orphans {
		var cascade bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_foreign_key_list(?) WHERE id=? AND on_delete='CASCADE')", o.table, o.key).Scan(&cascade); err != nil {
			return err
		}
		if !cascade || !o.row.Valid {
			continue
		}
		// The name comes from the database schema.
		if _, err := tx.Exec(`DELETE FROM "`+o.table+`" WHERE rowid=?`, o.row.Int64); err != nil {
			return err
		}
	}
	return nil
}

// The Connection is frozen across revisions. Index a copy of its ID so
// list reads never have to decode payloads. Missing legacy bindings remain
// inaccessible. Detail and decision handlers still check the stored envelope.
const reviewIndexes = `
ALTER TABLE actions ADD COLUMN connection_id TEXT NOT NULL DEFAULT '';
UPDATE actions SET connection_id=coalesce((
 SELECT json_extract(CAST(r.envelope AS TEXT),'$.connection_id') FROM revisions r
 WHERE r.action_id=actions.id AND r.revision=actions.current_revision),'');
ALTER TABLE actions ADD COLUMN delivery_state TEXT;
UPDATE actions SET delivery_state=(SELECT delivery_status FROM outbox
 WHERE action_id=actions.id AND revision=actions.current_revision);
CREATE TRIGGER delivery_insert AFTER INSERT ON outbox BEGIN
 UPDATE actions SET delivery_state=NEW.delivery_status
 WHERE id=NEW.action_id AND current_revision=NEW.revision;
END;
CREATE TRIGGER delivery_update AFTER UPDATE OF delivery_status ON outbox BEGIN
 UPDATE actions SET delivery_state=NEW.delivery_status
 WHERE id=NEW.action_id AND current_revision=NEW.revision;
END;
CREATE TRIGGER delivery_delete AFTER DELETE ON outbox BEGIN
 UPDATE actions SET delivery_state=NULL
 WHERE id=OLD.action_id AND current_revision=OLD.revision;
END;
CREATE INDEX delivery_scope ON actions(type,connection_id,delivery_state) WHERE delivery_state IS NOT NULL;
CREATE INDEX action_scope ON actions(type,connection_id,status,expires_at);
CREATE INDEX inbox_scope ON actions(type,connection_id,expires_at,id)
 WHERE status IN ('pending','blocked');
CREATE TABLE inbox_versions (
 type TEXT, connection_id TEXT, generation INTEGER NOT NULL,
 PRIMARY KEY(type,connection_id)
) WITHOUT ROWID;
CREATE TRIGGER inbox_insert AFTER INSERT ON actions
 WHEN NEW.status IN ('pending','blocked') BEGIN
 INSERT INTO inbox_versions VALUES(NEW.type,NEW.connection_id,1)
 ON CONFLICT(type,connection_id) DO UPDATE SET generation=generation+1;
END;
CREATE TRIGGER inbox_update AFTER UPDATE OF current_revision,status,expires_at ON actions
 WHEN OLD.status IN ('pending','blocked') OR NEW.status IN ('pending','blocked') BEGIN
 INSERT INTO inbox_versions VALUES(NEW.type,NEW.connection_id,1)
 ON CONFLICT(type,connection_id) DO UPDATE SET generation=generation+1;
END;
CREATE TRIGGER inbox_delete AFTER DELETE ON actions
 WHEN OLD.status IN ('pending','blocked') BEGIN
 INSERT INTO inbox_versions VALUES(OLD.type,OLD.connection_id,1)
 ON CONFLICT(type,connection_id) DO UPDATE SET generation=generation+1;
END;
PRAGMA user_version=5;`

const schema = `
CREATE TABLE IF NOT EXISTS actions (
 id TEXT PRIMARY KEY, issuer TEXT NOT NULL, subject TEXT NOT NULL,
 type TEXT NOT NULL, status TEXT NOT NULL, current_revision INTEGER NOT NULL,
 expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS review_deadlines ON actions(expires_at) WHERE status IN ('pending','blocked');
CREATE TABLE IF NOT EXISTS policy_results (
 action_id TEXT PRIMARY KEY REFERENCES actions(id) ON DELETE CASCADE,
 rule_id TEXT NOT NULL, outcome TEXT NOT NULL, config_sha256 TEXT NOT NULL,
 public_message TEXT NOT NULL, stale INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS proposal_requests (
 issuer TEXT NOT NULL, subject TEXT NOT NULL, type TEXT NOT NULL, request_id TEXT NOT NULL,
 action_id TEXT NOT NULL REFERENCES actions(id), fingerprint TEXT NOT NULL,
 PRIMARY KEY(issuer,subject,type,request_id)
);
CREATE TABLE IF NOT EXISTS revisions (
 action_id TEXT REFERENCES actions(id), revision INTEGER NOT NULL,
 envelope BLOB NOT NULL, hash TEXT NOT NULL, PRIMARY KEY(action_id, revision)
);
CREATE TABLE IF NOT EXISTS execution_rounds(
 action_id TEXT NOT NULL REFERENCES actions(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL, execution_id TEXT PRIMARY KEY,
 outcome TEXT CHECK(outcome IN ('soft_fail','failed','succeeded'))
);
CREATE UNIQUE INDEX IF NOT EXISTS active_execution ON execution_rounds(action_id,revision) WHERE outcome IS NULL;
CREATE TABLE IF NOT EXISTS result_deadlines(
 execution_id TEXT PRIMARY KEY REFERENCES execution_rounds(execution_id) ON DELETE CASCADE,
 due INTEGER NOT NULL, alerted INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS pending_deadlines ON result_deadlines(due) WHERE alerted=0;
CREATE TRIGGER IF NOT EXISTS clear_result_deadline AFTER UPDATE OF outcome ON execution_rounds
 WHEN NEW.outcome IS NOT NULL BEGIN DELETE FROM result_deadlines WHERE execution_id=NEW.execution_id; END;
CREATE TABLE IF NOT EXISTS result_grants(
 token_hash TEXT PRIMARY KEY, execution_id TEXT NOT NULL REFERENCES execution_rounds(execution_id) ON DELETE CASCADE,
 expires INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS result_grant_expiry ON result_grants(expires);
CREATE INDEX IF NOT EXISTS result_grant_round ON result_grants(execution_id);
CREATE TABLE IF NOT EXISTS execution_results(
 action_id TEXT PRIMARY KEY REFERENCES actions(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL, outcome TEXT NOT NULL CHECK(outcome IN ('succeeded','failed'))
);
CREATE TABLE IF NOT EXISTS audit (
 id INTEGER PRIMARY KEY, action_id TEXT NOT NULL, revision INTEGER NOT NULL,
 event TEXT NOT NULL, at INTEGER NOT NULL, issuer TEXT NOT NULL, subject TEXT NOT NULL,
 FOREIGN KEY(action_id, revision) REFERENCES revisions(action_id, revision)
);
-- Purged with either the payload or the audit event.
CREATE TABLE IF NOT EXISTS execution_messages(
 audit_id INTEGER PRIMARY KEY REFERENCES audit(id) ON DELETE CASCADE,
 execution_id TEXT NOT NULL UNIQUE REFERENCES execution_rounds(execution_id) ON DELETE CASCADE,
 message TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS delivery_attempts (
 id INTEGER PRIMARY KEY, action_id TEXT NOT NULL, revision INTEGER NOT NULL,
 started INTEGER NOT NULL, code INTEGER,
 FOREIGN KEY(action_id, revision) REFERENCES revisions(action_id, revision)
);
CREATE INDEX IF NOT EXISTS attempts_by_action ON delivery_attempts(action_id, revision);
CREATE INDEX IF NOT EXISTS audit_by_action ON audit(action_id);
CREATE TABLE IF NOT EXISTS confirmations (
 action_id TEXT NOT NULL REFERENCES actions(id) ON DELETE CASCADE,
 issuer TEXT NOT NULL, subject TEXT NOT NULL, hash TEXT NOT NULL, nonce_digest TEXT NOT NULL,
 PRIMARY KEY(action_id,issuer,subject)
);

CREATE TABLE IF NOT EXISTS outbox (
 action_id TEXT NOT NULL, revision INTEGER NOT NULL,
 destination TEXT NOT NULL, envelope BLOB NOT NULL,
 PRIMARY KEY(action_id, revision),
 FOREIGN KEY(action_id, revision) REFERENCES revisions(action_id, revision)
);`

type status struct {
	Output          map[string]json.RawMessage `json:"output,omitempty"`
	ExecutionStatus string                     `json:"execution_status,omitempty"`
	Reason          string                     `json:"reason,omitempty"`
	Message         string                     `json:"message,omitempty"`
	DeliveryStatus  string                     `json:"delivery_status,omitempty"`
	ReviewURL       string                     `json:"review_url,omitempty"`
	ID              string                     `json:"action_id"`
	Status          string                     `json:"status"`
}

// Project deadlines between retention sweeps without triggering writes on reads.
const reviewStatus = `CASE WHEN a.status IN ('pending','blocked') AND a.expires_at<=?1 THEN 'expired' ELSE a.status END`
const statusColumns = `a.id,` + reviewStatus + `,coalesce(o.delivery_status,CASE WHEN a.unresolved_at IS NULL THEN '' WHEN a.purged THEN 'unknown' ELSE 'suspended' END),CASE WHEN policy.outcome='reject' THEN 'policy_rejected' ELSE '' END,coalesce(policy.public_message,''),coalesce((SELECT outcome FROM execution_results WHERE action_id=a.id AND revision=a.current_revision),'')`
const statusJoins = ` LEFT JOIN policy_results policy ON a.id=policy.action_id
 LEFT JOIN outbox o ON a.id=o.action_id AND a.current_revision=o.revision
`

func (s *Store) lookup(ctx context.Context, p catalog.Principal, id string) (status, error) {
	var result status
	err := s.db.QueryRowContext(ctx, `SELECT `+statusColumns+` FROM actions a
`+statusJoins+` WHERE a.id=? AND a.issuer=? AND a.subject=?`, reviewNow().UnixMilli(), id, p.Issuer, p.Subject).Scan(&result.ID, &result.Status, &result.DeliveryStatus, &result.Reason, &result.Message, &result.ExecutionStatus)
	return result, err
}

func digest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

var errRequestConflict = errors.New("request_id already used for a different payload or connection")

func (s *Store) propose(ctx context.Context, p catalog.Principal, roles []string, a catalog.Action, connection string, account catalog.Connection, payload any, requestID string) (status, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return status{}, err
	}
	defer tx.Rollback()
	var fingerprint string
	if requestID != "" {
		normalized, err := json.Marshal([]any{connection, payload})
		if err != nil {
			return status{}, err
		}
		fingerprint = digest(normalized)
		// Enforce exact replay expiry even when the background sweep is behind.
		if _, err := tx.ExecContext(ctx, `DELETE FROM proposal_requests WHERE issuer=? AND subject=? AND type=? AND request_id=?
 AND EXISTS(SELECT 1 FROM actions WHERE id=proposal_requests.action_id AND
 COALESCE(completed_at, CASE WHEN status IN ('pending','blocked') THEN expires_at END)<=?)`, p.Issuer, p.Subject, a.Type, requestID, reviewNow().UnixMilli()-a.Retention.Idempotency*dayMillis); err != nil {
			return status{}, err
		}
		var prior status
		var revision int64
		var original string
		err = tx.QueryRowContext(ctx, `SELECT `+statusColumns+`,r.fingerprint,a.current_revision FROM proposal_requests r JOIN actions a ON a.id=r.action_id
`+statusJoins+` WHERE r.issuer=? AND r.subject=? AND r.type=? AND r.request_id=?`, reviewNow().UnixMilli(), p.Issuer, p.Subject, a.Type, requestID).Scan(&prior.ID, &prior.Status, &prior.DeliveryStatus, &prior.Reason, &prior.Message, &prior.ExecutionStatus, &original, &revision)
		if err == nil && fingerprint != original {
			return status{}, errRequestConflict
		}
		if err != sql.ErrNoRows {
			if err == nil {
				activity.Log(slog.LevelInfo, "proposal", "proposal_replayed", slog.String("action_id", prior.ID), slog.Int64("revision", revision))
			}
			return prior, err
		}
	}
	// A replay belongs to the original contract, even if the current schema changed.
	if err := a.ProposalValidator.Validate(payload); err != nil {
		return status{}, err
	}
	filled := a.Fill(connection, payload.(map[string]any))
	evaluation := a.Evaluate(p, roles, filled)
	result := status{ID: uuid.NewString(), Status: map[string]string{"manual": "pending", "blocked": "blocked", "reject": "rejected", "approve": "approved"}[evaluation.Decision]}
	if result.Status == "rejected" {
		result.Reason = "policy_rejected"
		result.Message = evaluation.PublicMessage
	}
	e, err := binding(a, connection, account)
	if err != nil {
		return status{}, err
	}
	e.ActionID, e.Revision = result.ID, 1
	e.Files, err = attach(ctx, tx, p, a, account.Files, result.ID, filled)
	if err != nil {
		return status{}, err
	}
	e.Payload, err = json.Marshal(filled)
	if err != nil {
		return status{}, err
	}
	envelope, err := marshalEnvelope(e)
	if err != nil {
		return status{}, err
	}
	now := reviewNow()
	expires := now.Add(time.Duration(a.ApprovalTTLSeconds) * time.Second)
	_, err = tx.ExecContext(ctx, `INSERT INTO actions(id,issuer,subject,type,status,current_revision,expires_at,connection_id) VALUES(?,?,?,?,?,1,?,?)`, result.ID, p.Issuer, p.Subject, a.Type, result.Status, expires.UnixMilli(), e.ConnectionID)
	if err != nil {
		return status{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO revisions(action_id,revision,envelope,hash) VALUES(?,1,?,?)`, result.ID, envelope, digest(envelope))
	if err != nil {
		return status{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit(action_id,revision,event,at,issuer,subject) VALUES(?,1,'proposed',?,?,?)`, result.ID, now.UnixMilli(), p.Issuer, p.Subject)
	if err != nil {
		return status{}, err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO policy_results(action_id,rule_id,outcome,config_sha256,public_message) VALUES(?,?,?,?,?)", result.ID, evaluation.RuleID, evaluation.Decision, e.ConfigSHA256, result.Message)
	if err != nil {
		return status{}, err
	}
	if result.Status == "approved" || result.Status == "rejected" {
		v := detail{item: item{ID: result.ID, Revision: 1}, Hash: digest(envelope), Bytes: envelope, Envelope: e}
		if err := recordDecision(ctx, tx, catalog.Principal{Subject: evaluation.RuleID}, v, now.UnixMilli(), result.Status); err != nil {
			return status{}, err
		}
		if result.Status == "approved" {
			result.DeliveryStatus = "queued"
		}
	}
	if requestID != "" {
		_, err = tx.ExecContext(ctx, `INSERT INTO proposal_requests(issuer,subject,type,request_id,action_id,fingerprint) VALUES(?,?,?,?,?,?)`, p.Issuer, p.Subject, a.Type, requestID, result.ID, fingerprint)
		if err != nil {
			return status{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return status{}, err
	}
	if result.Status == "rejected" {
		s.drainDeletes(ctx)
	}
	activity.Log(slog.LevelInfo, "proposal", "proposal_created", slog.String("action_id", result.ID), slog.Int("revision", 1), slog.String("status", result.Status))
	return result, nil
}
