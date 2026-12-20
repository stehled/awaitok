package proposal

import (
	"awaitok/internal/catalog"
	"awaitok/pkg/webhook"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const blockSize = 256 << 10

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
	var writing sync.Map
	mux.HandleFunc("PUT /v1/uploads/{file}/content", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("file")
		if _, ok := writing.LoadOrStore(id, true); ok {
			http.Error(w, "busy", http.StatusConflict)
			return
		}
		defer writing.Delete(id)
		s.upload(w, r, d, id)
	})
	mux.HandleFunc("GET /v1/actions/{id}/revisions/{revision}/files/{file}", func(w http.ResponseWriter, r *http.Request) {
		s.download(w, r, d, nil)
	})
	slots := make(chan struct{}, f.Download.Slots)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		if !f.Enabled || r.Host != origin.Host || r.URL.RawQuery != "" || r.Header.Get("Origin") != "" {
			http.NotFound(w, r)
			return
		}
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func (s *Store) upload(w http.ResponseWriter, r *http.Request, d *catalog.Deployment, id string) {
	ctx := r.Context()
	token := bearer(r, "aku_")
	var size int64
	var kind string
	var p catalog.Principal
	err := s.db.QueryRowContext(ctx, `SELECT size,mime,issuer,subject FROM uploads WHERE id=? AND token_hash=? AND sha='' AND expires>?`, id, token, time.Now().Unix()).Scan(&size, &kind, &p.Issuer, &p.Subject)
	f := d.Files
	if err != nil || !d.CanUpload(p) || size > f.Upload.Max || !slices.Contains(f.Types, kind) {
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
	if _, err = s.db.ExecContext(ctx, "DELETE FROM file_blocks WHERE file_id=?", id); err != nil {
		http.Error(w, "storage unavailable", http.StatusInternalServerError)
		return
	}
	hash := sha256.New()
	buf := make([]byte, blockSize)
	for offset := int64(0); offset < size; offset += blockSize {
		chunk := buf[:min(int64(blockSize), size-offset)]
		if _, err = io.ReadFull(r.Body, chunk); err != nil {
			http.Error(w, "incomplete upload", http.StatusBadRequest)
			return
		}
		if offset == 0 {
			detected, _, _ := mime.ParseMediaType(http.DetectContentType(chunk))
			if detected != kind {
				http.Error(w, "content type mismatch", http.StatusUnsupportedMediaType)
				return
			}
		}
		hash.Write(chunk)
		_, err = s.db.ExecContext(ctx, "INSERT INTO file_blocks(file_id,part,data) VALUES(?,?,?)", id, offset/blockSize, chunk)
		if err != nil {
			http.Error(w, "storage unavailable", http.StatusInternalServerError)
			return
		}
	}
	now := time.Now().Unix()
	var stored string
	err = s.db.QueryRowContext(ctx, `UPDATE uploads SET sha=?,token_hash=NULL,expires=? WHERE id=? AND token_hash=? AND expires>? AND sha='' RETURNING id`, fmt.Sprintf("%x", hash.Sum(nil)), now+f.Upload.Unattached, id, token, now).Scan(&stored)
	if err != nil {
		http.Error(w, "reservation changed", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// ReadAt keeps database locks out of network writes, including Range requests.
type fileReader struct {
	part  int64
	block []byte
	ctx   context.Context
	store *Store
	id    string
}

func (b *fileReader) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for len(p) > 0 {
		if b.block == nil || off/blockSize != b.part {
			var block []byte
			if err := b.store.db.QueryRowContext(b.ctx, "SELECT data FROM file_blocks WHERE file_id=? AND part=?", b.id, off/blockSize).Scan(&block); err != nil {
				return n, err
			}
			b.block, b.part = block, off/blockSize
		}
		block := b.block
		start := off % blockSize
		if start >= int64(len(block)) {
			return n, io.ErrUnexpectedEOF
		}
		count := copy(p, block[start:])
		n += count
		off += int64(count)
		p = p[count:]
	}
	return n, nil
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
	}
	for _, f := range e.Files {
		if f.ID != file {
			continue
		}
		var exists int
		if s.db.QueryRowContext(ctx, "SELECT 1 FROM uploads WHERE action_id=? AND id=? AND sha=?", id, file, f.SHA256).Scan(&exists) != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Filename}))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("ETag", strconv.Quote(f.SHA256))
		http.ServeContent(w, r, "", time.Time{}, io.NewSectionReader(&fileReader{ctx: ctx, store: s, id: file}, 0, f.Size))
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
