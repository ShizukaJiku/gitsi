package desktop

import (
	"fmt"
	"testing"
	"time"
)

func TestRegisterClipboardFormatAndAvailableUseWindowsFormatIDs(t *testing.T) {
	name := fmt.Sprintf("Gitsi.Coverage.%d", time.Now().UnixNano())
	if got := registerClipboardFormat(name); got == 0 {
		t.Fatal("RegisterClipboardFormatW returned zero for a valid name")
	}
	if got := available(name); got != 0 { // a format registered just now is on no clipboard
		t.Fatalf("available = %d", got)
	}
}

func TestDwordFormatHandlesWin32Stages(t *testing.T) {
	oldOpen, oldClose := openDWORDClipboard, closeDWORDClipboard
	oldGet, oldLock, oldUnlock := getDWORDClipboardData, lockDWORDClipboardMemory, unlockDWORDClipboardMemory
	oldRead := readDWORDClipboardValue
	t.Cleanup(func() {
		openDWORDClipboard, closeDWORDClipboard = oldOpen, oldClose
		getDWORDClipboardData, lockDWORDClipboardMemory, unlockDWORDClipboardMemory = oldGet, oldLock, oldUnlock
		readDWORDClipboardValue = oldRead
	})

	t.Run("open fails", func(t *testing.T) {
		closed, gotData := false, false
		openDWORDClipboard = func() bool { return false }
		closeDWORDClipboard = func() { closed = true }
		getDWORDClipboardData = func(uintptr) uintptr { gotData = true; return 4 }
		if value, ok := dwordFormat(12); value != 0 || ok || closed || gotData {
			t.Fatalf("open failure = %d, %v; closed=%v get=%v", value, ok, closed, gotData)
		}
	})

	t.Run("data absent", func(t *testing.T) {
		closed := false
		openDWORDClipboard = func() bool { return true }
		closeDWORDClipboard = func() { closed = true }
		getDWORDClipboardData = func(uintptr) uintptr { return 0 }
		if value, ok := dwordFormat(12); value != 0 || ok || !closed {
			t.Fatalf("missing data = %d, %v; closed=%v", value, ok, closed)
		}
	})

	t.Run("lock fails", func(t *testing.T) {
		closed, unlocked := false, false
		openDWORDClipboard = func() bool { return true }
		closeDWORDClipboard = func() { closed = true }
		getDWORDClipboardData = func(uintptr) uintptr { return 4 }
		lockDWORDClipboardMemory = func(uintptr) uintptr { return 0 }
		unlockDWORDClipboardMemory = func(uintptr) { unlocked = true }
		if value, ok := dwordFormat(12); value != 0 || ok || !closed || unlocked {
			t.Fatalf("lock failure = %d, %v; closed=%v unlocked=%v", value, ok, closed, unlocked)
		}
	})

	t.Run("read succeeds", func(t *testing.T) {
		var closed, unlocked, read bool
		openDWORDClipboard = func() bool { return true }
		closeDWORDClipboard = func() { closed = true }
		getDWORDClipboardData = func(format uintptr) uintptr {
			if format != 12 {
				t.Errorf("requested format = %d", format)
			}
			return 4
		}
		lockDWORDClipboardMemory = func(handle uintptr) uintptr {
			if handle != 4 {
				t.Errorf("locked handle = %d", handle)
			}
			return 8
		}
		unlockDWORDClipboardMemory = func(handle uintptr) { unlocked = handle == 4 }
		readDWORDClipboardValue = func(p uintptr) uint32 { read = p == 8; return 0x12345678 }
		value, ok := dwordFormat(12)
		if value != 0x12345678 || !ok || !closed || !unlocked || !read {
			t.Fatalf("read = %#x, %v; closed=%v unlocked=%v read=%v", value, ok, closed, unlocked, read)
		}
	})
}

func TestPrivateUsesClipboardFormatAndDWORDReaders(t *testing.T) {
	oldFormat, oldDWORD := privateFormatAvailable, privateDWORDFormat
	t.Cleanup(func() { privateFormatAvailable, privateDWORDFormat = oldFormat, oldDWORD })
	privateFormatAvailable = func(name string) uintptr {
		if name == "CanIncludeInClipboardHistory" {
			return 17
		}
		return 0
	}
	privateDWORDFormat = func(format uintptr) (uint32, bool) { return 0, format == 17 }
	if !Private() {
		t.Fatal("Private did not recognize a zero DWORD privacy marker")
	}
}
