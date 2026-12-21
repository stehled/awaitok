package blob

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFilesystem(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "files")
	s, err := NewFilesystem(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	for _, key := range []string{"", "..", "../escape", "a/b", "/tmp/x"} {
		if _, err = s.Put(ctx, key, 1, strings.NewReader("x")); !errors.Is(err, fs.ErrInvalid) {
			t.Fatal(key, err)
		}
	}
	const key = "abc-123"
	for _, input := range []string{"xx", "xxxx"} {
		if _, err = s.Put(ctx, key, 3, strings.NewReader(input)); err == nil {
			t.Fatal("length mismatch accepted")
		}
		entries, err := os.ReadDir(filepath.Join(dir, "ab"))
		if err != nil || len(entries) != 0 {
			t.Fatal("failed write leaked data", err)
		}
	}
	sha, err := s.Put(ctx, key, 3, strings.NewReader("abc"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Put(ctx, key, 3, strings.NewReader("def")); !errors.Is(err, fs.ErrExist) {
		t.Fatal("overwrite", err)
	}
	if err = Verify(ctx, s, key, 3, sha); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "ab", key+".blob"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe permissions", err)
	}
	reader, err := s.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	if _, err = reader.Seek(1, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(reader)
	if err != nil || string(b) != "bc" {
		t.Fatal("seek", err)
	}
	for range 2 {
		if err = s.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
}
