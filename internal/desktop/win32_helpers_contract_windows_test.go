package desktop

import (
	"errors"
	"testing"
	"time"
)

func TestAvailableWithChecksRegisteredClipboardFormat(t *testing.T) {
	var checked uintptr
	register := func(string) uintptr { return 42 }
	available := func(f uintptr) bool { checked = f; return true }
	if got := availableWith("custom", register, available); got != 42 || checked != 42 {
		t.Fatalf("availableWith = %d, checked %d", got, checked)
	}
	if got := availableWith("custom", func(string) uintptr { return 0 }, func(uintptr) bool {
		t.Fatal("availability checked after registration failed")
		return false
	}); got != 0 {
		t.Fatalf("unregistered format = %d", got)
	}
	if got := availableWith("custom", register, func(uintptr) bool { return false }); got != 0 {
		t.Fatalf("absent format = %d", got)
	}
}

func TestOpenClipboardWithRetriesAndStops(t *testing.T) {
	tries, waits := 0, 0
	if !openClipboardWith(19, func(hwnd uintptr) bool {
		tries++
		return hwnd == 19 && tries == 3
	}, func() { waits++ }) {
		t.Fatal("openClipboardWith did not retry to success")
	}
	if tries != 3 || waits != 2 {
		t.Fatalf("success attempts/waits = %d/%d", tries, waits)
	}
	tries, waits = 0, 0
	if openClipboardWith(0, func(uintptr) bool { tries++; return false }, func() { waits++ }) {
		t.Fatal("openClipboardWith succeeded when the clipboard stayed busy")
	}
	if tries != 20 || waits != 20 {
		t.Fatalf("failure attempts/waits = %d/%d", tries, waits)
	}
}

func TestLightThemeValueHandlesUnavailableAndRegistryValues(t *testing.T) {
	if lightThemeValue(func() (uint32, error) { return 0, errors.New("missing") }) {
		t.Fatal("unavailable value selected light theme")
	}
	if lightThemeValue(func() (uint32, error) { return 0, nil }) {
		t.Fatal("zero value selected light theme")
	}
	if !lightThemeValue(func() (uint32, error) { return 1, nil }) {
		t.Fatal("non-zero value did not select light theme")
	}
}

func TestLockRejectsInvalidMutexName(t *testing.T) {
	if _, err := Lock("bad\x00name"); err == nil {
		t.Fatal("Lock accepted a name that cannot be encoded as UTF-16")
	}
}

func TestPopupUsesInjectedNativeMenuOperations(t *testing.T) {
	oldBuild, oldTrack, oldDestroy := buildPopupMenu, trackPopupMenu, destroyPopupMenu
	t.Cleanup(func() {
		buildPopupMenu, trackPopupMenu, destroyPopupMenu = oldBuild, oldTrack, oldDestroy
	})
	opened, selected, destroyed := make(chan struct{}, 1), make(chan struct{}, 1), make(chan uintptr, 1)
	buildPopupMenu = func(st IconState, items []MenuItem) (*menuBuild, uintptr) {
		if st != IconConnected || len(items) != 1 {
			t.Errorf("popup build state/items = %v/%d", st, len(items))
		}
		return &menuBuild{actions: []func(){nil, func() { selected <- struct{}{} }}}, 22
	}
	trackPopupMenu = func(hwnd, menu uintptr, actions []func()) uintptr {
		if hwnd != 11 || menu != 22 || len(actions) != 2 {
			t.Errorf("popup tracking args = %d/%d/%d", hwnd, menu, len(actions))
		}
		return 1
	}
	destroyPopupMenu = func(menu uintptr) { destroyed <- menu }
	d := &Desktop{
		hwnd: 11, iconState: IconConnected, menu: []MenuItem{{Label: "Run"}},
		opt: Options{OnOpen: func() { opened <- struct{}{} }},
	}
	d.popup(false)
	for name, ch := range map[string]<-chan struct{}{"open callback": opened, "selected action": selected} {
		select {
		case <-ch:
		case <-time.After(time.Second):
			t.Fatalf("%s did not run", name)
		}
	}
	if got := <-destroyed; got != 22 {
		t.Fatalf("destroyed menu = %d", got)
	}
	if d.drawing != nil {
		t.Fatal("drawing state remained set after popup closed")
	}
}

func TestPopupHandlesMenuBuildFailureAndInvalidSelection(t *testing.T) {
	oldBuild, oldTrack, oldDestroy := buildPopupMenu, trackPopupMenu, destroyPopupMenu
	t.Cleanup(func() {
		buildPopupMenu, trackPopupMenu, destroyPopupMenu = oldBuild, oldTrack, oldDestroy
	})
	trackCalls, destroyCalls := 0, 0
	buildPopupMenu = func(IconState, []MenuItem) (*menuBuild, uintptr) {
		return &menuBuild{actions: []func(){nil}}, 0
	}
	trackPopupMenu = func(uintptr, uintptr, []func()) uintptr { trackCalls++; return 1 }
	destroyPopupMenu = func(uintptr) { destroyCalls++ }
	d := &Desktop{menu: []MenuItem{{Label: "Run"}}}
	d.popup(false)
	if trackCalls != 0 || destroyCalls != 0 || d.drawing != nil {
		t.Fatalf("failed build left state: track=%d destroy=%d drawing=%v", trackCalls, destroyCalls, d.drawing)
	}
	if popupAction(0, []func(){nil}) != nil || popupAction(3, []func(){nil}) != nil {
		t.Fatal("empty or out-of-range selection returned an action")
	}
}
