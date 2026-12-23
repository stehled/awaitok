//go:build linux || darwin

package blob

import (
	"errors"
	"syscall"
)

func (f *filesystem) AvailableBytes() (int64, error) {
	dir, err := f.root.Open(".")
	if err != nil {
		return 0, err
	}
	var stat syscall.Statfs_t
	if err = errors.Join(syscall.Fstatfs(int(dir.Fd()), &stat), dir.Close()); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}
