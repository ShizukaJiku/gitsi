package desktop

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

// Lock takes a named lock for the user's session (a mutex named Local\<name>) so a second instance can tell one is running. It
// returns ErrRunning when another process holds it. The lock lasts until release is called or the process ends.
func Lock(name string) (release func(), err error) {
	p, err := syscall.UTF16PtrFromString(`Local\` + name)
	if err != nil {
		return nil, err
	}
	h, _, cerr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(p)))
	if h == 0 {
		return nil, fmt.Errorf("could not create the instance lock: %v", cerr)
	}
	if errno, ok := cerr.(syscall.Errno); ok && errno == errorAlreadyExists {
		syscall.CloseHandle(syscall.Handle(h))
		return nil, ErrRunning
	}
	var once sync.Once
	return func() { once.Do(func() { syscall.CloseHandle(syscall.Handle(h)) }) }, nil
}
