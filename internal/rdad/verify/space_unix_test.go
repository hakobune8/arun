//go:build darwin || linux

package verify

import (
	"math"
	"testing"
)

func TestAvailableBytes(t *testing.T) {
	for _, tc := range []struct {
		blocks     uint64
		size, want int64
	}{
		{40, 4096, 163840}, {1, 0, 0}, {1, -1, 0},
		{math.MaxUint64, 1, math.MaxInt64}, {math.MaxInt64/2 + 1, 2, math.MaxInt64},
		{math.MaxInt64 / 2, 2, math.MaxInt64 - 1},
	} {
		if got := availableBytes(tc.blocks, tc.size); got != tc.want {
			t.Errorf("availableBytes(%d,%d) = %d; want %d", tc.blocks, tc.size, got, tc.want)
		}
	}
}
