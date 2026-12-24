package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

func TestDialogActionsUsePrivateHeadlessSeams(t *testing.T) {
	oldMessage, oldFolder := showMessageBox, pickFolderDialog
	t.Cleanup(func() { showMessageBox, pickFolderDialog = oldMessage, oldFolder })
	var calls []struct {
		title, text string
		flags       uintptr
	}
	showMessageBox = func(title, text string, flags uintptr) uintptr {
		calls = append(calls, struct {
			title, text string
			flags       uintptr
		}{title, text, flags})
		return idYes
	}
	d := &Desktop{}
	if !d.Confirm("confirm", "continue?") {
		t.Fatal("yes response was not returned")
	}
	d.Message("notice", "finished")
	if len(calls) != 2 || calls[0].title != "confirm" || calls[0].text != "continue?" ||
		calls[0].flags != mbYesNo|mbIconQuestion|mbDefButton2 || calls[1].flags != mbOK|mbIconInformation {
		t.Fatalf("dialog calls = %+v", calls)
	}
	pickFolderDialog = func(title string) (string, bool) {
		if title != "choose project" {
			t.Errorf("folder title = %q", title)
		}
		return `C:\projects`, true
	}
	if path, ok := d.PickFolder("choose project"); !ok || path != `C:\projects` {
		t.Fatalf("PickFolder = %q, %v", path, ok)
	}
}

