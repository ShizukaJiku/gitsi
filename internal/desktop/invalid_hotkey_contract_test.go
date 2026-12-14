//go:build windows

package desktop

import "testing"

func TestStartReportsInvalidHotkeyWithoutRegisteringIt(t *testing.T) {
	d, err := Start(Options{Hotkey: "not a hotkey"})
	if err != nil {
		t.Fatalf("Start with an invalid optional hotkey should still start the hidden desktop: %v", err)
	}
	defer d.Close()
	if d.HotkeyErr == nil {
		t.Fatal("invalid hotkey error was not reported")
	}
}
