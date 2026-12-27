package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const fileTables = `
CREATE TABLE uploads(
 id TEXT PRIMARY KEY,issuer TEXT NOT NULL,subject TEXT NOT NULL,request_id TEXT,
 filename TEXT NOT NULL,mime TEXT NOT NULL,size INTEGER NOT NULL,
 sha TEXT NOT NULL DEFAULT '',token_hash TEXT,expires INTEGER NOT NULL,action_id TEXT,
 UNIQUE(issuer,subject,request_id)
);
CREATE INDEX upload_action ON uploads(action_id,expires);
CREATE TABLE file_grants(
 token_hash TEXT PRIMARY KEY,action_id TEXT NOT NULL, revision INTEGER NOT NULL,
 connection TEXT NOT NULL,expires INTEGER NOT NULL
);
CREATE INDEX file_grant_action ON file_grants(action_id);
CREATE INDEX file_expiry ON file_grants(expires);
PRAGMA user_version=6;`

var errAttachment = errors.New("file unavailable or outside policy")

func newToken(prefix string) string {
	var b [32]byte
	rand.Read(b[:])
	return prefix + base64.RawURLEncoding.EncodeToString(b[:])
}

func attach(ctx context.Context, tx *sql.Tx, p catalog.Principal, a catalog.Action, limits catalog.FileLimits, id string, payload any) ([]webhook.File, error) {
	refs, err := a.FileRefs(payload)
	if err != nil || len(refs) > limits.Count || len(refs) > 0 && !limits.Enabled {
		return nil, errAttachment
	}
	var files []webhook.File
	remaining := limits.Total
	for _, ref := range refs {
		var f webhook.File
		err := tx.QueryRowContext(ctx, `UPDATE uploads SET action_id=? WHERE id=? AND issuer=? AND subject=? AND action_id IS NULL AND expires>? AND sha!='' RETURNING id,filename,mime,size,sha`, id, ref.ID, p.Issuer, p.Subject, time.Now().Unix()).Scan(&f.ID, &f.Filename, &f.ContentType, &f.Size, &f.SHA256)
		if err != nil && err != sql.ErrNoRows {
			return nil, err
		}
		if err != nil || f.Size > limits.Max || !slices.Contains(limits.Types, f.ContentType) || f.Size > remaining || f.Size > ref.Policy.MaxBytes || !slices.Contains(ref.Policy.ContentTypes, f.ContentType) {
			return nil, fmt.Errorf("/payload%s: %w", ref.Path, errAttachment)
		}
		remaining -= f.Size
		files = append(files, f)
	}
	return files, nil
}

type uploadArgs struct {
	Filename string `json:"filename"`
	MIME     string `json:"content_type"`
	Size     int64  `json:"size"`
	Request  string `json:"request_id"`
}

func (s *Store) fileTools(server *mcp.Server, d *catalog.Deployment, p catalog.Principal, authorized map[string]bool) {
	if !d.CanUpload(p) {
		return
	}
	f := d.Files
	types, _ := json.Marshal(f.Types)
	for _, tool := range []struct{ name, desc string }{
		{"create_upload", "Reserve a file. PUT raw bytes with the returned bearer token and If-None-Match: *."},
		{"get_file", "Inspect your file metadata."},
		{"delete_file", "Delete your unattached file."},
	} {
		schema := `{"type":"object","properties":{"file_id":{"type":"string","format":"uuid"}},"required":["file_id"],"additionalProperties":false}`
		if tool.name == "create_upload" {
			schema = fmt.Sprintf(`{"type":"object","properties":{"filename":{"type":"string","minLength":1,"maxLength":255},"content_type":{"type":"string","enum":%s},"size":{"type":"integer","minimum":1,"maximum":%d},"request_id":{"type":"string","minLength":1,"maxLength":128}},"required":["filename","content_type","size"],"additionalProperties":false}`, types, f.Upload.Max)
		}
		authorized[tool.name] = true
		server.AddTool(&mcp.Tool{Name: tool.name, Description: tool.desc, InputSchema: json.RawMessage(schema)}, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			raw := req.Params.Arguments
			var fields map[string]json.RawMessage
			if !d.CanUpload(p) || json.Unmarshal(raw, &fields) != nil {
				return failure("invalid arguments"), nil
			}
			if tool.name == "create_upload" {
				var a uploadArgs
				for k := range fields {
					if k != "filename" && k != "size" && k != "content_type" && k != "request_id" {
						return failure("unknown argument"), nil
					}
				}
				if json.Unmarshal(raw, &a) != nil || a.Size < 1 || a.Size > f.Upload.Max || !slices.Contains(f.Types, a.MIME) || len(a.Request) > 128 || fields["request_id"] != nil && a.Request == "" || !validFilename(a.Filename) {
					return failure("invalid file metadata"), nil
				}
				return s.reserve(ctx, p, f, a), nil
			}
			var id string
			if len(fields) != 1 || json.Unmarshal(fields["file_id"], &id) != nil || uuid.Validate(id) != nil {
				return failure("invalid file_id"), nil
			}
			if tool.name == "delete_file" {
				var deleted string
				if s.db.QueryRowContext(ctx, "DELETE FROM uploads WHERE id=? AND issuer=? AND subject=? AND action_id IS NULL RETURNING id", id, p.Issuer, p.Subject).Scan(&deleted) != nil {
					return failure("file unavailable"), nil
				}
				s.drainDeletes(ctx)
				return success(map[string]string{"file_id": id, "status": "deleted"}), nil
			}
			var info webhook.File
			var status string
			err := s.db.QueryRowContext(ctx, `SELECT id,filename,mime,size,sha,CASE WHEN action_id IS NOT NULL THEN 'attached' WHEN sha='' THEN 'pending_upload' ELSE 'ready' END FROM uploads WHERE id=? AND issuer=? AND subject=? AND (expires>? OR action_id IS NOT NULL)`, id, p.Issuer, p.Subject, time.Now().Unix()).Scan(&info.ID, &info.Filename, &info.ContentType, &info.Size, &info.SHA256, &status)
			if err != nil {
				return failure("file unavailable"), nil
			}
			return success(map[string]any{"file_id": id, "status": status, "file": info}), nil
		})
	}
}

