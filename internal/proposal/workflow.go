package proposal

import (
	"awaitok/internal/catalog"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

const workflowSchemaSQL = `
CREATE TABLE IF NOT EXISTS workflows(
 id TEXT PRIMARY KEY, title TEXT NOT NULL, issuer TEXT NOT NULL,subject TEXT NOT NULL,
 request_id TEXT, fingerprint TEXT NOT NULL, revision INTEGER NOT NULL DEFAULT 1,
 status TEXT NOT NULL DEFAULT 'pending', expires INTEGER NOT NULL,
 approver_issuer TEXT NOT NULL DEFAULT '',approver_subject TEXT NOT NULL DEFAULT '',
 paused_at INTEGER, ended INTEGER, replay_until INTEGER, audit_until INTEGER, UNIQUE(issuer,subject,request_id));
CREATE INDEX IF NOT EXISTS workflow_status ON workflows(status,expires);
CREATE INDEX IF NOT EXISTS workflow_ended ON workflows(ended) WHERE replay_until IS NULL;
CREATE INDEX IF NOT EXISTS workflow_replay ON workflows(replay_until) WHERE request_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS workflow_audit ON workflows(audit_until) WHERE audit_until IS NOT NULL;
CREATE TABLE IF NOT EXISTS workflow_checkpoints(
 action_id TEXT PRIMARY KEY REFERENCES actions(id), mode TEXT NOT NULL,
 due INTEGER, digest TEXT);
CREATE TABLE IF NOT EXISTS workflow_steps(
 workflow_id TEXT REFERENCES workflows(id), name TEXT NOT NULL, parents TEXT NOT NULL,
 action_id TEXT UNIQUE NOT NULL REFERENCES actions(id), PRIMARY KEY(workflow_id,name));
CREATE TABLE IF NOT EXISTS workflow_events(
 workflow_id TEXT REFERENCES workflows(id), revision INTEGER NOT NULL,
 event TEXT NOT NULL, at INTEGER NOT NULL, issuer TEXT NOT NULL, subject TEXT NOT NULL,
 digest TEXT NOT NULL);
CREATE TRIGGER IF NOT EXISTS checkpoint_expiry BEFORE UPDATE OF status ON workflows WHEN NEW.status='stopped' BEGIN
 INSERT INTO workflow_events SELECT NEW.id,NEW.revision,'checkpoint_expired · '||s.name,c.due,'','',c.digest
 FROM workflow_steps s JOIN workflow_checkpoints c USING(action_id) JOIN actions a ON a.id=s.action_id
 WHERE s.workflow_id=NEW.id AND a.status='waiting' AND c.due<=NEW.ended;
END;
CREATE INDEX IF NOT EXISTS workflow_history ON workflow_events(workflow_id);
CREATE TRIGGER IF NOT EXISTS workflow_pause AFTER UPDATE OF status ON workflows
 WHEN NEW.status='paused' AND OLD.status='running' BEGIN
 UPDATE workflows SET paused_at=coalesce(paused_at,CAST(unixepoch('subsec')*1000 AS INTEGER)) WHERE id=NEW.id;
END;
CREATE TRIGGER IF NOT EXISTS workflow_purge AFTER UPDATE OF purged ON actions
 WHEN NEW.purged=1 BEGIN
 UPDATE workflows SET title='', status=CASE WHEN status='running' THEN 'paused' ELSE status END
 WHERE id=(SELECT workflow_id FROM workflow_steps WHERE action_id=NEW.id);
END;
CREATE TRIGGER IF NOT EXISTS workflow_delivery AFTER UPDATE OF delivery_status ON outbox
 WHEN NEW.delivery_status IN ('unknown','exhausted','suspended') BEGIN
 UPDATE workflows SET status='paused' WHERE id=(SELECT workflow_id FROM workflow_steps WHERE action_id=NEW.action_id) AND status='running';
END;
CREATE TRIGGER IF NOT EXISTS workflow_overdue AFTER UPDATE OF alerted ON result_deadlines
 WHEN NEW.alerted=1 BEGIN
 UPDATE workflows SET status='paused' WHERE id=(SELECT workflow_id FROM workflow_steps JOIN execution_rounds USING(action_id) WHERE execution_id=NEW.execution_id) AND status='running';
END;
CREATE TRIGGER IF NOT EXISTS workflow_terminal AFTER UPDATE OF status ON workflows
 WHEN NEW.status IN ('expired','withdrawn','stopped','rejected') BEGIN
 UPDATE actions SET status=NEW.status,completed_at=NEW.ended WHERE id IN
 (SELECT action_id FROM workflow_steps WHERE workflow_id=NEW.id) AND status='waiting';
 UPDATE actions SET unresolved_at=coalesce(unresolved_at,NEW.ended) WHERE id IN
 (SELECT action_id FROM workflow_steps WHERE workflow_id=NEW.id) AND delivery_state IN ('queued','retrying');
END;
CREATE TABLE IF NOT EXISTS execution_outputs(
 action_id TEXT PRIMARY KEY REFERENCES actions(id),
 execution_id TEXT UNIQUE NOT NULL REFERENCES execution_rounds(execution_id) ON DELETE CASCADE,
 data BLOB NOT NULL);
CREATE TABLE IF NOT EXISTS output_files(
 execution_id TEXT REFERENCES execution_rounds(execution_id) ON DELETE CASCADE,
 path TEXT NOT NULL,file_id TEXT UNIQUE NOT NULL REFERENCES uploads(id) ON DELETE CASCADE,
 sha TEXT,PRIMARY KEY(execution_id,path));
CREATE TRIGGER IF NOT EXISTS discard_failed_files AFTER UPDATE OF outcome ON execution_rounds
 WHEN NEW.outcome IN ('soft_fail','failed') BEGIN
 DELETE FROM output_files WHERE execution_id=NEW.execution_id;
END;
CREATE TABLE IF NOT EXISTS workflow_bindings(
 action_id TEXT PRIMARY KEY REFERENCES actions(id),expression BLOB NOT NULL,
 template_hash TEXT, error TEXT);
CREATE TRIGGER IF NOT EXISTS purge_bindings AFTER UPDATE OF purged ON actions WHEN NEW.purged=1 BEGIN
 DELETE FROM workflow_bindings WHERE action_id=NEW.id;
END;
PRAGMA user_version=10;`

// Keep the proposed mode so that removing a reviewer's checkpoint restores it.
const reviewerCheckpointSQL = `CREATE TABLE IF NOT EXISTS reviewer_checkpoints(
 action_id TEXT PRIMARY KEY REFERENCES actions(id), proposed TEXT NOT NULL);`

type workflow struct {
	ID, Title, Status string
	Revision, Expires int64
	Owner, Approver   catalog.Principal
	Steps             []workflowStep
}
type workflowStep struct {
	Checkpoint, CheckpointDigest string
	ProposedCheckpoint           string // Set only when a reviewer added the checkpoint.
	Due                          int64
	Bindings                     map[string]any
	TemplateHash, Problem        string
	Name                         string
	Parents                      []string
	State                        string
	View                         detail
}

func stepDetail(d *catalog.Deployment, p catalog.Principal, a catalog.Action, step catalog.Step, requested []string, expires int64) (detail, error) {
	e, err := binding(a, step.Connection, d.Connections[step.Connection])
	if err != nil {
		return detail{}, err
	}
	e.RequestedOutputs = requested
	e.ActionID, e.Revision = uuid.NewString(), 1
	e.Payload, err = json.Marshal(a.Fill(step.Connection, step.Payload))
	if err != nil {
		return detail{}, err
	}
	b, err := marshalEnvelope(e)
	return detail{item: item{ID: e.ActionID, Type: a.Type, Status: "waiting", Revision: 1, Expires: expires}, Proposer: p, Envelope: e, Bytes: b, Hash: digest(b)}, err
}

func loadWorkflow(ctx context.Context, tx *sql.Tx, id string) (workflow, error) {
	var f workflow
	err := tx.QueryRowContext(ctx, `SELECT id,title,status,revision,expires,issuer,subject,approver_issuer,approver_subject FROM workflows WHERE id=?`, id).Scan(&f.ID, &f.Title, &f.Status, &f.Revision, &f.Expires, &f.Owner.Issuer, &f.Owner.Subject, &f.Approver.Issuer, &f.Approver.Subject)
	if err != nil {
		return f, err
	}
	if f.Status == "pending" && f.Expires <= reviewNow().UnixMilli() {
		f.Status = "expired"
	}
	rows, err := tx.QueryContext(ctx, `SELECT coalesce(c.mode,'none'),coalesce(rc.proposed,''),coalesce(c.due,0),coalesce(c.digest,''),s.name,s.parents,a.id,b.expression,coalesce(b.template_hash,''),coalesce(b.error,''),`+executionState+` FROM workflow_steps s JOIN actions a ON a.id=s.action_id LEFT JOIN workflow_checkpoints c ON c.action_id=a.id LEFT JOIN reviewer_checkpoints rc ON rc.action_id=a.id LEFT JOIN workflow_bindings b ON b.action_id=a.id WHERE s.workflow_id=? ORDER BY s.rowid`, id)
	if err != nil {
		return f, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var st workflowStep
		var raw string
		var expr []byte
		if err := rows.Scan(&st.Checkpoint, &st.ProposedCheckpoint, &st.Due, &st.CheckpointDigest, &st.Name, &raw, &st.View.ID, &expr, &st.TemplateHash, &st.Problem, &st.State); err != nil {
			return f, err
		}
		if len(expr) > 0 {
			if err := json.Unmarshal(expr, &st.Bindings); err != nil {
				return f, err
			}
		}
		if err := json.Unmarshal([]byte(raw), &st.Parents); err != nil {
			return f, err
		}
		f.Steps = append(f.Steps, st)
	}
	if err := rows.Err(); err != nil {
		return f, err
	}
	for i := range f.Steps {
		st := &f.Steps[i]
		st.View, err = loadDetail(ctx, tx, st.View.ID)
		if err != nil {
			return f, err
		}
		st.State = workflowStepState(f.Status, st.State, st.View.Status, st.Problem)
		if st.State == "waiting" && st.Due != 0 {
			st.State = "checkpoint"
		}
	}
	return f, nil
}

func workflowStepState(status, execution, decision, problem string) string {
	if problem != "" {
		return "invalid_input"
	}
	if status == "stopped" && (execution == "queued" || execution == "retrying") {
		return "stopped"
	}
	if execution != "" {
		return execution
	}
	return decision
}

func (f workflow) hash() string {
	parts := []any{f.ID, f.Title, f.Revision, f.Expires, f.Owner}
	for _, st := range f.Steps {
		hash := st.View.Hash
		if st.TemplateHash != "" {
			hash = st.TemplateHash
		}
		parts = append(parts, st.Name, st.Parents, hash)
		if st.Checkpoint != "none" {
			parts = append(parts, schemaMap{"checkpoint": st.Checkpoint})
		}
		if len(st.Bindings) > 0 {
			parts = append(parts, st.Bindings)
		}
	}
	data, _ := json.Marshal(parts)
	return digest(data)
}

func (f workflow) record(tx *sql.Tx, p catalog.Principal, event string) error {
	_, err := tx.Exec("INSERT INTO workflow_events VALUES(?,?,?,?,?,?,?)", f.ID, f.Revision, event, reviewNow().UnixMilli(), p.Issuer, p.Subject, f.hash())
	return err
}

// revise starts a new pending revision, invalidating forms for the previous one.
func (f *workflow) revise(ctx context.Context, tx *sql.Tx, p catalog.Principal, event string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE workflows SET revision=revision+1 WHERE id=?", f.ID); err != nil {
		return err
	}
	next, err := loadWorkflow(ctx, tx, f.ID)
	if err != nil {
		return err
	}
	*f = next
	return f.record(tx, p, event)
}

