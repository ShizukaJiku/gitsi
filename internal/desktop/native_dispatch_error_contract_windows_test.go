//go:build windows

package desktop

import (
	"testing"
)

func TestWndProcTaskbarRestartUsesTrayCallback(t *testing.T) {
	currentMu.Lock()
	oldCurrent := current
	currentMu.Unlock()
	oldShell, oldMake, oldApp := shellNotifyIcon, makeTrayIcon, applicationIcon
	t.Cleanup(func() {
		currentMu.Lock()
		current = oldCurrent
		currentMu.Unlock()
		shellNotifyIcon = oldShell
		makeTrayIcon, applicationIcon = oldMake, oldApp
	})
	d := &Desktop{hwnd: 41, taskbarCreated: 0x9001, tooltip: "restarted", opt: Options{Tray: true}}
	currentMu.Lock()
	current = d
	currentMu.Unlock()
	shellNotifyIcon = func(command uintptr, _ *notifyIconData) error {
		if command != nimAdd {
			t.Errorf("shell command = %d, want add", command)
		}
		return nil
	}
	makeTrayIcon = func(IconState) uintptr { return 0 }
	applicationIcon = func() uintptr { return 27 }
	if got := wndProc(d.hwnd, uintptr(d.taskbarCreated), 0, 0); got != 0 || !d.trayAdded {
		t.Fatalf("taskbar restart result/trayAdded = %d/%v", got, d.trayAdded)
	}
}

func TestProductionPopupBuilderCreatesAndCleansMenu(t *testing.T) {
	b, menu := buildPopupMenu(IconConnected, []MenuItem{{Label: "Refresh"}})
	if b == nil {
		t.Fatal("popup builder returned no drawing state")
	}
	defer b.free()
	if menu == 0 {
		t.Fatal("popup builder did not create a menu")
	}
	defer procDestroyMenu.Call(menu)
}

// Smoke: what these answer depends on the user's clipboard; they only must not crash.
func TestWindowsClipboardNativeQueriesDoNotCrash(t *testing.T) {
	clipboardSequenceNumber()
	readTextCalls.hasDirectText()
	if openClipboardNative(0) {
		procCloseClipboard.Call()
	}
}
