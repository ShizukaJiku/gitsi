package fsx

import (
	"errors"
	"os"
	"path/filepath"
	"time"
)

// ErrLocked means another process held the lock for the whole wait.
var ErrLocked = errors.New("locked by another process")

// Lock takes an exclusive lock between processes on the file path (created if missing, and kept: it holds no data), waiting up to
// wait for another holder to release it. The lock dies with the handle, so a process that crashes never leaves it taken.
func Lock(path string, wait time.Duration) (release func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		release, busy, err := tryLock(path)
		if err != nil || !busy {
			return release, err
		}
		if time.Now().After(deadline) {
			return nil, ErrLocked
		}
		time.Sleep(20 * time.Millisecond)
	}
}