func createWorkflow(ctx context.Context, tx *sql.Tx, d *catalog.Deployment, p catalog.Principal, plan catalog.Plan, fingerprint string) (string, error) {
	actions := actionsByType(d)
	ttl := actions[plan.Steps[0].Action].ApprovalTTLSeconds
	for _, st := range plan.Steps {
		ttl = min(ttl, actions[st.Action].ApprovalTTLSeconds)
	}
	now := reviewNow()
	expires := now.Add(time.Duration(ttl) * time.Second).UnixMilli()
	id := uuid.NewString()
	_, err := tx.Exec(`INSERT INTO workflows(id,title,issuer,subject,request_id,fingerprint,expires) VALUES(?,?,?,?,nullif(?,''),?,?)`, id, plan.Title, p.Issuer, p.Subject, plan.RequestID, fingerprint, expires)
	if err != nil {
		return "", err
	}
	requests := outputRequests(plan, actions)
	for _, st := range plan.Steps {
		v, err := stepDetail(d, p, actions[st.Action], st, requests[st.ID], expires)
		if err != nil {
			return "", err
		}
		if _, err = tx.Exec(`INSERT INTO actions(id,issuer,subject,type,status,current_revision,expires_at,connection_id) VALUES(?,?,?,?,'waiting',1,?,?)`, v.ID, p.Issuer, p.Subject, v.Type, expires, st.Connection); err != nil {
			return "", err
		}
		if _, err = tx.Exec("INSERT INTO revisions VALUES(?,1,?,?)", v.ID, v.Bytes, v.Hash); err != nil {
			return "", err
		}
		if len(st.Bindings) > 0 {
			expr, err := json.Marshal(st.Bindings)
			if err != nil {
				return "", err
			}
			if _, err = tx.Exec("INSERT INTO workflow_bindings(action_id,expression) VALUES(?,?)", v.ID, expr); err != nil {
				return "", err
			}
		}
		if mode := actions[st.Action].Checkpoint(st.Checkpoint); mode != "none" {
			if _, err = tx.Exec("INSERT INTO workflow_checkpoints(action_id,mode) VALUES(?,?)", v.ID, mode); err != nil {
				return "", err
			}
		}
		parents, _ := json.Marshal(st.Depends)
		if _, err = tx.Exec("INSERT INTO workflow_steps VALUES(?,?,?,?)", id, st.ID, string(parents), v.ID); err != nil {
			return "", err
		}
		if _, err = tx.Exec("INSERT INTO audit(action_id,revision,event,at,issuer,subject) VALUES(?,1,'proposed',?,?,?)", v.ID, now.UnixMilli(), p.Issuer, p.Subject); err != nil {
			return "", err
		}
	}
	f, err := loadWorkflow(ctx, tx, id)
	if err != nil {
		return "", err
	}
	return id, f.record(tx, p, "proposed")
}