func validFilename(name string) bool {
	return strings.TrimSpace(name) != "" && name != "." && name != ".." && len(name) <= 255 && !strings.ContainsAny(name, "/\\") && strings.IndexFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) }) < 0
}

func (s *Store) reserve(ctx context.Context, p catalog.Principal, f catalog.FileSettings, a uploadArgs) *mcp.CallToolResult {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return failure("storage unavailable")
	}
	defer func() { _ = tx.Rollback() }()
	result := s.reserveTx(ctx, tx, p, f, a)
	if !result.IsError && tx.Commit() != nil {
		return failure("storage unavailable")
	}
	return result
}

func (s *Store) reserveTx(ctx context.Context, tx *sql.Tx, p catalog.Principal, f catalog.FileSettings, a uploadArgs) *mcp.CallToolResult {
	now := time.Now().Unix()
	token := newToken("aku_")
	id := uuid.NewString()
	expires := now + f.Upload.TTL
	var prior uploadArgs
	var sha string
	var attached bool
	err := tx.QueryRowContext(ctx, `SELECT id,filename,mime,size,request_id,sha,action_id IS NOT NULL,expires FROM uploads WHERE issuer=? AND subject=? AND request_id=?`, p.Issuer, p.Subject, a.Request).Scan(&id, &prior.Filename, &prior.MIME, &prior.Size, &prior.Request, &sha, &attached, &expires)
	switch err {
	case nil:
		if prior != a {
			r := failure("request_id already used for different metadata")
			r.StructuredContent = map[string]any{"status": 409, "code": "request_id_conflict"}
			return r
		}
		if attached {
			return success(map[string]string{"file_id": id, "status": "attached"})
		}
		if expires <= now {
			return failure("file expired")
		}
		if sha != "" {
			return success(map[string]string{"file_id": id, "status": "ready"})
		}
		_, err = tx.ExecContext(ctx, "UPDATE uploads SET token_hash=? WHERE id=?", digest([]byte(token)), id)
	case sql.ErrNoRows:
		var total, user, pending int64
		var count int
		err = tx.QueryRowContext(ctx, `SELECT coalesce(sum(size),0),
 coalesce(sum(size) FILTER(WHERE issuer=?1 AND subject=?2),0),
 coalesce(sum(size) FILTER(WHERE sha=''),0),
 count(*) FILTER(WHERE issuer=?1 AND subject=?2 AND action_id IS NULL AND NOT EXISTS(SELECT 1 FROM generated_files WHERE file_id=uploads.id)) FROM uploads`, p.Issuer, p.Subject).Scan(&total, &user, &pending, &count)
		if err != nil || total+a.Size > f.Storage || user+a.Size > f.Upload.User || count >= 100 {
			return failure("file quota exceeded")
		}
		if !s.hasSpace(f.MinFree, pending+a.Size) {
			return failure("insufficient storage")
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO uploads(id,issuer,subject,filename,mime,size,request_id,token_hash,expires) VALUES(?,?,?,?,?,?,nullif(?,''),?,?)`, id, p.Issuer, p.Subject, a.Filename, a.MIME, a.Size, a.Request, digest([]byte(token)), expires)
	}
	if err != nil {
		return failure("storage unavailable")
	}
	return success(map[string]any{"file_id": id, "status": "pending_upload", "upload": map[string]any{"method": "PUT", "url": f.PublicBaseURL + "/v1/uploads/" + id + "/content", "token": token, "expires_at": expires}})
}
