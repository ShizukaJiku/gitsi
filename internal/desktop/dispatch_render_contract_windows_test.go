//go:build windows

package desktop

import (
	"testing"
	"unsafe"
)

func TestDispatchWindowMessageMeasuresAndDrawsMenuEntry(t *testing.T) {
	d := &Desktop{drawing: &menuBuild{entries: []entry{{it: MenuItem{}}}}}
	defaults := 0
	call := func(message uintptr, lparam uintptr) uintptr {
		return dispatchWindowMessage(d, message, 0, lparam, func() uintptr {
			defaults++
			return 17
		}, func() {}, func() {}, func() error { return nil })
	}

	measure := measureItem{ctlType: odtMenu, itemData: 0}
	if got := call(wmMeasureItem, uintptr(unsafe.Pointer(&measure))); got != 1 || measure.itemWidth != 40 || measure.itemHeight != sepHeight {
		t.Fatalf("menu measure = result %d, size %dx%d", got, measure.itemWidth, measure.itemHeight)
	}
	draw := drawItem{ctlType: odtMenu, itemData: 0}
	if got := call(wmDrawItem, uintptr(unsafe.Pointer(&draw))); got != 1 {
		t.Fatalf("menu draw result = %d", got)
	}
	if defaults != 0 {
		t.Fatalf("default procedure calls = %d", defaults)
	}
}

// Smoke: with no window the default procedure answers 0 to everything, so only not crashing can be checked.
func TestWindowProcWithoutActiveDesktopDoesNotCrash(t *testing.T) {
	currentMu.Lock()
	previous := current
	current = nil
	currentMu.Unlock()
	t.Cleanup(func() {
		currentMu.Lock()
		current = previous
		currentMu.Unlock()
	})
	wndProc(0, wmNull, 0, 0)
}
