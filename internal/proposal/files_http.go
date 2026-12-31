package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/internal/webui"
	"awaitok/pkg/webhook"
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

func bearer(r *http.Request, prefix string) string {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(r.Header.Values("Authorization")) != 1 || len(token) != 47 || !strings.HasPrefix(token, prefix) {
		return ""
	}
	return digest([]byte(token))
}

func (s *Store) Files(d *catalog.Deployment) http.Handler {
	mux := http.NewServeMux()
	f := d.Files
	origin, _ := url.Parse(f.PublicBaseURL)
	// Slow uploads must not use up the capacity executors need for downloads.
	uploads := newLimiter(f.Upload.Slots, f.Upload.SlotsPerUser)
	downloads := make(chan struct{}, f.Download.Slots)

	mux.HandleFunc("PUT /v1/uploads/{file}/content", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("file")
		if _, ok := s.writing.LoadOrStore(id, true); ok {
			http.Error(w, "busy", http.StatusConflict)
			return
		}
		defer s.writing.Delete(id)
		s.upload(w, r, d, id, uploads)
	})
	mux.HandleFunc("GET /v1/actions/{id}/revisions/{revision}/files/{file}", func(w http.ResponseWriter, r *http.Request) {
		select {
		case downloads <- struct{}{}:
			defer func() { <-downloads }()
		default:
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		s.download(w, r, d, nil)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if !f.Enabled || r.Host != origin.Host || r.URL.RawQuery != "" || r.Header.Get("Origin") != "" {
			http.NotFound(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Store) upload(w http.ResponseWriter, r *http.Request, d *catalog.Deployment, id string, slots *limiter) {
	ctx := r.Context()
	token := bearer(r, "aku_")
	var size int64
	var kind string
	var p catalog.Principal
	err := s.db.QueryRowContext(ctx, `SELECT size,mime,issuer,subject FROM uploads WHERE id=? AND token_hash=? AND sha='' AND expires>?`, id, token, time.Now().Unix()).Scan(&size, &kind, &p.Issuer, &p.Subject)
	f := d.Files
	allowed := d.CanUpload(p)
	if err == nil && p.Issuer == "" {
		err = s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM output_files f JOIN execution_rounds x USING(execution_id)
 JOIN actions a ON a.id=x.action_id WHERE f.file_id=? AND x.outcome IS NULL AND a.connection_id=? AND a.purged=0)`, id, p.Subject).Scan(&allowed)
	}
	if err != nil || !allowed || size > f.Upload.Max || !slices.Contains(f.Types, kind) {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("If-None-Match") != "*" || len(r.Header.Values("If-None-Match")) != 1 {
		http.Error(w, "expected If-None-Match: *", http.StatusPreconditionRequired)
		return
	}
	if r.ContentLength != size || r.Header.Get("Content-Type") != kind || r.Header.Get("Content-Encoding") != "" {
		http.Error(w, "metadata mismatch", http.StatusBadRequest)
		return
	}
	// p is the user who reserved the file, or the Connection for an output.
	if !slots.acquire(p) {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	defer slots.release(p)
	if !s.startWrite(f.MinFree, size) {
		http.Error(w, "insufficient storage", http.StatusInsufficientStorage)
		return
	}
	defer s.finishWrite(size)
	body := bufio.NewReader(r.Body)
	prefix, err := body.Peek(int(min(size, 512)))
	if err != nil {
		http.Error(w, "incomplete upload", http.StatusBadRequest)
		return
	}
	detected, _, _ := mime.ParseMediaType(http.DetectContentType(prefix))
	if detected != kind {
		http.Error(w, "content type mismatch", http.StatusUnsupportedMediaType)
		return
	}
	sha, err := s.blobs.Put(ctx, id, size, body)
	if err != nil {
		s.storage.writeErrors.Add(1)
		s.discardPending(id)
		if errors.Is(err, io.ErrUnexpectedEOF) {
			http.Error(w, "incomplete upload", http.StatusBadRequest)
			return
		}
		http.Error(w, "storage unavailable", http.StatusInternalServerError)
		return
	}
	now := time.Now().Unix()
	var stored string
	err = s.db.QueryRowContext(ctx, `UPDATE uploads SET sha=?,token_hash=NULL,expires=? WHERE id=? AND token_hash=? AND expires>? AND sha='' RETURNING id`, sha, now+f.Upload.Unattached, id, token, now).Scan(&stored)
	if err != nil {
		s.storage.writeErrors.Add(1)
		s.discardPending(id)
		http.Error(w, "reservation changed", http.StatusConflict)
		return
	}
	s.storage.uploadBytes.Add(size)
	w.WriteHeader(http.StatusCreated)
}

func canRead(d *catalog.Deployment, p catalog.Principal, kind, conn string) bool {
	a := actionsByType(d)[kind]
	return d.Files.Enabled && d.Connections[conn].Files.Enabled && d.Allows(p, a, "read_files") && d.AllowsConnection(p, a, conn, "read_files")
}

func (s *Store) download(w http.ResponseWriter, r *http.Request, d *catalog.Deployment, verify Verify) {
	ctx := r.Context()
	id, file := r.PathValue("id"), r.PathValue("file")
	revision, err := strconv.ParseInt(r.PathValue("revision"), 10, 64)
	var p catalog.Principal
	if verify != nil {
		var authErr error
		p, authErr = verify(r)
		if authErr != nil {
			http.NotFound(w, r)
			return
		}
	} else if bearer(r, "akd_") == "" {
		http.NotFound(w, r)
		return
	}
	var e webhook.Envelope
	var raw []byte
	var hash, kind, status string
	var deadline int64
	var current int64
	if err != nil || s.db.QueryRowContext(ctx, `SELECT r.envelope,r.hash,a.type,a.status,a.current_revision,a.expires_at FROM revisions r JOIN actions a ON a.id=r.action_id WHERE a.id=? AND r.revision=? AND a.purged=0`, id, revision).Scan(&raw, &hash, &kind, &status, &current, &deadline) != nil || digest(raw) != hash || json.Unmarshal(raw, &e) != nil {
		http.NotFound(w, r)
		return
	}
	// Do not expose expired content through history while a cleanup batch is pending.
	if status == "rejected" || status == "expired" || (status == "pending" || status == "blocked") && deadline <= reviewNow().UnixMilli() {
		http.NotFound(w, r)
		return
	}
	conn := e.ConnectionID
	if !d.Files.Enabled || !d.Connections[conn].Files.Enabled {
		http.NotFound(w, r)
		return
	}
	output := false
	if verify == nil {
		view := detail{item: item{ID: id, Revision: revision}, Hash: hash, Bytes: raw, Envelope: e}
		if status != "approved" || current != revision || !view.current(actionsByType(d)[kind], d) || !s.authorizeDownload(r, d.Connections[conn], e) {
			http.NotFound(w, r)
			return
		}
	} else {
		a := actionsByType(d)[kind]
		allowed := func(role string) bool { return d.Allows(p, a, role) && d.AllowsConnection(p, a, conn, role) }
		reviewable := revision == current && deadline > reviewNow().UnixMilli() && (status == "pending" || status == "blocked")
		authorized := allowed("history") || reviewable && allowed("approve")
		if !canRead(d, p, kind, conn) || !authorized {
			http.NotFound(w, r)
			return
		}
		if status == "approved" && current == revision && allowed("history") && !slices.ContainsFunc(e.Files, func(f webhook.File) bool { return f.ID == file }) {
			e.Files, err = outputAttachments(ctx, s.db, id, revision)
			if err != nil {
				http.NotFound(w, r)
				return
			}
			output = true
		}
	}
	for _, f := range e.Files {
		if f.ID != file {
			continue
		}
		var exists int
		if s.db.QueryRowContext(ctx, "SELECT 1 FROM action_files WHERE action_id=? AND output=? AND id=? AND sha=?", id, output, file, f.SHA256).Scan(&exists) != nil {
			http.NotFound(w, r)
			return
		}
		content, err := s.blobs.Open(ctx, file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = content.Close() }()
		kind, disposition := "application/octet-stream", "attachment"
		csp := "default-src 'none'; sandbox"
		if verify != nil && r.URL.Query().Get("preview") == "1" {
			kind = webui.PreviewType(f.ContentType)
			if kind == "" {
				http.NotFound(w, r)
				return
			}
			disposition = "inline"
			if kind == "application/pdf" {
				// Chromium blocks its built-in PDF viewer in sandboxed documents.
				csp = "default-src 'none'; object-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
			}
			w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
			w.Header().Set("Referrer-Policy", "no-referrer")
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": f.Filename}))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("ETag", strconv.Quote(f.SHA256))
		http.ServeContent(&downloadMeter{ResponseWriter: w, stats: &s.storage}, r, "", time.Time{}, content)
		return
	}
	http.NotFound(w, r)
}

// Verify the grant before public-key work. A unique insert claims the proof
// across simultaneous readers and process restarts before any bytes are sent.
func (s *Store) authorizeDownload(r *http.Request, c catalog.Connection, e webhook.Envelope) bool {
	auth := c.ExecutorAuth
	token := bearer(r, "akd_")
	var expires int64
	err := s.db.QueryRowContext(r.Context(), `SELECT expires FROM file_grants
 WHERE token_hash=? AND action_id=? AND revision=? AND connection=? AND executor_pin=? AND expires>?`,
		token, e.ActionID, e.Revision, e.ConnectionID, auth.Fingerprint, time.Now().Unix()).Scan(&expires)
	if err != nil {
		return false
	}
	switch auth.Mode {
	case "", "bearer":
		return true
	case "signature":
		if auth.Fingerprint == "" {
			return false
		}
		verifier := auth.Verifier
		verifier.TargetURI = c.Files.Origin + r.URL.RequestURI()
		nonce, until, err := verifier.VerifyDownload(r)
		if err != nil {
			return false
		}
		now := time.Now().Unix()
		if now >= until || now >= expires {
			return false
		}
		_, err = s.db.ExecContext(r.Context(), "INSERT INTO download_nonces(executor_pin,nonce,expires) VALUES(?,?,?)", auth.Fingerprint, nonce, until)
		return err == nil
	default:
		return false
	}
}