func TestClipboardFormatAndPrivacyPolicies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		formats map[uintptr]bool
		png     bool
		want    bool
	}{
		{name: "Unicode text", formats: map[uintptr]bool{cfUnicodeText: true}, want: true},
		{name: "files take precedence", formats: map[uintptr]bool{cfUnicodeText: true, cfHDrop: true}},
		{name: "bitmap takes precedence", formats: map[uintptr]bool{cfUnicodeText: true, cfBitmap: true}},
		{name: "DIB takes precedence", formats: map[uintptr]bool{cfUnicodeText: true, cfDIB: true}},
		{name: "version 5 DIB takes precedence", formats: map[uintptr]bool{cfUnicodeText: true, cfDIBV5: true}},
		{name: "PNG takes precedence", formats: map[uintptr]bool{cfUnicodeText: true}, png: true},
		{name: "no text", formats: map[uintptr]bool{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := clipboardHasDirectText(func(f uintptr) bool { return tc.formats[f] }, func() bool { return tc.png })
			if got != tc.want {
				t.Fatalf("clipboardHasDirectText = %v, want %v", got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		name      string
		available map[string]uintptr
		values    map[uintptr]uint32
		want      bool
	}{
		{name: "no markers", available: map[string]uintptr{}, values: map[uintptr]uint32{}},
		{name: "exclude monitoring", available: map[string]uintptr{"ExcludeClipboardContentFromMonitorProcessing": 1}, want: true},
		{name: "exclude history", available: map[string]uintptr{"CanIncludeInClipboardHistory": 2}, values: map[uintptr]uint32{2: 0}, want: true},
		{name: "exclude cloud", available: map[string]uintptr{"CanUploadToCloudClipboard": 3}, values: map[uintptr]uint32{3: 0}, want: true},
		{name: "history allowed", available: map[string]uintptr{"CanIncludeInClipboardHistory": 2}, values: map[uintptr]uint32{2: 1}},
	} {
		t.Run("privacy/"+tc.name, func(t *testing.T) {
			got := clipboardPrivate(func(name string) uintptr { return tc.available[name] }, func(f uintptr) (uint32, bool) {
				value, ok := tc.values[f]
				return value, ok
			})
			if got != tc.want {
				t.Fatalf("clipboardPrivate = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEmptyPopupAndDoneChannel(t *testing.T) {
	d := &Desktop{}
	d.popup(false) // an empty menu must return before using any window or menu handles
	if d.Done() != nil {
		t.Fatal("unstarted desktop should not have a completion channel")
	}
}

// The structs passed to Windows must have its exact layout: a wrong size makes Shell_NotifyIcon fail (or read garbage).
func TestStructLayouts(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("sizes checked for 64-bit Windows")
	}
	if n := unsafe.Sizeof(notifyIconData{}); n != 976 {
		t.Fatalf("NOTIFYICONDATAW is 976 bytes on 64-bit Windows, got %d", n)
	}
	if n := unsafe.Sizeof(wndClassEx{}); n != 80 {
		t.Fatalf("WNDCLASSEXW is 80 bytes on 64-bit Windows, got %d", n)
	}
	if n := unsafe.Sizeof(msg{}); n != 48 {
		t.Fatalf("MSG is 48 bytes on 64-bit Windows, got %d", n)
	}
	if n := unsafe.Sizeof(bitmapInfoHeader{}); n != 40 {
		t.Fatalf("BITMAPINFOHEADER is 40 bytes, got %d", n)
	}
	if n := unsafe.Sizeof(iconInfo{}); n != 32 {
		t.Fatalf("ICONINFO is 32 bytes on 64-bit Windows, got %d", n)
	}
	for name, sz := range map[string][2]uintptr{
		"MEASUREITEMSTRUCT": {unsafe.Sizeof(measureItem{}), 32}, "DRAWITEMSTRUCT": {unsafe.Sizeof(drawItem{}), 64},
		"MENUINFO": {unsafe.Sizeof(menuInfo{}), 40}, "LOGFONTW": {unsafe.Sizeof(logFont{}), 92},
		"NONCLIENTMETRICSW": {unsafe.Sizeof(nonClientMetrics{}), 504},
	} {
		if sz[0] != sz[1] {
			t.Fatalf("%s is %d bytes on 64-bit Windows, got %d", name, sz[1], sz[0])
		}
	}
	if n := unsafe.Sizeof(browseInfo{}); n != 64 {
		t.Fatalf("BROWSEINFOW is 64 bytes on 64-bit Windows, got %d", n)
	}
	if n := unsafe.Sizeof(osVersionInfo{}); n != 276 {
		t.Fatalf("RTL_OSVERSIONINFOW is 276 bytes, got %d", n)
	}
}

// The drawn menu: every entry measures and draws into a real device context, with the title's two lines, a badge, a grey
// column, a check mark, a separator and a submenu; and everything it created is freed.
func TestOwnerDrawnMenu(t *testing.T) {
	b := newMenuBuild(IconHub, false, 96)
	menu := b.build([]MenuItem{
		{Label: "Hub, sharing the clipboard", Note: "1 edge listening", Default: true, Icon: GlyphLogo},
		{},
		{Label: "Inbox", Badge: "2", Icon: GlyphInbox, Sub: []MenuItem{{Label: "Refresh", Icon: GlyphRefresh, Action: func() {}}}},
		{Label: "Send what I copied\tCtrl+Shift+Alt+C", Icon: GlyphSend, Action: func() {}},
		{Label: "Send every copy", Checked: true, Action: func() {}},
		{Label: "Reading the list...", Disabled: true},
	})
	if menu == 0 || len(b.entries) != 7 || b.font == 0 || b.bold == 0 {
		t.Fatalf("menu %v, %d entries, fonts %v %v", menu, len(b.entries), b.font, b.bold)
	}
	defer procDestroyMenu.Call(menu)
	screen, _, _ := procGetDC.Call(0)
	mem, _, _ := procCreateCompatibleDC.Call(screen)
	procReleaseDC.Call(0, screen)
	defer procDeleteDC.Call(mem)
	heights := map[int]uint32{}
	for i := range b.entries {
		m := measureItem{ctlType: odtMenu, itemData: uintptr(i)}
		b.measure(&m)
		if m.itemWidth == 0 || m.itemHeight == 0 {
			t.Fatalf("entry %d has no size", i)
		}
		heights[i] = m.itemHeight
		for _, state := range []uint32{0, odsSelected} {
			b.draw(&drawItem{ctlType: odtMenu, hdc: mem, rc: winRect{0, 0, int32(m.itemWidth), int32(m.itemHeight)}, itemData: uintptr(i), itemState: state})
		}
	}
	if heights[0] != titleHeight || heights[1] != sepHeight || heights[2] != rowHeight {
		t.Fatalf("title, separator and row heights: %v", heights)
	}
	b.free()
	if len(b.bitmaps) != 0 || len(b.brushes) != 0 || b.font != 0 {
		t.Fatal("freed")
	}
}

// Every state becomes a real icon Windows accepts (the tray would otherwise fall back to the generic one).
func TestMakeIconForEveryState(t *testing.T) {
	for _, st := range []IconState{IconConnected, IconHub, IconRetrying} {
		h := makeIcon(st)
		if h == 0 {
			t.Fatalf("state %d: Windows refused the icon", st)
		}
		procDestroyIcon.Call(h)
	}
}

// Submenus are built with every entry's action at the id the menu returns, separators and submenu titles taking none.
func TestBuildMenuKeepsEachActionAtItsID(t *testing.T) {
	var got []string
	act := func(s string) func() { return func() { got = append(got, s) } }
	actions := []func(){nil}
	menu := buildMenu([]MenuItem{
		{Label: "Status", Disabled: true},
		{},
		{Label: "Mailbox", Sub: []MenuItem{
			{Label: "report.pdf", Sub: []MenuItem{{Label: "Copy", Action: act("copy")}, {Label: "Discard", Action: act("discard")}}},
			{Label: "Refresh", Action: act("refresh")},
		}},
		{Label: "Quit", Action: act("quit")},
	}, &actions)
	if menu == 0 {
		t.Fatal("the menu was not created")
	}
	defer procDestroyMenu.Call(menu)
	if len(actions) != 6 || actions[1] != nil {
		t.Fatalf("ids 1..5: status, copy, discard, refresh, quit; got %d", len(actions)-1)
	}
	for _, i := range []int{2, 3, 4, 5} {
		actions[i]()
	}
	if strings.Join(got, ",") != "copy,discard,refresh,quit" {
		t.Fatal(got)
	}
}

func TestLockIsExclusiveUntilReleased(t *testing.T) {
	name := fmt.Sprintf("gitsi-test-%d", time.Now().UnixNano())
	release, err := Lock(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(name); !errors.Is(err, ErrRunning) {
		t.Fatalf("a second lock must say it is running: %v", err)
	}
	release()
	release() // twice is harmless
	again, err := Lock(name)
	if err != nil {
		t.Fatalf("after release the lock is free: %v", err)
	}
	again()
}

// Over a temporary key, never the user's real Run key.
func TestAutostartOverATemporaryKey(t *testing.T) {
	a := Autostart{Key: fmt.Sprintf(`Software\gitsi-test-%d`, time.Now().UnixNano()), Name: "gitsi-watch"}
	defer a.deleteKey()
	if _, ok, err := a.Get(); err != nil || ok {
		t.Fatalf("a missing entry: %v %v", ok, err)
	}
	cmd := `"C:\Program Files\gitsi\gitsi.exe" watch -tray`
	if err := a.Set(cmd); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := a.Get(); err != nil || !ok || got != cmd {
		t.Fatalf("%q %v %v", got, ok, err)
	}
	if err := a.Remove(); err != nil {
		t.Fatal(err)
	}
	if err := a.Remove(); err != nil {
		t.Fatalf("removing a missing entry is not an error: %v", err)
	}
	if _, ok, _ := a.Get(); ok {
		t.Fatal("the entry must be gone")
	}
}

func setClipboard(t *testing.T, script string) {
	t.Helper()
	out, err := procx.Background(winps.Command(context.Background(), "-NoLogo", "-NoProfile", "-NonInteractive", "-STA", "-Command",
		"Add-Type -AssemblyName System.Windows.Forms; "+script)).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
}

// The real loop against the real Windows API: the listener hears a change, Seq moves, a private copy is recognized, the tray icon
// and the hotkey are registered and removed. Opt-in: it changes the user's clipboard (and restores the text that was there).
func TestRealDesktopLoop(t *testing.T) {
	if os.Getenv("GITSI_REAL_CLIPBOARD") != "1" {
		t.Skip("opt-in: changes the real clipboard (GITSI_REAL_CLIPBOARD=1)")
	}
	saved, _ := procx.Background(winps.Command(context.Background(), "-NoProfile", "-STA", "-Command", "Get-Clipboard -Raw")).Output()
	if text := strings.TrimRight(string(saved), "\r\n"); text != "" { // SetText refuses an empty text: then there is nothing to restore
		defer setClipboard(t, "[Windows.Forms.Clipboard]::SetText('"+strings.ReplaceAll(text, "'", "''")+"')")
	}

	var changes atomic.Int32
	d, err := Start(Options{Hotkey: "ctrl+shift+alt+f23", Clipboard: true, Tray: true, Tooltip: "gitsi test",
		Menu: []MenuItem{{Label: "More", Sub: []MenuItem{{Label: "Quit"}}}}, Icon: IconRetrying, OnClipboard: func() { changes.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.HotkeyErr != nil {
		t.Fatalf("the hotkey must register: %v", d.HotkeyErr)
	}
	if _, err := Start(Options{}); err == nil {
		t.Fatal("only one loop per process")
	}
	before := Seq()
	setClipboard(t, "[Windows.Forms.Clipboard]::SetText('gitsi desktop test')")
	deadline := time.Now().Add(3 * time.Second)
	for changes.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if changes.Load() == 0 || Seq() == before {
		t.Fatalf("the change must be heard (%d) and the counter move (%d -> %d)", changes.Load(), before, Seq())
	}
	if Private() {
		t.Fatal("a plain text is not private")
	}
	setClipboard(t, `$o = New-Object Windows.Forms.DataObject; $o.SetText('secret'); `+
		`$o.SetData('ExcludeClipboardContentFromMonitorProcessing', (New-Object IO.MemoryStream(,[byte[]](0)))); `+
		`[Windows.Forms.Clipboard]::SetDataObject($o, $true)`)
	if !Private() {
		t.Fatal("a copy marked ExcludeClipboardContentFromMonitorProcessing is private")
	}
	setClipboard(t, `$o = New-Object Windows.Forms.DataObject; $o.SetText('secret'); `+
		`$o.SetData('CanIncludeInClipboardHistory', (New-Object IO.MemoryStream(,[byte[]](0,0,0,0)))); `+
		`[Windows.Forms.Clipboard]::SetDataObject($o, $true)`)
	if !Private() {
		t.Fatal("a copy with CanIncludeInClipboardHistory = 0 is private")
	}
	// the direct text path: written by the loop's window, read back without PowerShell, the counter moving
	before = Seq()
	if err := d.WriteText("gitsi: texto directo, ñ y emoji 😀"); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := ReadText(); err != nil || !ok || got != "gitsi: texto directo, ñ y emoji 😀" || Seq() == before {
		t.Fatalf("%q %v %v (seq %d -> %d)", got, ok, err, before, Seq())
	}
	setClipboard(t, `$f = New-Object Collections.Specialized.StringCollection; [void]$f.Add($env:WINDIR); [Windows.Forms.Clipboard]::SetFileDropList($f)`)
	if _, ok, _ := ReadText(); ok {
		t.Fatal("files copied in Explorer go through the full reader, not as text")
	}
	d.SetTooltip("gitsi test: updated")
	d.SetIcon(IconConnected)
	d.Notify("gitsi test", "a notification", false)
	time.Sleep(100 * time.Millisecond)
	d.Close()
	again, err := Start(Options{Hotkey: "ctrl+shift+alt+f23"})
	if err != nil || again.HotkeyErr != nil {
		t.Fatalf("after Close everything is released (window class, hotkey): %v %v", err, again.HotkeyErr)
	}
	again.Close()
}

// This lifecycle test creates only a hidden window. Clipboard listening and tray integration stay disabled, so it never reads or changes user clipboard data.
func TestDesktopLoopWithoutClipboardOrTray(t *testing.T) {
	d, err := Start(Options{Tooltip: "gitsi test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Start(Options{}); err == nil {
		t.Fatal("second desktop loop was accepted")
	}
	d.SetTooltip("updated")
	d.SetIcon(IconConnected)
	d.SetMenu([]MenuItem{{Label: "Quit"}})
	d.Notify("test", "notification", false)
	d.Close()
	select {
	case <-d.Done():
	default:
		t.Fatal("desktop loop did not stop")
	}
}

func TestClipboardPrivacyMarkers(t *testing.T) {
	const exclude = "ExcludeClipboardContentFromMonitorProcessing"
	const history = "CanIncludeInClipboardHistory"
	const cloud = "CanUploadToCloudClipboard"
	for _, tc := range []struct {
		name    string
		formats map[string]uintptr
		values  map[uintptr]uint32
		private bool
	}{
		{name: "ordinary copy"},
		{name: "explicit exclusion", formats: map[string]uintptr{exclude: 1}, private: true},
		{name: "history disabled", formats: map[string]uintptr{history: 2}, values: map[uintptr]uint32{2: 0}, private: true},
		{name: "cloud disabled", formats: map[string]uintptr{history: 2, cloud: 3}, values: map[uintptr]uint32{2: 1, 3: 0}, private: true},
		{name: "marker unreadable", formats: map[string]uintptr{history: 2}},
		{name: "history and cloud allowed", formats: map[string]uintptr{history: 2, cloud: 3}, values: map[uintptr]uint32{2: 1, 3: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := clipboardPrivate(func(name string) uintptr { return tc.formats[name] },
				func(id uintptr) (uint32, bool) {
					if id == tc.formats[exclude] {
						t.Fatal("the exclusion flag is checked by presence")
					}
					value, ok := tc.values[id]
					return value, ok
				})
			if got != tc.private {
				t.Fatalf("private = %v, want %v", got, tc.private)
			}
		})
	}
}

func TestHiddenDesktopDispatchesNotificationsAndRejectsInvalidText(t *testing.T) {
	events := make(chan string, 4)
	d, err := Start(Options{
		OnHotkey:    func() { events <- "hotkey" },
		OnClipboard: func() { events <- "clipboard" },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, msg := range []struct{ message, id uintptr }{
		{wmHotkey, hotkeyID + 1},
		{wmHotkey, hotkeyID},
		{wmClipboardUpdate, 0},
	} {
		if ok, _, err := procPostMessageW.Call(d.hwnd, msg.message, msg.id, 0); ok == 0 {
			t.Fatalf("post message %#x: %v", msg.message, err)
		}
	}
	if err := d.WriteText("invalid\x00text"); err == nil {
		t.Fatal("the desktop loop accepted invalid text")
	}
	for _, want := range []string{"hotkey", "clipboard"} {
		select {
		case got := <-events:
			if got != want {
				t.Fatalf("event %q, want %q", got, want)
			}
		default:
			t.Fatalf("missing event %q", want)
		}
	}
	select {
	case event := <-events:
		t.Fatalf("unexpected event %q", event)
	default:
	}
}

func TestTrayUpdateEncodesTooltipsAndNotificationPriority(t *testing.T) {
	d := &Desktop{hwnd: 37, icon: 1, iconShown: IconConnected}
	var updates []notifyIconData
	tip := strings.Repeat("x", 200)
	d.applyTray(tip, [][2]string{{"!Warning", "database unavailable"}, {"Information", "connected"}}, IconConnected,
		func(update *notifyIconData) { updates = append(updates, *update) })
	if len(updates) != 3 {
		t.Fatalf("got %d tray updates", len(updates))
	}
	if got := syscall.UTF16ToString(updates[0].tip[:]); got != strings.Repeat("x", len(updates[0].tip)-1) ||
		updates[0].tip[len(updates[0].tip)-1] != 0 || updates[0].flags != nifTip || updates[0].wnd != d.hwnd {
		t.Fatalf("invalid tooltip update: %q, flags %x", got, updates[0].flags)
	}
	for index, want := range []struct {
		flag        uint32
		title, text string
	}{
		{niifWarning, "Warning", "database unavailable"},
		{niifInfo, "Information", "connected"},
	} {
		update := updates[index+1]
		if update.flags != nifInfo || update.infoFlags != want.flag ||
			syscall.UTF16ToString(update.infoTitle[:]) != want.title || syscall.UTF16ToString(update.info[:]) != want.text {
			t.Fatalf("incorrect notification %d: flags %x, priority %x", index, update.flags, update.infoFlags)
		}
	}
	var invalid [8]uint16
	copyUTF16(invalid[:], "bad\x00text")
	if invalid[0] != 0 {
		t.Fatal("invalid Win32 text was not cleared")
	}
}

func TestTrayInstallationAndIconReplacementWithoutShellNotifications(t *testing.T) {
	d := &Desktop{hwnd: 37, tooltip: "Waiting for hub", iconState: IconRetrying}
	defer func() {
		if d.icon != 0 {
			procDestroyIcon.Call(d.icon)
		}
	}()
	refused := errors.New("tray unavailable")
	check := func(n *notifyIconData) {
		t.Helper()
		if n.wnd != d.hwnd || n.flags != nifMessage|nifIcon|nifTip || n.callbackMessage != wmTray ||
			syscall.UTF16ToString(n.tip[:]) != d.tooltip || n.icon == 0 {
			t.Fatalf("invalid registration flags %x, callback %#x, icon %d", n.flags, n.callbackMessage, n.icon)
		}
	}
	if err := d.installTray(func(n *notifyIconData) error { check(n); return refused }); !errors.Is(err, refused) || d.trayAdded {
		t.Fatalf("failed tray installation returned %v, added %v", err, d.trayAdded)
	}
	if err := d.installTray(func(n *notifyIconData) error { check(n); return nil }); err != nil || !d.trayAdded {
		t.Fatalf("tray retry returned %v, added %v", err, d.trayAdded)
	}
	d.applyTray("Connected", nil, IconConnected, func(n *notifyIconData) {
		if n.flags != nifTip|nifIcon || n.icon == 0 || d.iconShown != IconConnected {
			t.Fatalf("replacement emitted flags %x, icon %d, state %v", n.flags, n.icon, d.iconShown)
		}
	})
}

func TestDirectClipboardTextDefersToFilesAndImages(t *testing.T) {
	for _, tc := range []struct {
		name               string
		rich               uintptr
		png, unicode, want bool
	}{
		{name: "files", rich: cfHDrop, unicode: true},
		{name: "bitmap", rich: cfBitmap, unicode: true},
		{name: "DIB", rich: cfDIB, unicode: true},
		{name: "DIBV5", rich: cfDIBV5, unicode: true},
		{name: "PNG", png: true, unicode: true},
		{name: "empty"},
		{name: "Unicode text", unicode: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := clipboardHasDirectText(func(format uintptr) bool {
				return format == tc.rich || format == cfUnicodeText && tc.unicode
			}, func() bool {
				if tc.rich != 0 {
					t.Error("registered PNG format checked after a richer format was found")
				}
				return tc.png
			})
			if got != tc.want {
				t.Fatalf("direct text = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestDesktopApplyCompletesQueuedWritesWithoutTray(t *testing.T) {
	done := make(chan error, 1)
	d := &Desktop{
		writes: []textWrite{{text: "invalid\x00text", done: done}},
		notes:  [][2]string{{"notice", "text"}},
	}
	d.apply()
	if err := <-done; err == nil {
		t.Fatal("an invalid clipboard write succeeded")
	}
	if len(d.writes) != 0 || len(d.notes) != 0 {
		t.Fatalf("queued work remains: %d writes, %d notices", len(d.writes), len(d.notes))
	}
}
