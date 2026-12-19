//go:build windows

package provision

import (
	"syscall"
	"testing"
	"unsafe"
)

// IsAdmin agrees with the elevation of the process token, read another way.
func TestIsAdminReportsCurrentProcessToken(t *testing.T) {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	const tokenElevation = 20
	var elevated, n uint32
	if err := syscall.GetTokenInformation(token, tokenElevation, (*byte)(unsafe.Pointer(&elevated)), 4, &n); err != nil {
		t.Fatal(err)
	}
	if got := IsAdmin(); got != (elevated != 0) {
		t.Fatalf("IsAdmin = %v, token elevated = %v", got, elevated != 0)
	}
}