func (f workflow) allowed(d *catalog.Deployment, p catalog.Principal, permission string) bool {
	actions := actionsByType(d)
	for _, st := range f.Steps {
		v := st.View
		a, ok := actions[v.Type]
		if !ok || !d.Allows(p, a, permission) || !d.AllowsConnection(p, a, v.Envelope.ConnectionID, permission) {
			return false
		}
	}
	return len(f.Steps) > 0
}

func (f workflow) current(d *catalog.Deployment) bool {
	actions := actionsByType(d)
	plan := f.bindingPlan()
	requests := outputRequests(plan, actions)
	if len(f.Steps) == 0 || len(validateBindings(d, plan)) > 0 {
		return false
	}
	for _, st := range f.Steps {
		v := st.View
		a, ok := actions[v.Type]
		if !ok || !slices.Equal(requests[st.Name], v.Envelope.RequestedOutputs) || a.Checkpoint(st.Checkpoint) != st.Checkpoint || !d.AllowsStep(f.Owner, a, v.Envelope.ConnectionID) || !v.current(a, d) {
			return false
		}
		if st.TemplateHash == "" {
			a = partialAction(a, st.Bindings)
		}
		data, err := jsonschema.UnmarshalJSON(bytes.NewReader(v.Envelope.Payload))
		payload, ok := data.(map[string]any)
		if err != nil || !ok || a.Validator.Validate(payload) != nil || a.Prohibition(f.Owner, d.RolesFor(f.Owner), payload) != "" {
			return false
		}
	}
	return true
}

