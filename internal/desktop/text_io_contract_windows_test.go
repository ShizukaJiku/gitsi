package desktop

import (
	"errors"
	"strings"
	"testing"
)

func TestWriteTextUsesClipboardOperations(t *testing.T) {
	old := writeTextCalls
	t.Cleanup(func() { writeTextCalls = old })
	errWin := errors.New("native failure")
	var opened, closed, emptied, copied, unlocked, freed bool
	var payload []uint16
	writeTextCalls = writeTextOperations{
		open:  func(hwnd uintptr) bool { opened = hwnd == 9; return opened },
		close: func() { closed = true },
		empty: func() { emptied = true },
		alloc: func(size uintptr) (uintptr, error) {
			if size != 8 {
				t.Errorf("allocation size = %d, want 8", size)
			}
			return 10, nil
		},
		lock: func(h uintptr) uintptr { return 11 },
		free: func(uintptr) { freed = true },
		copy: func(dst uintptr, src []uint16) {
			copied = dst == 11
			payload = append([]uint16(nil), src...)
		},
		unlock: func(uintptr) { unlocked = true },
		set: func(format, h uintptr) (uintptr, error) {
			if format != cfUnicodeText || h != 10 {
				t.Errorf("SetClipboardData args = %d/%d", format, h)
			}
			return 1, nil
		},
	}
	if err := writeText(9, "abc"); err != nil {
		t.Fatal(err)
	}
	if !opened || !closed || !emptied || !copied || !unlocked || freed || len(payload) != 4 || payload[3] != 0 {
		t.Fatalf("write state open/close/empty/copy/unlock/free=%v/%v/%v/%v/%v/%v payload=%v", opened, closed, emptied, copied, unlocked, freed, payload)
	}

	if err := writeText(9, "bad\x00text"); err == nil {
		t.Fatal("embedded NUL was accepted")
	}

	writeTextCalls.open = func(uintptr) bool { return false }
	if err := writeText(9, "abc"); err == nil {
		t.Fatal("clipboard-open failure was ignored")
	}
	writeTextCalls.open = func(uintptr) bool { return true }
	writeTextCalls.alloc = func(uintptr) (uintptr, error) { return 0, errWin }
	if err := writeText(9, "abc"); err == nil || !strings.Contains(err.Error(), errWin.Error()) {
		t.Fatalf("allocation error = %v", err)
	}
	freed = false
	writeTextCalls.alloc = func(uintptr) (uintptr, error) { return 10, nil }
	writeTextCalls.lock = func(uintptr) uintptr { return 0 }
	if err := writeText(9, "abc"); err == nil || !freed {
		t.Fatalf("lock failure = %v; freed=%v", err, freed)
	}
	freed = false
	writeTextCalls.lock = func(uintptr) uintptr { return 11 }
	writeTextCalls.set = func(uintptr, uintptr) (uintptr, error) { return 0, errWin }
	if err := writeText(9, "abc"); err == nil || !strings.Contains(err.Error(), errWin.Error()) || !freed {
		t.Fatalf("SetClipboardData failure = %v; freed=%v", err, freed)
	}
}

func TestReadTextUsesClipboardOperations(t *testing.T) {
	old := readTextCalls
	t.Cleanup(func() { readTextCalls = old })
	var opened, closed, unlocked bool
	var copied []uint16
	readTextCalls = readTextOperations{
		hasDirectText: func() bool { return true },
		open:          func() bool { opened = true; return true },
		close:         func() { closed = true },
		get: func(format uintptr) uintptr {
			if format != cfUnicodeText {
				t.Errorf("clipboard format = %d", format)
			}
			return 12
		},
		size:   func(uintptr) uintptr { return 8 },
		lock:   func(uintptr) uintptr { return 13 },
		unlock: func(uintptr) { unlocked = true },
		copy: func(dst []uint16, src, size uintptr) {
			if src != 13 || size != 8 || len(dst) != 4 {
				t.Errorf("copy args src=%d size=%d len=%d", src, size, len(dst))
			}
			copy(dst, []uint16{'h', 'i', 0, 0})
			copied = append([]uint16(nil), dst...)
		},
	}
	text, ok, err := ReadText()
	if err != nil || !ok || text != "hi" || !opened || !closed || !unlocked || len(copied) != 4 {
		t.Fatalf("read text = %q, %v, %v; opened/closed/unlocked=%v/%v/%v copied=%v", text, ok, err, opened, closed, unlocked, copied)
	}

	readTextCalls.hasDirectText = func() bool { return false }
	if text, ok, err := ReadText(); text != "" || ok || err != nil {
		t.Fatalf("non-text clipboard = %q, %v, %v", text, ok, err)
	}
	readTextCalls.hasDirectText = func() bool { return true }
	readTextCalls.open = func() bool { return false }
	if _, ok, err := ReadText(); ok || err != nil {
		t.Fatalf("open failure = %v, %v", ok, err)
	}
	readTextCalls.open = func() bool { return true }
	readTextCalls.get = func(uintptr) uintptr { return 0 }
	if _, ok, err := ReadText(); ok || err != nil {
		t.Fatalf("missing handle = %v, %v", ok, err)
	}
	readTextCalls.get = func(uintptr) uintptr { return 12 }
	readTextCalls.size = func(uintptr) uintptr { return 1 }
	if _, ok, err := ReadText(); ok || err != nil {
		t.Fatalf("short clipboard data = %v, %v", ok, err)
	}
	readTextCalls.size = func(uintptr) uintptr { return 2 }
	readTextCalls.lock = func(uintptr) uintptr { return 0 }
	if _, ok, err := ReadText(); ok || err != nil {
		t.Fatalf("lock failure = %v, %v", ok, err)
	}
}
