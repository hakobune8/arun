//go:build darwin || linux

package publish

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

func privateID(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0077 != 0 || st.Uid != uint32(os.Geteuid()) {
		return "", errors.New("publication directory must be private and owned by the broker")
	}
	return fmt.Sprintf("%d:%d", st.Dev, st.Ino), nil
}
