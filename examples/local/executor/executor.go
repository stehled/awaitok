// Package executor provides a disposable, loopback-only example note receiver.
package executor

import (
	"awaitok/pkg/webhook"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	_ "modernc.org/sqlite"
)

// Binding is trusted configuration for one deployment, never derived from a request.
type Binding struct {
	ConnectionID, AccountID string
	Operations              []string
	Auth                    webhook.Credential
	check                   webhook.CredentialCheck
}

type Note struct {
	AccountID string `json:"-"`
	Title     string `json:"title"`
	Content   string `json:"content"`
}

type Executor struct {
	db       *sql.DB
	verifier webhook.Verifier
	bindings map[string]Binding
}

func Open(path string, v webhook.Verifier, bindings ...Binding) (*Executor, error) {
	byID := make(map[string]Binding)
	accounts := make(map[webhook.CredentialCheck]string)
	for _, b := range bindings {
		if b.ConnectionID == "" || b.AccountID == "" || byID[b.ConnectionID].AccountID != "" {
			return nil, errors.New("invalid or duplicate account binding")
		}
		check, err := b.Auth.Pin()
		if err != nil {
			return nil, err
		}
		if b.Auth.Mode != "signature" {
			if account := accounts[check]; account != "" && account != b.AccountID {
				return nil, errors.New("ambiguous account credential")
			}
			accounts[check] = b.AccountID
		}
		b.check = check
		b.Operations = slices.Clone(b.Operations)
		byID[b.ConnectionID] = b
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS notes(
 delivery_key TEXT PRIMARY KEY, digest TEXT NOT NULL, title TEXT NOT NULL, content TEXT NOT NULL)`); err != nil {
		db.Close()
		return nil, err
	}
	// Preserve notes from the unbound example without assigning an account.
	var hasAccount bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM pragma_table_info('notes') WHERE name='account')").Scan(&hasAccount); err != nil {
		db.Close()
		return nil, err
	}
	if !hasAccount {
		if _, err := db.Exec("ALTER TABLE notes ADD COLUMN account TEXT NOT NULL DEFAULT ''"); err != nil {
			db.Close()
			return nil, err
		}
	}
	return &Executor{db, v, byID}, nil
}

func (e *Executor) Close() error { return e.db.Close() }

func (e *Executor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	envelope, key, err := e.verifier.Verify(r)
	if err != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	binding, ok := e.bindings[envelope.ConnectionID]
	if !ok || (envelope.ExternalAccountID != "" && envelope.ExternalAccountID != binding.AccountID) || !slices.Contains(binding.Operations, envelope.Type) || !binding.check.Matches(r.Header) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	var note Note
	if envelope.Type != "note.create" || json.Unmarshal(envelope.Payload, &note) != nil || note.Title == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// One insert commits the note and deduplication record together. Existing
	// records never change, so the digest can safely be read after a conflict.
	result, err := e.db.ExecContext(r.Context(), `INSERT INTO notes(delivery_key,digest,title,content,account)
 VALUES(?,?,?,?,?) ON CONFLICT(delivery_key) DO NOTHING`, key, envelope.ContentDigest, note.Title, note.Content, binding.AccountID)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	n, err := result.RowsAffected()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if n == 1 {
		w.WriteHeader(http.StatusCreated)
		return
	}
	var digest string
	err = e.db.QueryRowContext(r.Context(), "SELECT digest FROM notes WHERE delivery_key=? AND account=?", key, binding.AccountID).Scan(&digest)
	switch {
	case err == sql.ErrNoRows:
		w.WriteHeader(http.StatusConflict)
	case err != nil:
		w.WriteHeader(http.StatusInternalServerError)
	case digest != envelope.ContentDigest:
		w.WriteHeader(http.StatusConflict)
	default:
		w.WriteHeader(http.StatusOK)
	}
}

func (e *Executor) Notes() ([]Note, error) {
	rows, err := e.db.Query("SELECT title,content,account FROM notes ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var notes []Note
	for rows.Next() {
		var note Note
		if err := rows.Scan(&note.Title, &note.Content, &note.AccountID); err != nil {
			return nil, err
		}
		notes = append(notes, note)
	}
	return notes, rows.Err()
}
