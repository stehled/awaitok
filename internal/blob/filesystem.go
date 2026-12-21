package blob

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

type filesystem struct{ root *os.Root }

// NewFilesystem confines object access to a service-owned directory.
func NewFilesystem(dir string) (Store, error) {
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("invalid attachment directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &filesystem{root}, nil
}

func (f *filesystem) Close() error { return f.root.Close() }

// Keys are server-generated. Neither the client filename nor the MIME type
// participates in path resolution.
var safeKey = regexp.MustCompile("^[a-z0-9-]{2,64}$")

func objectName(key string) (string, error) {
	if !safeKey.MatchString(key) {
		return "", fs.ErrInvalid
	}
	return filepath.Join(key[:2], key+".blob"), nil
}

func (f *filesystem) syncDir(name string) error {
	dir, err := f.root.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

type cancellable struct {
	ctx context.Context
	src io.Reader
}

func (c cancellable) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.src.Read(p)
}

func (f *filesystem) Put(ctx context.Context, key string, size int64, src io.Reader) (string, error) {
	name, err := objectName(key)
	if err != nil || size < 1 {
		return "", fs.ErrInvalid
	}
	dir := filepath.Dir(name)
	if err = f.root.Mkdir(dir, 0700); err == nil {
		if err = f.syncDir("."); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	tmp := name + ".part"
	out, err := f.root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.root.Remove(tmp) }()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, hash), io.LimitReader(cancellable{ctx, src}, size+1))
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = out.Sync()
	}
	if err = errors.Join(err, out.Close()); err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	// A hard link publishes a complete file atomically without overwriting
	// another object's bytes. Both names live in the same directory.
	if err = f.root.Link(tmp, name); err != nil {
		return "", err
	}
	if err = f.root.Remove(tmp); err != nil {
		return "", err
	}
	if err = f.syncDir(dir); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func (f *filesystem) Open(ctx context.Context, key string) (io.ReadSeekCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	name, err := objectName(key)
	if err != nil {
		return nil, err
	}
	info, err := f.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fs.ErrInvalid
	}
	return f.root.Open(name)
}

func (f *filesystem) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	name, err := objectName(key)
	if err != nil {
		return err
	}
	changed := false
	for _, path := range []string{name + ".part", name} {
		err := f.root.Remove(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		changed = true
	}
	if changed {
		return f.syncDir(filepath.Dir(name))
	}
	return nil
}
