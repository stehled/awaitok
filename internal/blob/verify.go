package blob

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
)

// Verify checks a restored or previously published object against metadata.
func Verify(ctx context.Context, store Store, id string, size int64, sha string) error {
	src, err := store.Open(ctx, id)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(cancellable{ctx, src}, size+1))
	if err = errors.Join(err, src.Close()); err != nil {
		return err
	}
	if n != size || fmt.Sprintf("%x", h.Sum(nil)) != sha {
		return errors.New("invalid attachment size or digest")
	}
	return nil
}
