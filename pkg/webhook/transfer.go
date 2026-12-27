package webhook

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
)

// UploadFile uploads a trusted local file for an output path and returns the
// UUID for ReportOutput. Reviewers see the file under its base name.
func (c ExecutorClient) UploadFile(ctx context.Context, e Envelope, path, source, contentType string) (string, error) {
	f, err := os.Open(source)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("upload source is not a regular file")
	}
	return c.UploadOutput(ctx, e, OutputUpload{Path: path, Filename: filepath.Base(source), ContentType: contentType, Size: info.Size()}, f)
}

// UploadBytes uploads generated content already held in memory.
func (c ExecutorClient) UploadBytes(ctx context.Context, e Envelope, path, filename, contentType string, data []byte) (string, error) {
	return c.UploadOutput(ctx, e, OutputUpload{Path: path, Filename: filename, ContentType: contentType, Size: int64(len(data))}, bytes.NewReader(data))
}

// DownloadBytes returns a verified input file of at most limit bytes.
func (c ExecutorClient) DownloadBytes(ctx context.Context, e Envelope, id string, limit int64) ([]byte, error) {
	for _, f := range e.Files {
		if f.ID != id {
			continue
		}
		if f.Size > limit {
			return nil, errors.New("input file exceeds the download limit")
		}
		var b bytes.Buffer
		if err := c.Download(ctx, e, id, &b); err != nil {
			return nil, err
		}
		return b.Bytes(), nil
	}
	return nil, invalid
}

// DownloadFile replaces a trusted local path only after the whole file has been
// verified. An error leaves any existing file untouched.
func (c ExecutorClient) DownloadFile(ctx context.Context, e Envelope, id, target string) error {
	f, err := os.CreateTemp(filepath.Dir(target), ".awaitok-*")
	if err != nil {
		return err
	}
	err = c.Download(ctx, e, id, f)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), target)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}
