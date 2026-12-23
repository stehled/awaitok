package blob

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// WalkFilesystem reads only regular objects in the canonical layout. Never
// create storage during inspection or follow links into another directory.
func WalkFilesystem(dir string, visit func(id string, partial bool, size int64) error) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fs.ErrInvalid
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != "." && (len(path) != 2 || !safeKey.MatchString(path)) {
				return fs.SkipDir
			}
			return nil
		}
		name, part := strings.CutSuffix(path, ".part")
		id := strings.TrimSuffix(filepath.Base(name), ".blob")
		expected, err := objectName(id)
		if err != nil || filepath.ToSlash(expected) != name || !entry.Type().IsRegular() {
			return nil
		}
		stat, err := entry.Info()
		if err != nil {
			return err
		}
		return visit(id, part, stat.Size())
	})
}
