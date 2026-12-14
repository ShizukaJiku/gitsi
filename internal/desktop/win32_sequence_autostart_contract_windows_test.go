package desktop

import (
	"testing"
)

func TestSeqUsesClipboardSequenceProvider(t *testing.T) {
	old := clipboardSequenceNumber
	clipboardSequenceNumber = func() uint32 { return 0x12345678 }
	t.Cleanup(func() { clipboardSequenceNumber = old })
	if got := Seq(); got != 0x12345678 {
		t.Fatalf("Seq() = %#x", got)
	}
}

func TestOpenClipboardUsesNativeProvider(t *testing.T) {
	old := openClipboardNative
	var got uintptr
	openClipboardNative = func(hwnd uintptr) bool { got = hwnd; return true }
	t.Cleanup(func() { openClipboardNative = old })
	if !openClipboard(37) || got != 37 {
		t.Fatalf("openClipboard result/handle = %v/%d", got == 37, got)
	}
}

func TestAutostartRejectsInvalidUTF16Inputs(t *testing.T) {
	if err := (Autostart{Key: "bad\x00key", Name: "entry"}).Set("command"); err == nil {
		t.Fatal("Set accepted a registry key containing NUL")
	}
	if err := (Autostart{Key: "Software\\gitsi", Name: "entry"}).Set("bad\x00command"); err == nil {
		t.Fatal("Set accepted a command containing NUL")
	}
	if _, _, err := (Autostart{Key: "bad\x00key", Name: "entry"}).Get(); err == nil {
		t.Fatal("Get accepted a registry key containing NUL")
	}
}
