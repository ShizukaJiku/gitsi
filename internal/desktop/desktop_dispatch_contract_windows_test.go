package desktop

import (
	"errors"
	"syscall"
	"testing"
	"unsafe"
)

func TestDispatchWindowMessageCallbacks(t *testing.T) {
	oldBuild, oldTrack, oldDestroy := buildPopupMenu, trackPopupMenu, destroyPopupMenu
	t.Cleanup(func() { buildPopupMenu, trackPopupMenu, destroyPopupMenu = oldBuild, oldTrack, oldDestroy })
	buildPopupMenu = func(IconState, []MenuItem) (*menuBuild, uintptr) { return &menuBuild{}, 7 }
	trackPopupMenu = func(uintptr, uintptr, []func()) uintptr { return 0 }
	destroyPopupMenu = func(uintptr) {}

	hotkeys, clipboards, defaults, destroys, quits, adds := 0, 0, 0, 0, 0, 0
	d := &Desktop{hwnd: 4, opt: Options{
		OnHotkey: func() { hotkeys++ }, OnClipboard: func() { clipboards++ }, Tray: true,
	}}
	def := func() uintptr { defaults++; return 91 }
	destroy := func() { destroys++ }
	quit := func() { quits++ }
	add := func() error { adds++; return errors.New("shell unavailable") }
	call := func(message, w, l uintptr) uintptr {
		return dispatchWindowMessage(d, message, w, l, def, destroy, quit, add)
	}

	if got := call(wmHotkey, hotkeyID, 0); got != 0 {
		t.Fatalf("hotkey result = %d", got)
	}
	call(wmHotkey, hotkeyID+1, 0)
	call(wmClipboardUpdate, 0, 0)
	call(wmTray, 0, wmLButtonUp)
	call(wmTray, 0, wmRButtonUp)
	call(wmTray, 0, 0x7777)
	call(wmUpdate, 0, 0)
	if got := call(0x7777, 0, 0); got != 91 {
		t.Fatalf("default result = %d", got)
	}
	d.taskbarCreated = 0x9001
	if got := call(0x9001, 0, 0); got != 0 {
		t.Fatalf("taskbar result = %d", got)
	}
	call(wmClose, 0, 0)
	call(wmDestroy, 0, 0)

	if hotkeys != 1 || clipboards != 1 || defaults != 1 || destroys != 1 || quits != 1 || adds != 1 {
		t.Fatalf("callbacks hotkey=%d clipboard=%d default=%d destroy=%d quit=%d add=%d", hotkeys, clipboards, defaults, destroys, quits, adds)
	}
}

func TestDispatchWindowMessageMenuFallbacks(t *testing.T) {
	defaults := 0
	d := &Desktop{}
	def := func() uintptr { defaults++; return 17 }
	noop := func() {}
	call := func(message uintptr, lparam uintptr) uintptr {
		return dispatchWindowMessage(d, message, 0, lparam, def, noop, noop, func() error { return nil })
	}
	// A menu message without an active menu, or with a non-menu control type, belongs to DefWindowProc.
	measure := measureItem{ctlType: odtMenu}
	if got := call(wmMeasureItem, uintptr(unsafe.Pointer(&measure))); got != 17 {
		t.Fatalf("measure without menu = %d", got)
	}
	draw := drawItem{ctlType: odtMenu}
	if got := call(wmDrawItem, uintptr(unsafe.Pointer(&draw))); got != 17 {
		t.Fatalf("draw without menu = %d", got)
	}
	d.drawing = &menuBuild{}
	measure.ctlType = 99
	if got := call(wmMeasureItem, uintptr(unsafe.Pointer(&measure))); got != 17 {
		t.Fatalf("non-menu measure = %d", got)
	}
	draw.ctlType = 99
	if got := call(wmDrawItem, uintptr(unsafe.Pointer(&draw))); got != 17 {
		t.Fatalf("non-menu draw = %d", got)
	}
	if defaults != 4 {
		t.Fatalf("default procedure calls = %d, want 4", defaults)
	}
}

func TestRunMessagePumpStopsOnQuitOrError(t *testing.T) {
	for _, stop := range []int32{0, -1} {
		reads, translations, dispatches := 0, 0, 0
		runMessagePump(func(m *msg) int32 {
			reads++
			if reads == 1 {
				m.message = 42
				return 1
			}
			return stop
		}, func(m *msg) {
			if m.message != 42 {
				t.Errorf("translated message = %d", m.message)
			}
			translations++
		}, func(m *msg) {
			if m.message != 42 {
				t.Errorf("dispatched message = %d", m.message)
			}
			dispatches++
		})
		if reads != 2 || translations != 1 || dispatches != 1 {
			t.Fatalf("stop %d: reads=%d translate=%d dispatch=%d", stop, reads, translations, dispatches)
		}
	}
}

