package fsx

import (
	"errors"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const (
	lockfileFailImmediately               = 0x1
	lockfileExclusiveLock                 = 0x2
	errorSharingViolation   syscall.Errno = 32
	errorLockViolation      syscall.Errno = 33
)

// tryLock locks the file's first byte on a handle that shares everything and only reads: another program that opens the file
// (an antivirus, the search indexer) does not count as a holder; only another lock does.
func tryLock(path string) (release func(), busy bool, err error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, false, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, errorSharingViolation) {
		return nil, true, nil // a program that opened it without sharing: wait like for a holder
	}
	if err != nil {
		return nil, false, err
	}
	var ol syscall.Overlapped
	r, _, e := procLockFileEx.Call(uintptr(h), lockfileExclusiveLock|lockfileFailImmediately, 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	if r == 0 {
		syscall.CloseHandle(h)
		if errors.Is(e, errorLockViolation) {
			return nil, true, nil
		}
		return nil, false, e
	}
	return func() {
		var ol syscall.Overlapped
		procUnlockFileEx.Call(uintptr(h), 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
		syscall.CloseHandle(h)
	}, false, nil
}
