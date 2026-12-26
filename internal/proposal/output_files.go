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

// A sealed file moves to a single approved consumer. Its immutable ID and
// digest then use the ordinary attachment lifecycle and download grants.
func transferFiles(ctx context.Context, tx *sql.Tx, v detail, a catalog.Action, limits catalog.FileLimits, payload any, files map[string]string) ([]webhook.File, error) {
	refs, err := a.FileRefs(payload)
	if err != nil || !limits.Enabled || len(refs) != len(files) || len(refs) > limits.Count {
		return nil, errResolution
	}
	var manifest []webhook.File
	remaining := limits.Total
	for _, ref := range refs {
		var file webhook.File
		err := tx.QueryRowContext(ctx, `UPDATE uploads SET action_id=? WHERE id=? AND action_id IS NULL AND expires>? AND sha<>''
 AND EXISTS(SELECT 1 FROM output_files o JOIN execution_outputs x USING(execution_id) WHERE o.file_id=uploads.id AND x.action_id=? AND o.sha=uploads.sha)
 RETURNING id,filename,mime,size,sha`, v.ID, ref.ID, time.Now().Unix(), files[ref.ID]).Scan(&file.ID, &file.Filename, &file.ContentType, &file.Size, &file.SHA256)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if err != nil || file.Size > min(remaining, limits.Max, ref.Policy.MaxBytes) || !slices.Contains(limits.Types, file.ContentType) || !slices.Contains(ref.Policy.ContentTypes, file.ContentType) {
			return nil, errResolution
		}
		manifest = append(manifest, file)
		remaining -= file.Size
	}
	return manifest, nil
}

// Use an empty issuer, which is forbidden on the MCP channel. The execution
// ID and output path form an idempotency key scoped to this Connection.
func (s *Store) reserveOutput(w http.ResponseWriter, r *http.Request, tx *sql.Tx, d *catalog.Deployment, a catalog.Action, e webhook.Envelope, u webhook.OutputUpload) {
	policy := a.Outputs[strings.TrimPrefix(u.Path, "/")].File
	f := d.Files
	if !strings.HasPrefix(u.Path, "/") || !f.Enabled || policy == nil || !validFilename(u.Filename) || u.Size <= 0 || u.Size > min(f.Upload.Max, policy.MaxBytes) || !slices.Contains(f.Types, u.ContentType) || !slices.Contains(policy.ContentTypes, u.ContentType) {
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

func sealOutputs(tx *sql.Tx, a catalog.Action, execution string, data []byte) bool {
	var values map[string]json.RawMessage
	if json.Unmarshal(data, &values) != nil {
		return false
	}
	for name, field := range a.Outputs {
		if field.File == nil {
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
	}
	return true
}
