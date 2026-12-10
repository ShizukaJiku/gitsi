//go:build !windows

package devstack

import (
	"os"
	"path/filepath"
	"syscall"
)

func lockOS(work string) (func(), error) {
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(work, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errBusy
	}
	return func() { f.Close() }, nil
}
