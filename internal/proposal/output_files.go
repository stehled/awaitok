package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
)

// Generated files have one blob and a separate retention boundary for every
// Action. Agent uploads keep their original, exclusive owner. Existing v10
// transfers retain that owner. Pending sealed outputs become producer links.
const sharedFilesSQL = `
DROP TRIGGER IF EXISTS discard_unused_outputs;
DROP TRIGGER IF EXISTS discard_output_file;
CREATE TABLE IF NOT EXISTS generated_files(
 action_id TEXT NOT NULL REFERENCES actions(id),
 file_id TEXT NOT NULL REFERENCES uploads(id) ON DELETE CASCADE,
 output INTEGER NOT NULL CHECK(output IN (0,1)),
 PRIMARY KEY(action_id,file_id));
CREATE INDEX IF NOT EXISTS generated_by_file ON generated_files(file_id);
INSERT OR IGNORE INTO generated_files
 SELECT x.action_id,f.file_id,1 FROM output_files f JOIN execution_outputs x USING(execution_id)
 JOIN uploads u ON u.id=f.file_id WHERE f.sha=u.sha AND u.action_id IS NULL AND u.expires>unixepoch();
CREATE TRIGGER discard_output_file AFTER DELETE ON output_files BEGIN
 DELETE FROM uploads WHERE id=OLD.file_id AND action_id IS NULL
 AND NOT EXISTS(SELECT 1 FROM generated_files WHERE file_id=OLD.file_id);
END;
CREATE TRIGGER IF NOT EXISTS discard_last_reference AFTER DELETE ON generated_files BEGIN
 DELETE FROM uploads WHERE id=OLD.file_id AND action_id IS NULL
 AND NOT EXISTS(SELECT 1 FROM generated_files WHERE file_id=OLD.file_id);
END;
CREATE VIEW IF NOT EXISTS action_files AS
 SELECT action_id,id,sha,0 AS output FROM uploads WHERE action_id IS NOT NULL
 UNION ALL SELECT g.action_id,u.id,u.sha,g.output FROM generated_files g JOIN uploads u ON u.id=g.file_id;
CREATE TRIGGER IF NOT EXISTS release_file INSTEAD OF DELETE ON action_files BEGIN
 DELETE FROM generated_files WHERE action_id=OLD.action_id AND file_id=OLD.id;
 DELETE FROM uploads WHERE action_id=OLD.action_id AND id=OLD.id;
END;
PRAGMA user_version=11;`

// Metadata lasts until payload purge, even after the last blob link expires.
const outputManifestSQL = `
CREATE TABLE IF NOT EXISTS output_manifests(
 execution_id TEXT REFERENCES execution_rounds(execution_id) ON DELETE CASCADE,
 path TEXT NOT NULL, file_id TEXT UNIQUE NOT NULL, filename TEXT NOT NULL,
 mime TEXT NOT NULL, size INTEGER NOT NULL, sha TEXT NOT NULL, sealed_at INTEGER NOT NULL,
 PRIMARY KEY(execution_id,path));
INSERT OR IGNORE INTO output_manifests
 SELECT f.execution_id,f.path,u.id,u.filename,u.mime,u.size,u.sha,
 coalesce((SELECT max(at) FROM audit WHERE action_id=g.action_id AND event='execution_succeeded'),unixepoch()*1000)
 FROM generated_files g JOIN actions a ON a.id=g.action_id JOIN uploads u ON u.id=g.file_id
 JOIN output_files f ON f.file_id=u.id AND f.sha=u.sha WHERE g.output=1;`

func filesExpired(ctx context.Context, q queryer, id string, output bool, expired *bool) error {
	return q.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM action_files WHERE action_id=? AND output=?)", id, output).Scan(expired)
}

func expectsFile(a catalog.Action, e webhook.Envelope, path string) bool {
	return a.OutputRequired(path) || e.OutputRequested(path)
}

// Every receiving Step checks its own policy before acquiring a reference.
func transferFiles(ctx context.Context, tx *sql.Tx, v detail, a catalog.Action, limits catalog.FileLimits, payload any, files map[string]string) ([]webhook.File, error) {
	refs, err := a.FileRefs(payload)
	if err != nil || !limits.Enabled || len(refs) != len(files) || len(refs) > limits.Count {
		return nil, errResolution
	}
	var manifest []webhook.File
	remaining := limits.Total
	for _, ref := range refs {
		var file webhook.File
		err := tx.QueryRowContext(ctx, `SELECT u.id,u.filename,u.mime,u.size,u.sha
 FROM uploads u JOIN generated_files g ON g.file_id=u.id
 WHERE u.id=? AND g.action_id=? AND g.output=1 AND u.sha<>''`, ref.ID, files[ref.ID]).Scan(&file.ID, &file.Filename, &file.ContentType, &file.Size, &file.SHA256)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if err != nil || file.Size > min(remaining, limits.Max, ref.Policy.MaxBytes) || !slices.Contains(limits.Types, file.ContentType) || !slices.Contains(ref.Policy.ContentTypes, file.ContentType) {
			return nil, errResolution
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO generated_files(action_id,file_id,output) VALUES(?,?,0)", v.ID, file.ID); err != nil {
			return nil, err
		}
		manifest = append(manifest, file)
		remaining -= file.Size
	}
	return manifest, nil
}

