package proposal

import (
	"awaitok/internal/activity"
	"awaitok/internal/blob"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"time"
)

// A pending row is the write intent. A crash before committing SHA-256
// leaves the reservation reusable. Deleted rows have a durable tombstone.
func (s *Store) recoverFiles() error {
	ctx := context.Background()
	rows, err := s.db.Query("SELECT id,size,sha FROM uploads")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, sha string
		var size int64
		if err := rows.Scan(&id, &size, &sha); err != nil {
			return err
		}
		if sha == "" {
			if err := s.blobs.Delete(ctx, id); err != nil {
				return err
			}
			continue
		}
		if err := blob.Verify(ctx, s.blobs, id, size, sha); err != nil {
			return fmt.Errorf("attachment %s missing or corrupt: %w", id, err)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	s.drainDeletes(ctx)
	return nil
}

// Recheck the committed state independently of the cancelled HTTP request.
// Never remove a published file on an ambiguous database error.
func (s *Store) discardPending(id string) {
	var published bool
	if err := s.db.QueryRow("SELECT EXISTS(SELECT 1 FROM uploads WHERE id=? AND sha!='')", id).Scan(&published); err == nil && !published {
		if err := s.blobs.Delete(context.Background(), id); err != nil {
			activity.Log(slog.LevelError, "files", "cleanup_failed")
		}
	}
}

// Object deletion happens only after the transaction removing its metadata
// commits. Failed deletes remain queued for the next sweep or restart.
func (s *Store) drainDeletes(ctx context.Context) {
	if !s.deleting.TryLock() {
		return
	}
	defer s.deleting.Unlock()
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM pending_file_deletes WHERE retry_at<=? ORDER BY retry_at,rowid LIMIT 128", time.Now().UnixMilli())
	if err != nil {
		if ctx.Err() == nil {
			activity.Log(slog.LevelError, "files", "cleanup_failed")
		}
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	if errors.Join(err, rows.Close(), rows.Err()) != nil {
		activity.Log(slog.LevelError, "files", "cleanup_failed")
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		_, busy := s.writing.LoadOrStore(id, true)
		if !busy {
			err = s.blobs.Delete(ctx, id)
			s.writing.Delete(id)
		}
		switch {
		case busy:
			_, err = s.db.ExecContext(ctx, "UPDATE pending_file_deletes SET retry_at=? WHERE id=?", time.Now().Add(time.Second).UnixMilli(), id)
		case err == nil:
			_, err = s.db.ExecContext(ctx, "DELETE FROM pending_file_deletes WHERE id=?", id)
		case ctx.Err() == nil:
			s.storage.deleteFailures.Add(1)
			// Back off from one second to five minutes, including across restart.
			_, scheduleErr := s.db.ExecContext(ctx, `UPDATE pending_file_deletes
 SET retry_at=?+1000*min(300,1 << min(attempts,9)), attempts=attempts+1 WHERE id=?`, time.Now().UnixMilli(), id)
			err = errors.Join(err, scheduleErr)
		}
		if err != nil && ctx.Err() == nil {
			activity.Log(slog.LevelError, "files", "cleanup_failed")
		}
	}
}

// Only pre-release schemas 6 and 7 stored content in SQLite. Stream existing
// uploads out before dropping the table. An interrupted upgrade is retryable.
func exportLegacyFiles(tx *sql.Tx, objects blob.Store) error {
	ctx := context.Background()
	rows, err := tx.Query("SELECT id,size,sha FROM uploads WHERE sha!=''")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, sha string
		var size int64
		if err := rows.Scan(&id, &size, &sha); err != nil {
			return err
		}
		if err := blob.Verify(ctx, objects, id, size, sha); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		// An interrupted export may have left an unpublished staging file.
		if err := objects.Delete(ctx, id); err != nil {
			return err
		}
		parts, err := tx.Query("SELECT data FROM file_blocks WHERE file_id=? ORDER BY part", id)
		if err != nil {
			return err
		}
		got, writeErr := objects.Put(ctx, id, size, &legacyReader{rows: parts})
		if err := errors.Join(writeErr, parts.Close(), parts.Err()); err != nil {
			return err
		}
		if got != sha {
			_ = objects.Delete(ctx, id)
			return errors.New("attachment checksum mismatch during export")
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	_, err = tx.Exec("DROP TABLE file_blocks")
	return err
}

type legacyReader struct {
	rows *sql.Rows
	data []byte
}

func (r *legacyReader) Read(p []byte) (int, error) {
	for len(r.data) == 0 {
		if !r.rows.Next() {
			if err := r.rows.Err(); err != nil {
				return 0, err
			}
			return 0, io.EOF
		}
		if err := r.rows.Scan(&r.data); err != nil {
			return 0, err
		}
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}