func (s *Store) workflowRequest(ctx context.Context, d *catalog.Deployment, p catalog.Principal, id string, withdraw int64, plan *catalog.Plan) *mcp.CallToolResult {
	unavailable := failure("workflow unavailable")
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return unavailable
	}
	defer func() { _ = tx.Rollback() }()
	var prior, fingerprint string
	if plan != nil {
		raw, err := json.Marshal(plan)
		if err != nil {
			return unavailable
		}
		fingerprint = digest(raw)
		if plan.RequestID != "" {
			err = tx.QueryRowContext(ctx, `SELECT id,fingerprint FROM workflows WHERE issuer=? AND subject=? AND request_id=?`, p.Issuer, p.Subject, plan.RequestID).Scan(&id, &prior)
			if err != nil && err != sql.ErrNoRows {
				return unavailable
			}
		}
		if id == "" {
			if fields := validatePlan(d, p, *plan); len(fields) > 0 {
				return invalid(fields)
			}
			id, err = createWorkflow(ctx, tx, d, p, *plan, fingerprint)
			if err != nil {
				return unavailable
			}
		}
	}
	f, err := loadWorkflow(ctx, tx, id)
	if err != nil || f.Owner != p {
		return unavailable
	}
	var steps []schemaMap
	actions := actionsByType(d)
	for _, st := range f.Steps {
		if !d.AllowsStep(p, actions[st.View.Type], st.View.Envelope.ConnectionID) {
			return unavailable
		}
		row := schemaMap{"id": st.Name, "status": st.State, "checkpoint": st.Checkpoint}
		if st.State == "checkpoint" {
			row["checkpoint_deadline"] = time.UnixMilli(st.Due).UTC()
		}
		if out, err := published(ctx, tx, d, p, st.View.ID); err != nil {
			return unavailable
		} else if len(out) > 0 {
			row["output"] = out
		}
		steps = append(steps, row)
	}
	// Only disclose conflicts after checking current access to every stored Step.
	if prior != "" && prior != fingerprint {
		r := failure(errRequestConflict.Error())
		r.StructuredContent = schemaMap{"status": 409, "code": "request_id_conflict"}
		return r
	}
	if withdraw != 0 {
		if f.Status != "pending" || f.Revision != withdraw {
			return failure("workflow is no longer pending at this revision")
		}
		if err = f.finish(tx, p, "withdrawn"); err != nil {
			return unavailable
		}
		for _, step := range steps {
			step["status"] = "withdrawn"
		}
	}
	result := schemaMap{"workflow_id": id, "revision": f.Revision, "status": f.Status, "steps": steps, "approval_deadline": time.UnixMilli(f.Expires).UTC()}
	if f.Status == "pending" {
		result["review_url"] = d.Access.ReviewOrigin() + "/workflows/" + id
	}
	if tx.Commit() != nil {
		return unavailable
	}
	return success(result)
}

func (f *workflow) finish(tx *sql.Tx, p catalog.Principal, status string) error {
	f.Status = status
	if _, err := tx.Exec("UPDATE workflows SET status=?,ended=? WHERE id=?", status, reviewNow().UnixMilli(), f.ID); err != nil {
		return err
	}
	return f.record(tx, p, status)
}
