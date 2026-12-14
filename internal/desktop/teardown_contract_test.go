//go:build windows

package desktop

import "testing"

func TestTeardownReleasesOnlyRecordedDesktopResources(t *testing.T) {
	icon := makeIcon(IconConnected)
	if icon == 0 {
		t.Fatal("could not create test icon")
	}
	d := &Desktop{
		hwnd:      0, // no window was created or registered by this test
		opt:       Options{Hotkey: "ctrl+shift+alt+f23", Clipboard: true},
		trayAdded: true,
		icon:      icon,
	}
	d.teardown()
	if d.trayAdded || d.icon != 0 {
		t.Fatalf("resources remain after teardown: tray=%v icon=%v", d.trayAdded, d.icon)
	}
}
