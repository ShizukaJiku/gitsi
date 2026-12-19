//go:build windows

package desktop

import (
	"testing"
	"unsafe"
)

func TestClipboardGlobalMemoryNativeProxiesRoundTrip(t *testing.T) {
	h, err := writeTextCalls.alloc(16)
	if h == 0 {
		t.Fatalf("GlobalAlloc: %v", err)
	}
	defer writeTextCalls.free(h)

	size := readTextCalls.size(h)
	if size < 8 || size%2 != 0 {
		t.Fatalf("GlobalSize = %d, want at least 8 even bytes", size)
	}
	writePtr := writeTextCalls.lock(h)
	if writePtr == 0 {
		t.Fatal("GlobalLock for write returned nil")
	}
	writeLocked := true
	defer func() {
		if writeLocked {
			writeTextCalls.unlock(h)
		}
	}()
	value := make([]uint16, size/2)
	copy(value, []uint16{'o', 'k', 0})
	writeTextCalls.copy(writePtr, value)
	writeTextCalls.unlock(h)
	writeLocked = false

	readPtr := readTextCalls.lock(h)
	if readPtr == 0 {
		t.Fatal("GlobalLock for read returned nil")
	}
	readLocked := true
	defer func() {
		if readLocked {
			readTextCalls.unlock(h)
		}
	}()
	got := make([]uint16, size/2)
	readTextCalls.copy(got, readPtr, size)
	readTextCalls.unlock(h)
	readLocked = false
	if got[0] != 'o' || got[1] != 'k' || got[2] != 0 {
		t.Fatalf("global memory round trip = %v", got[:3])
	}
}

func TestOpenClipboardNativeCanBeProbedWithoutChangingClipboard(t *testing.T) {
	if openClipboardNative(0) {
		writeTextCalls.close()
	}
	if readTextCalls.open() {
		_ = readTextCalls.get(cfUnicodeText)
		readTextCalls.close()
	}
	if openDWORDClipboard() {
		closeDWORDClipboard()
	}
	if h := getDWORDClipboardData(0); h != 0 {
		t.Fatalf("data for no format: %d", h)
	}
	if p := lockDWORDClipboardMemory(0); p != 0 {
		t.Fatalf("locked no handle: %d", p)
	}
	unlockDWORDClipboardMemory(0)
	value := uint32(0x12345678)
	if got := readDWORDClipboardValue(uintptr(unsafe.Pointer(&value))); got != value {
		t.Fatalf("DWORD proxy value = %#x, want %#x", got, value)
	}
	if h, _ := writeTextCalls.set(0, 0); h != 0 {
		t.Fatalf("SetClipboardData accepted an invalid format/handle: %d", h)
	}
}
