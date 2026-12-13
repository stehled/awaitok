package main

import (
	"context"
	"database/sql"
	"errors"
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
	// Publish only the completed snapshot, atomically refusing existing paths.
	return os.Link(file.Name(), output)
}
