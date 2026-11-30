//go:build linux || darwin

package verify

import (
	"math"
	"syscall"
)

// AvailableBytes reports filesystem capacity available to the verifier, capped at MaxInt64 bytes.
func AvailableBytes(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return availableBytes(stat.Bavail, int64(stat.Bsize)), nil
}

func availableBytes(blocks uint64, blockSize int64) int64 {
	if blockSize <= 0 {
		return 0
	}
	if blocks > math.MaxInt64 {
		return math.MaxInt64
	}
	count := int64(blocks)
	if count > math.MaxInt64/blockSize {
		return math.MaxInt64
	}
	return count * blockSize
}
