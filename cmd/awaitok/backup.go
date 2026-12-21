package main

import (
	"awaitok/internal/blob"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"modernc.org/sqlite"
)

func backup(output string) error {
	path, err := filepath.Abs(filepath.Join(os.Getenv("AWAITOK_DATA_DIR"), "awaitok.db"))
	if err != nil {
		return err
	}
	src := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", src.String())
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(context.Background())
	if err != nil {
		return err
	}
	defer conn.Close()

	dir, err := filepath.Abs(filepath.Dir(output))
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".awaitok-backup-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := file.Close(); err != nil {
		return err
	}
	dst := url.URL{Scheme: "file", Path: file.Name(), RawQuery: "mode=rw"}
	err = conn.Raw(func(driver any) error {
		b, err := driver.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		}).NewBackup(dst.String())
		if err != nil {
			return err
		}
		_, err = b.Step(-1)
		return errors.Join(err, b.Finish())
	})
	if err != nil {
		return err
	}
	// The destination database is the completion marker. Publish it only
	// once every object referenced by its snapshot has been copied and verified.
	sidecar := output + ".files"
	if _, err := os.Lstat(sidecar); !errors.Is(err, os.ErrNotExist) {
		return errors.New("backup attachment directory exists or is inaccessible")
	}
	created := false
	complete := false
	defer func() {
		if created && !complete {
			_ = os.RemoveAll(sidecar)
		}
	}()
	if err := backupFiles(file.Name(), filepath.Join(filepath.Dir(path), "files"), sidecar, &created); err != nil {
		return err
	}
	if err := os.Link(file.Name(), output); err != nil {
		return err
	}
	complete = true
	return nil
}

// Read the inventory from the frozen database, never from a live directory
// listing. A concurrent purge may cause a safe failure. Retry with a new snapshot.
func backupFiles(snapshot, srcDir, dstDir string, created *bool) error {
	uri := url.URL{Scheme: "file", Path: snapshot, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	var version int
	if err = db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version < 8 {
		return nil
	}
	rows, err := db.Query("SELECT id,size,sha FROM uploads WHERE sha!=''")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var src, dst blob.Store
	ctx := context.Background()
	for rows.Next() {
		var id, sha string
		var size int64
		if err := rows.Scan(&id, &size, &sha); err != nil {
			return err
		}
		if src == nil {
			if err := os.Mkdir(dstDir, 0700); err != nil {
				return err
			}
			*created = true
			src, err = blob.NewFilesystem(srcDir)
			if err != nil {
				return err
			}
			defer func() { _ = src.Close() }()
			dst, err = blob.NewFilesystem(dstDir)
			if err != nil {
				return err
			}
			defer func() { _ = dst.Close() }()
		}
		in, err := src.Open(ctx, id)
		if err != nil {
			return err
		}
		copied, copyErr := dst.Put(ctx, id, size, in)
		if err := errors.Join(copyErr, in.Close()); err != nil {
			return err
		}
		if copied != sha {
			return fmt.Errorf("backup checksum mismatch for attachment %s", id)
		}
	}
	return rows.Err()
}
