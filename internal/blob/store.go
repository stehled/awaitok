// Package blob stores immutable attachment content outside the metadata database.
package blob

import (
	"context"
	"io"
)

// Store owns a private namespace. Put publishes exactly size bytes or fails,
// returning the lowercase SHA-256. Open supports HTTP ranges. Delete is
// idempotent and removes any interrupted write for the same key.
type Store interface {
	Put(ctx context.Context, key string, size int64, src io.Reader) (string, error)
	Open(ctx context.Context, key string) (io.ReadSeekCloser, error)
	Delete(ctx context.Context, key string) error
	AvailableBytes() (int64, error)
	Close() error
}