func TestAddTrayReportsShellResult(t *testing.T) {
	old := shellNotifyIcon
	t.Cleanup(func() { shellNotifyIcon = old })
	d := &Desktop{tooltip: "tip"}
	shellNotifyIcon = func(command uintptr, n *notifyIconData) error {
		if command != nimAdd || n.callbackMessage != wmTray || n.flags != nifMessage|nifIcon|nifTip || syscall.UTF16ToString(n.tip[:]) != "tip" {
			t.Fatalf("tray data = %+v", n)
		}
		return nil
	}
	if err := d.addTray(); err != nil || !d.trayAdded {
		t.Fatalf("addTray() = %v, trayAdded=%v", err, d.trayAdded)
	}
	d.trayAdded = false
	shellNotifyIcon = func(uintptr, *notifyIconData) error { return errors.New("failed") }
	if err := d.addTray(); err == nil || d.trayAdded {
		t.Fatalf("failed addTray() = %v, trayAdded=%v", err, d.trayAdded)
	}
}

func TestMessageBoxWithPassesUTF16AndFlags(t *testing.T) {
	got := messageBoxWith("title", "body", mbYesNo, func(title, body *uint16, flags uintptr) uintptr {
		if syscall.UTF16ToString(unsafe.Slice(title, 6)) != "title" || syscall.UTF16ToString(unsafe.Slice(body, 5)) != "body" {
			t.Fatal("dialog text was not encoded as expected")
		}
		if flags != mbYesNo|mbSetForeground|mbTopmost {
			t.Fatalf("flags = %#x", flags)
		}
		return idYes
	})
	if got != idYes {
		t.Fatalf("messageBoxWith() = %d", got)
	}
}

func TestMessageBoxLocksAroundNativeCallWithoutShowingDialog(t *testing.T) {
	old := messageBoxNativeCall
	t.Cleanup(func() { messageBoxNativeCall = old })
	messageBoxNativeCall = func(title, body *uint16, flags uintptr) uintptr {
		if syscall.UTF16ToString(unsafe.Slice(title, 6)) != "title" || syscall.UTF16ToString(unsafe.Slice(body, 5)) != "body" {
			t.Fatal("dialog text was not encoded as expected")
		}
		if flags != mbYesNo|mbSetForeground|mbTopmost {
			t.Fatalf("native flags = %#x", flags)
		}
		return idYes
	}
	if got := messageBox("title", "body", mbYesNo); got != idYes {
		t.Fatalf("messageBox() = %d", got)
	}
}

func TestSetIconHandleFallsBackToApplicationIcon(t *testing.T) {
	oldMake, oldAppIcon := makeTrayIcon, applicationIcon
	t.Cleanup(func() { makeTrayIcon, applicationIcon = oldMake, oldAppIcon })
	makeTrayIcon = func(IconState) uintptr { return 0 }
	applicationIcon = func() uintptr { return 73 }
	d := &Desktop{}
	if got := d.setIconHandle(IconRetrying); got != 73 || d.iconShown != IconRetrying || d.icon != 0 {
		t.Fatalf("fallback icon=%d, shown=%v, owned=%d", got, d.iconShown, d.icon)
	}
}

func TestApplyUpdatesAnInstalledTrayAndQueuesWarning(t *testing.T) {
	old := shellNotifyIcon
	t.Cleanup(func() { shellNotifyIcon = old })
	var updates []notifyIconData
	shellNotifyIcon = func(command uintptr, n *notifyIconData) error {
		if command != nimModify {
			t.Errorf("shell command = %d", command)
		}
		updates = append(updates, *n)
		return nil
	}
	d := &Desktop{hwnd: 37, tooltip: "ready", trayAdded: true, icon: 1, iconState: IconConnected, iconShown: IconConnected}
	d.Notify("Attention", "Retry", true)
	d.apply()
	if len(updates) != 2 || updates[0].flags != nifTip || updates[1].flags != nifInfo ||
		updates[1].infoFlags != niifWarning || syscall.UTF16ToString(updates[1].infoTitle[:]) != "Attention" {
		t.Fatalf("tray updates = %+v", updates)
	}
	if len(d.notes) != 0 {
		t.Fatalf("queued notifications remain: %v", d.notes)
	}
}

