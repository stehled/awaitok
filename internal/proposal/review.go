package proposal

import (
	"awaitok/internal/activity"
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"log/slog"

	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html/template"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

//go:embed review.html
var reviewHTML string
var pages = template.Must(template.New("review").Parse(reviewHTML))

type item struct {
	ID, Type, Status  string
	Revision, Expires int64
}

func (i item) Deadline() string { return time.UnixMilli(i.Expires).UTC().Format(time.RFC3339) }

type detail struct {
	Proposer            catalog.Principal
	BlockedRule         string
	CSRF                string
	RequireConfirmation bool
	Confirmation        string
	item
	Hash     string
	Bytes    []byte
	Envelope webhook.Envelope
	Fields   field
	Raw      string
	Editors  []editor
	Changes  []change
}

type field struct {
	Label, Value string
	Children     []field
}

func describe(key string, schema *jsonschema.Schema, value any) field {
	f := field{}
	for schema != nil {
		if f.Label == "" {
			f.Label = schema.Title
		}
		if schema.Ref == nil {
			break
		}
		schema = schema.Ref
	}
	if f.Label == "" {
		f.Label = key
	}
	if schema == nil {
		schema = &jsonschema.Schema{}
	}
	switch v := value.(type) {
	case map[string]any:
		for _, name := range slices.Sorted(maps.Keys(v)) {
			f.Children = append(f.Children, describe(name, schema.Properties[name], v[name]))
		}
	case []any:
		for i, child := range v {
			f.Children = append(f.Children, describe(strconv.Itoa(i+1), schema.Items2020, child))
		}
	case string:
		f.Value = v
		return f
	}
	if len(f.Children) == 0 {
		data, _ := json.Marshal(value)
		f.Value = string(data)
	}
	return f
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func loadDetail(ctx context.Context, q queryer, id string) (detail, error) {
	var d detail
	err := q.QueryRowContext(ctx, `SELECT a.id,a.type,`+reviewStatus+`,a.current_revision,a.expires_at,r.hash,r.envelope,a.issuer,a.subject,
 CASE WHEN a.status='blocked' AND a.current_revision=1 AND policy.outcome='blocked' AND policy.stale=0 THEN policy.rule_id ELSE '' END
 FROM actions a JOIN revisions r ON r.action_id=a.id AND r.revision=a.current_revision LEFT JOIN policy_results policy ON policy.action_id=a.id WHERE a.id=?`, reviewNow().UnixMilli(), id).Scan(&d.ID, &d.Type, &d.Status, &d.Revision, &d.Expires, &d.Hash, &d.Bytes, &d.Proposer.Issuer, &d.Proposer.Subject, &d.BlockedRule)
	if err == nil {
		err = json.Unmarshal(d.Bytes, &d.Envelope)
	}
	return d, err
}

func Review(d *catalog.Deployment, s *Store, verify Verify) http.Handler {
	mux := http.NewServeMux()
	secret := []byte(rand.Text())
	s.operations(mux, d, verify, secret)
	token := func(r *http.Request, v detail) string {
		mac := hmac.New(sha256.New, secret)
		json.NewEncoder(mac).Encode([]string{r.Header.Get(d.Access.AssertionHeader()), v.ID, v.Hash})
		return hex.EncodeToString(mac.Sum(nil))
	}
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		p, err := verify(r)
		if err != nil {
			http.Error(w, "unauthorized", 401)
			return
		}
		allowed := grantedActions(d, p, "approve")
		if len(allowed) == 0 {
			http.Error(w, "forbidden", 403)
			return
		}
		rows, err := s.db.QueryContext(r.Context(), `SELECT id,type,status,current_revision,expires_at,
 COALESCE(json_extract(CAST(envelope AS TEXT),'$.connection_id'),'')
 FROM actions JOIN revisions ON action_id=id AND revision=current_revision WHERE status IN ('pending','blocked') AND expires_at>? ORDER BY expires_at,id`, reviewNow().UnixMilli())
		if err != nil {
			http.Error(w, "inbox unavailable", 500)
			return
		}
		defer rows.Close()
		var list []item
		for rows.Next() {
			var i item
			var account string
			if err := rows.Scan(&i.ID, &i.Type, &i.Status, &i.Revision, &i.Expires, &account); err != nil {
				http.Error(w, "inbox unavailable", 500)
				return
			}
			if _, ok := allowed[actionConnection{i.Type, account}]; ok {
				list = append(list, i)
			}
		}
		if rows.Err() != nil {
			http.Error(w, "inbox unavailable", 500)
			return
		}
		pages.ExecuteTemplate(w, "inbox", struct {
			Items []item
			Demo  bool
		}{list, d.Access.Demo})
	})
	mux.HandleFunc("GET /actions/{id}", func(w http.ResponseWriter, r *http.Request) {
		p, err := verify(r)
		if err != nil {
			http.Error(w, "unauthorized", 401)
			return
		}
		// A sweep must not split the current revision and its original diff.
		tx, err := s.db.BeginTx(r.Context(), nil)
		if err != nil {
			http.Error(w, "review unavailable", 500)
			return
		}
		defer tx.Rollback()
		view, err := loadDetail(r.Context(), tx, r.PathValue("id"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		a, ok := reviewGrant(d, p, view.Type, view.Envelope.ConnectionID)
		if !ok {
			http.Error(w, "forbidden", 403)
			return
		}
		if view.Status != "pending" && view.Status != "blocked" {
			view.BlockedRule = ""
			if !d.Allows(p, a, "history") || !d.AllowsConnection(p, a, view.Envelope.ConnectionID, "history") {
				http.Error(w, "forbidden", 403)
				return
			}
		} else if view.Status == "pending" || view.BlockedRule != "" {
			view.CSRF = token(r, view)
			view.RequireConfirmation = a.Approval.RequireConfirmation
		}
		if err := view.prepare(r.Context(), tx, a); err != nil {
			http.Error(w, "invalid action", 500)
			return
		}
		tx.Rollback()
		pages.ExecuteTemplate(w, "detail", view)
	})
	mux.HandleFunc("POST /actions/{id}/decision", func(w http.ResponseWriter, r *http.Request) {
		p, err := verify(r)
		if err != nil {
			http.Error(w, "unauthorized", 401)
			return
		}
		if r.Header.Get("Origin") != d.Access.ReviewOrigin() || r.ParseForm() != nil || len(r.PostForm["csrf"]) != 1 {
			http.Error(w, "forbidden", 403)
			return
		}
		ctx := r.Context()
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			http.Error(w, "decision unavailable", 500)
			return
		}
		defer tx.Rollback()
		view, err := loadDetail(ctx, tx, r.PathValue("id"))
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "decision unavailable", 500)
			return
		}
		a, ok := reviewGrant(d, p, view.Type, view.Envelope.ConnectionID)
		if !ok {
			http.Error(w, "forbidden", 403)
			return
		}
		f := r.PostForm
		if len(f["revision"]) != 1 || len(f["hash"]) != 1 || f.Get("revision") != strconv.FormatInt(view.Revision, 10) || f.Get("hash") != view.Hash {
			http.Error(w, "stale revision", 409)
			return
		}
		if !hmac.Equal([]byte(f.Get("csrf")), []byte(token(r, view))) {
			http.Error(w, "forbidden", 403)
			return
		}
		op := f.Get("decision")
		if r.URL.RawQuery != "" || len(f["decision"]) != 1 {
			http.Error(w, "invalid decision", 400)
			return
		}
		now := reviewNow().UnixMilli()
		if (view.Status != "pending" && (view.BlockedRule == "" || (op != "edit" && op != "reject"))) || now >= view.Expires || !view.current(a, d) {
			http.Error(w, "action unavailable", 409)
			return
		}
		roles := d.RolesFor(view.Proposer)
		if op == "approve" || op == "confirm" {
			data, err := jsonschema.UnmarshalJSON(bytes.NewReader(view.Envelope.Payload))
			if err != nil || a.Prohibition(view.Proposer, roles, data.(map[string]any)) != "" {
				http.Error(w, "approval prohibited", 409)
				return
			}
		}
		required := a.Approval.RequireConfirmation
		switch {
		case op == "edit":
			fields, err := saveEdit(ctx, tx, p, view, a, roles, f)
			if len(fields) > 0 {
				http.Error(w, fields[0].Pointer+" "+fields[0].Reason, 422)
				return
			}
			if err != nil || tx.Commit() != nil {
				http.Error(w, "edit unavailable", 500)
				return
			}
			activity.Log(slog.LevelInfo, "review", "review_edited", slog.String("action_id", view.ID), slog.Int64("revision", view.Revision+1))
			http.Redirect(w, r, "/actions/"+view.ID, http.StatusSeeOther)
			return
		case required && op == "confirm" && len(f) == 4:
			view.Confirmation = rand.Text()
			_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO confirmations(action_id,issuer,subject,hash,nonce_digest) VALUES(?,?,?,?,?)`, view.ID, p.Issuer, p.Subject, view.Hash, digest([]byte(view.Confirmation)))
			if err != nil || view.prepare(ctx, tx, a) != nil || tx.Commit() != nil {
				http.Error(w, "confirmation unavailable", 500)
				return
			}
			view.CSRF = token(r, view)
			pages.ExecuteTemplate(w, "detail", view)
			return
		case required && (op == "cancel" || op == "approve"):
			if len(f) != 5 || len(f["confirmation"]) != 1 {
				http.Error(w, "confirmation required", 403)
				return
			}
			var matched int
			err := tx.QueryRowContext(ctx, `DELETE FROM confirmations WHERE action_id=? AND issuer=? AND subject=? AND hash=? AND nonce_digest=? RETURNING 1`, view.ID, p.Issuer, p.Subject, view.Hash, digest([]byte(f.Get("confirmation")))).Scan(&matched)
			if errors.Is(err, sql.ErrNoRows) {
				http.Error(w, "confirmation required", 403)
				return
			}
			if err != nil {
				http.Error(w, "confirmation unavailable", 500)
				return
			}
			if op == "cancel" {
				if tx.Commit() != nil {
					http.Error(w, "confirmation unavailable", 500)
					return
				}
				http.Redirect(w, r, "/actions/"+view.ID, http.StatusSeeOther)
				return
			}
		case (op == "reject" || op == "approve") && len(f) == 4:
		default:
			http.Error(w, "invalid decision", 400)
			return
		}
		event := map[string]string{"approve": "approved", "reject": "rejected"}[op]
		if err := recordDecision(ctx, tx, p, view, now, event); err != nil || tx.Commit() != nil {
			http.Error(w, "decision unavailable", 500)
			return
		}
		activity.Log(slog.LevelInfo, "review", "review_decided", slog.String("action_id", view.ID), slog.Int64("revision", view.Revision), slog.String("status", event))
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	return mux
}

func reviewGrant(d *catalog.Deployment, p catalog.Principal, kind, connection string) (catalog.Action, bool) {
	for _, a := range d.Actions {
		if a.Type == kind {
			return a, d.AllowsConnection(p, a, connection, "approve") && d.Allows(p, a, "approve")
		}
	}
	return catalog.Action{}, false
}

func recordDecision(ctx context.Context, tx *sql.Tx, p catalog.Principal, v detail, now int64, event string) error {
	_, err := tx.ExecContext(ctx, `UPDATE actions SET status=? WHERE id=?`, event, v.ID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO audit(action_id,revision,event,at,issuer,subject) VALUES(?,?,?,?,?,?)`, v.ID, v.Revision, event, now, p.Issuer, p.Subject)
	if err != nil {
		return err
	}
	if event != "approved" {
		return nil
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO approval_hashes(action_id,hash) VALUES(?,?)", v.ID, v.Hash); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO outbox(action_id,revision,destination,envelope) VALUES(?,?,?,?)`, v.ID, v.Revision, v.Envelope.Destination, v.Bytes)
	return err
}
