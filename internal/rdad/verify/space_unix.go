//go:build linux || darwin

package verify

import (
	"math"
	"syscall"
)

func freeSpace(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	count, block := uint64(stat.Bavail), uint64(stat.Bsize)
	if block == 0 {
		return 0, nil
	}
	if count > math.MaxInt64/block {
		return math.MaxInt64, nil
	}
	return int64(count * block), nil
}