func TestOpenClipboardRetriesNativeBusyResult(t *testing.T) {
	old := openClipboardNative
	t.Cleanup(func() { openClipboardNative = old })
	var calls int
	openClipboardNative = func(hwnd uintptr) bool {
		if hwnd != 23 {
			t.Errorf("clipboard owner = %d", hwnd)
		}
		calls++
		return calls == 2
	}
	if !openClipboard(23) || calls != 2 {
		t.Fatalf("openClipboard() calls=%d", calls)
	}
}

func TestStartRejectsSecondDesktopLoop(t *testing.T) {
	currentMu.Lock()
	previous := current
	current = &Desktop{}
	currentMu.Unlock()
	t.Cleanup(func() {
		currentMu.Lock()
		current = previous
		currentMu.Unlock()
	})
	if d, err := Start(Options{}); err == nil || d != nil || err.Error() != "the desktop loop is already running in this process" {
		t.Fatalf("Start() = (%v, %v), want already-running error", d, err)
	}
}

func TestAllowDarkMenusSkipsUnsupportedWindowsAndMissingExports(t *testing.T) {
	loads, calls := 0, 0
	load := func(*uint16) uintptr { loads++; return 0 }
	getProc := func(uintptr, uintptr) uintptr { return 0 }
	call := func(uintptr, ...uintptr) { calls++ }

	allowDarkMenusWith(func() (uintptr, osVersionInfo) {
		return 0, osVersionInfo{major: 9, build: 22000}
	}, load, getProc, call)
	allowDarkMenusWith(func() (uintptr, osVersionInfo) {
		return 0, osVersionInfo{major: 10, build: 18361}
	}, load, getProc, call)
	if loads != 0 || calls != 0 {
		t.Fatalf("unsupported Windows loaded theme %d times and called %d exports", loads, calls)
	}

	allowDarkMenusWith(func() (uintptr, osVersionInfo) {
		return 1, osVersionInfo{major: 10, build: 22000}
	}, load, getProc, call)
	if loads != 0 {
		t.Fatalf("failed version query loaded theme %d times", loads)
	}

	allowDarkMenusWith(func() (uintptr, osVersionInfo) {
		return 0, osVersionInfo{major: 10, build: 22000}
	}, load, getProc, call)
	if loads != 1 || calls != 0 {
		t.Fatalf("missing theme library: loads=%d calls=%d", loads, calls)
	}

	var ordinals []uintptr
	allowDarkMenusWith(func() (uintptr, osVersionInfo) {
		return 0, osVersionInfo{major: 10, build: 22000}
	}, func(*uint16) uintptr { return 8 }, func(_ uintptr, ordinal uintptr) uintptr {
		ordinals = append(ordinals, ordinal)
		if ordinal == 135 {
			return 1350
		}
		return 0
	}, func(p uintptr, args ...uintptr) {
		if p != 1350 || len(args) != 1 || args[0] != 1 {
			t.Fatalf("dark-mode call = (%d, %v)", p, args)
		}
		calls++
	})
	if calls != 1 || len(ordinals) != 2 || ordinals[0] != 135 || ordinals[1] != 136 {
		t.Fatalf("modern theme calls=%d ordinals=%v", calls, ordinals)
	}
}

func TestClipboardGlobalMemorySeamsRoundTripWithoutOpeningClipboard(t *testing.T) {
	want, err := syscall.UTF16FromString("desktop clipboard memory")
	if err != nil {
		t.Fatal(err)
	}
	h, err := writeTextCalls.alloc(uintptr(len(want) * 2))
	if err != nil || h == 0 {
		t.Skipf("Windows could not allocate clipboard memory: handle=%d error=%v", h, err)
	}
	defer writeTextCalls.free(h)

	writePtr := writeTextCalls.lock(h)
	if writePtr == 0 {
		t.Skip("Windows could not lock clipboard memory")
	}
	writeTextCalls.copy(writePtr, want)
	writeTextCalls.unlock(h)

	size := readTextCalls.size(h)
	if size != uintptr(len(want)*2) {
		t.Fatalf("GlobalSize = %d, want %d", size, len(want)*2)
	}
	readPtr := readTextCalls.lock(h)
	if readPtr == 0 {
		t.Skip("Windows could not re-lock clipboard memory")
	}
	got := make([]uint16, size/2)
	readTextCalls.copy(got, readPtr, size)
	readTextCalls.unlock(h)
	if text := syscall.UTF16ToString(got); text != "desktop clipboard memory" {
		t.Fatalf("GlobalAlloc memory round-trip = %q", text)
	}
}
