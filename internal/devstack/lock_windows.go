package devstack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func lockOS(work string) (func(), error) {
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	path, err := syscall.UTF16PtrFromString(filepath.Join(work, ".lock"))
	if err != nil {
		return nil, err
	}
	// A file handle with no sharing serializes SSH and interactive sessions.
	handle, err := syscall.CreateFile(path, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, syscall.Errno(32)) { // ERROR_SHARING_VIOLATION
		return nil, errBusy
	}
	if err != nil {
		return nil, fmt.Errorf("lock devstack workspace: %w", err)
	}
	return func() { _ = syscall.CloseHandle(handle) }, nil
}
