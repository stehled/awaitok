//go:build !linux && !darwin

package blob

import "errors"

func (*filesystem) AvailableBytes() (int64, error) { return 0, errors.ErrUnsupported }
