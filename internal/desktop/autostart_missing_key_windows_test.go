//go:build windows

package desktop

import (
	"fmt"
	"os"
	"syscall"
	"testing"
	"unsafe"
)

func TestAutostartDeleteMissingKeyIsIdempotent(t *testing.T) {
	a := Autostart{Key: fmt.Sprintf("Software\\gitsi-test-%d\\%s", os.Getpid(), t.Name())}
	if err := a.deleteKey(); err != nil {
		t.Fatalf("deleteKey() for a missing key = %v", err)
	}
}

func TestAutostartDeleteNonEmptyKeyReturnsRegistryError(t *testing.T) {
	key := fmt.Sprintf("Software\\gitsi-test-%d\\%s", os.Getpid(), t.Name())
	a := Autostart{Key: key}
	child, err := syscall.UTF16PtrFromString(key + `\child`)
	if err != nil {
		t.Fatal(err)
	}
	var handle syscall.Handle
	if r, _, _ := procRegCreateKeyExW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(child)), 0, 0, 0,
		keyQueryValue|keySetValue, 0, uintptr(unsafe.Pointer(&handle)), 0); r != 0 {
		t.Fatalf("create child registry key: %v", syscall.Errno(r))
	}
	if err := syscall.RegCloseKey(handle); err != nil {
		t.Fatal(err)
	}
	defer func() {
		child, _ := syscall.UTF16PtrFromString(key + `\child`)
		procRegDeleteKeyW.Call(hkeyCurrentUser, uintptr(unsafe.Pointer(child)))
		a.deleteKey()
	}()
	if err := a.deleteKey(); err == nil {
		t.Fatal("deleteKey() removed a nonempty key without an error")
	}
}
