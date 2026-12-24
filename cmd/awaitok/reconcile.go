package main

import (
	"awaitok/internal/blob"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
)

var errFileFindings = errors.New("attachment discrepancies found")

type fileReport struct {
	Checked    int      `json:"checked"`
	Queued     int      `json:"pending_deletes"`
	Orphans    []string `json:"orphaned"`
	Incomplete []string `json:"incomplete"`
	Missing    []string `json:"missing"`
	WrongSize  []string `json:"wrong_size"`
}

// Do not open the normal proposal store here. Startup migrates, recovers
// partial uploads and drains pending deletes before accepting traffic.
func reconcileFiles(dir string, out io.Writer) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	uri := url.URL{Scheme: "file", Path: filepath.Join(dir, "awaitok.db"), RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT id,CASE WHEN sha='' THEN 0 ELSE size END FROM uploads
 UNION ALL SELECT id,-1 FROM pending_file_deletes`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	report := fileReport{Orphans: []string{}, Incomplete: []string{}, Missing: []string{}, WrongSize: []string{}}
	// Positive sizes are complete, zero is reserved, -1 is awaiting deletion.
	inventory := make(map[string]int64)
	for rows.Next() {
		var id string
		var size int64
		if err := rows.Scan(&id, &size); err != nil {
			return err
		}
		inventory[id] = size
		if size < 0 {
			report.Queued++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	err = blob.WalkFilesystem(filepath.Join(dir, "files"), func(id string, partial bool, size int64) error {
		report.Checked++
		expected, ok := inventory[id]
		switch {
		case !ok:
			if partial {
				id += ".part"
			}
			report.Orphans = append(report.Orphans, id)
		case expected < 0:
		case partial:
			report.Incomplete = append(report.Incomplete, id+".part")
		case expected == 0:
			report.Incomplete = append(report.Incomplete, id)
		default:
			if expected != size {
				report.WrongSize = append(report.WrongSize, id)
			}
			inventory[id] = 0
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err != nil {
		if _, statErr := os.Lstat(filepath.Join(dir, "files")); !errors.Is(statErr, os.ErrNotExist) {
			return err
		}
	}
	for id, size := range inventory {
		if size > 0 {
			report.Missing = append(report.Missing, id)
		}
	}
	slices.Sort(report.Missing)
	if err = json.NewEncoder(out).Encode(report); err != nil {
		return err
	}
	if len(report.Orphans)+len(report.Missing)+len(report.Incomplete)+len(report.WrongSize) > 0 {
		return errFileFindings
	}
	return nil
}
