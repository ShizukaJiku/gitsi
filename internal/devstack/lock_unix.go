//go:build !windows

package devstack

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func lock(work string) (func(), error) {
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(work, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("another process holds the devstack workspace: %w", err)
	}
	return func() { f.Close() }, nil
}
