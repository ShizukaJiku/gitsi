//go:build windows

package desktop

import (
	"os"
	"testing"
	"time"
)

func TestALetterChoosesAnEntry(t *testing.T) {
	b := &menuBuild{}
	menu := b.build([]MenuItem{{Label: "Connected", Default: true}, {}, {Label: "Mailbox", Sub: []MenuItem{{Label: "Refresh"}}},
		{Label: "Services"}, {Label: "Settings"}, {Label: "Copied", Disabled: true}, {Label: "\u00d1and\u00fa"}})
	defer procDestroyMenu.Call(menu)
	old := highlighted
	defer func() { highlighted = old }()
	const execute, selectIt = mncExecute << 16, mncSelect << 16
	for _, c := range []struct {
		key  rune
		from int
		want uintptr
	}{{'m', -1, execute | 2}, {'M', 4, execute | 2}, {'s', -1, selectIt | 3}, {'s', 3, selectIt | 4}, {'s', 4, selectIt | 3},
		{'c', -1, 0}, {'x', -1, 0}, {'\u00f1', -1, execute | 6}} {
		highlighted = func(uintptr, int) int { return c.from }
		if got := b.menuChar(c.key, menu); got != c.want {
			t.Errorf("%q from %d: %#x, want %#x", c.key, c.from, got, c.want)
		}
	}
	highlighted = func(uintptr, int) int { return -1 }
	if sub := b.menuChar('r', menu); sub != 0 {
		t.Errorf("the letter of a submenu's entry chose %#x in the main menu", sub)
	}
	if got := b.menuChar('m', 0); got != 0 {
		t.Errorf("an unknown menu chose %#x", got)
	}
}

func TestTheMenuHotkeyOpensAndClosesTheMenu(t *testing.T) {
	oldBuild, oldTrack, oldDestroy, oldEnd := buildPopupMenu, trackPopupMenu, destroyPopupMenu, endMenu
	t.Cleanup(func() {
		buildPopupMenu, trackPopupMenu, destroyPopupMenu, endMenu = oldBuild, oldTrack, oldDestroy, oldEnd
	})
	d := &Desktop{menu: []MenuItem{{Label: "Quit"}}}
	press := func() {
		dispatchWindowMessage(d, wmHotkey, menuHotkeyID, 0, func() uintptr { return 0 }, func() {}, func() {}, func() error { return nil })
	}
	opened, ended := 0, 0
	b := &menuBuild{}
	buildPopupMenu = func(IconState, []MenuItem) (*menuBuild, uintptr) { return b, 7 }
	destroyPopupMenu = func(uintptr) {}
	endMenu = func() { ended++ }
	trackPopupMenu = func(uintptr, uintptr, []func()) uintptr {
		opened++
		press() // again, while it is open
		return 0
	}
	press()
	if opened != 1 || ended != 1 || !b.letters {
		t.Fatalf("opened %d, ended %d, letters %v", opened, ended, b.letters)
	}
}

// With the real menu, which takes the focus for a moment: GITSI_TEST_TRAY_MENU=1. The keys go to its window only.
func TestRealMenuTakesLetters(t *testing.T) {
	if os.Getenv("GITSI_TEST_TRAY_MENU") == "" {
		t.Skip("GITSI_TEST_TRAY_MENU is not set")
	}
	chosen := make(chan string, 1)
	d, err := Start(Options{Menu: []MenuItem{{Label: "Title", Default: true}, {Label: "Alpha"},
		{Label: "More", Sub: []MenuItem{{Label: "One"}, {Label: "Two", Action: func() { chosen <- "two" }}}}}})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	procPostMessageW.Call(d.hwnd, wmHotkey, menuHotkeyID, 0)
	const keyDown = 0x0100
	for _, vk := range []uintptr{'M', 'T'} {
		time.Sleep(700 * time.Millisecond)
		procPostMessageW.Call(d.hwnd, keyDown, vk, 0)
	}
	select {
	case <-chosen:
	case <-time.After(3 * time.Second):
		t.Fatal("M and T did not choose More > Two")
	}
}

func TestTheMenuIsDrawnAtTheMonitorsScale(t *testing.T) {
	size := func(dpi int32) (w, h uint32) {
		b := newMenuBuild(IconHub, false, dpi)
		defer b.free()
		b.entries = []entry{{it: MenuItem{Label: "Mailbox", Badge: "3"}, label: "Mailbox", sub: true}}
		m := measureItem{}
		b.measure(&m)
		return m.itemWidth, m.itemHeight
	}
	w, h := size(96)
	w150, h150 := size(144)
	if h != rowHeight || h150 != rowHeight*3/2 || w150 < w*13/10 || w150 > w*17/10 {
		t.Fatalf("100%%: %dx%d, 150%%: %dx%d", w, h, w150, h150)
	}
}