// Output attachments are visible only through the producing action's
// authenticated history. Never include these in an executor download grant.
func outputAttachments(ctx context.Context, q queryer, id string, revision int64) ([]webhook.File, error) {
	rows, err := q.QueryContext(ctx, `SELECT f.file_id,f.filename,f.mime,f.size,f.sha
 FROM output_manifests f JOIN execution_rounds x USING(execution_id)
 WHERE x.action_id=? AND x.revision=? AND x.outcome='succeeded' ORDER BY f.path`, id, revision)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var files []webhook.File
	for rows.Next() {
		var file webhook.File
		if err := rows.Scan(&file.ID, &file.Filename, &file.ContentType, &file.Size, &file.SHA256); err != nil {
			return nil, err
		}
		files = append(files, file)
	}
	return files, rows.Err()
}

// Use an empty issuer, which is forbidden on the MCP channel. The execution
// ID and output path form an idempotency key scoped to this Connection.
func (s *Store) reserveOutput(w http.ResponseWriter, r *http.Request, tx *sql.Tx, d *catalog.Deployment, a catalog.Action, e webhook.Envelope, u webhook.OutputUpload) {
	key := strings.TrimPrefix(u.Path, "/")
	policy := a.Outputs[key].File
	f := d.Files
	if !strings.HasPrefix(u.Path, "/") || !f.Enabled || policy == nil || !expectsFile(a, e, u.Path) || !validFilename(u.Filename) || u.Size <= 0 || u.Size > min(f.Upload.Max, policy.MaxBytes) || !slices.Contains(f.Types, u.ContentType) || !slices.Contains(policy.ContentTypes, u.ContentType) {
		w.WriteHeader(400)
		return
	}
	// Results already authenticated this delivered, unfinished execution.
	// Stop prevents new dispatches but must still allow its required outputs.
	args := uploadArgs{Filename: u.Filename, MIME: u.ContentType, Size: u.Size, Request: e.ExecutionID + u.Path}
	resp := s.reserveTx(r.Context(), tx, catalog.Principal{Subject: e.ConnectionID}, f, args)
	if resp.IsError {
		w.WriteHeader(409)
		return
	}
	_, err := tx.Exec(`INSERT INTO output_files(execution_id,path,file_id)
 SELECT ?,?,id FROM uploads WHERE issuer='' AND subject=? AND request_id=?
 ON CONFLICT(execution_id,path) DO NOTHING`, e.ExecutionID, u.Path, e.ConnectionID, args.Request)
	if err != nil || tx.Commit() != nil {
		w.WriteHeader(503)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(201)
	_ = json.NewEncoder(w).Encode(resp.StructuredContent)
}

func sealOutputs(tx *sql.Tx, a catalog.Action, e webhook.Envelope, execution string, data []byte) bool {
	var values map[string]json.RawMessage
	if json.Unmarshal(data, &values) != nil {
		return false
	}
	for name, field := range a.Outputs {
		if field.File == nil {
			continue
		}
		if !expectsFile(a, e, "/"+name) {
			if _, present := values[name]; present {
				return false
			}
			continue
		}
		var id, sha string
		if json.Unmarshal(values[name], &id) != nil {
			return false
		}
		err := tx.QueryRow(`UPDATE output_files SET sha=(SELECT sha FROM uploads WHERE id=?1)
 WHERE file_id=?1 AND execution_id=?2 AND path=?3 AND EXISTS(
 SELECT 1 FROM uploads WHERE id=?1 AND sha<>'' AND action_id IS NULL AND expires>?4)
 RETURNING sha`, id, execution, "/"+name, time.Now().Unix()).Scan(&sha)
		if err != nil || sha == "" {
			return false
		}
		if _, err = tx.Exec(`INSERT INTO output_manifests SELECT ?,?,id,filename,mime,size,sha,? FROM uploads WHERE id=?`, execution, "/"+name, reviewNow().UnixMilli(), id); err != nil {
			return false
		}
		if _, err = tx.Exec("INSERT INTO generated_files(action_id,file_id,output) VALUES(?,?,1)", e.ActionID, id); err != nil {
			return false
		}
	}
	return true
}
