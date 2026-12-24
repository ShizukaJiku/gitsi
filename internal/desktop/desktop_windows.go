package desktop

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")
	ntdll    = syscall.NewLazyDLL("ntdll.dll")
	ole32    = syscall.NewLazyDLL("ole32.dll")

	procRegisterClassExW              = user32.NewProc("RegisterClassExW")
	procCreateWindowExW               = user32.NewProc("CreateWindowExW")
	procDefWindowProcW                = user32.NewProc("DefWindowProcW")
	procDestroyWindow                 = user32.NewProc("DestroyWindow")
	procGetMessageW                   = user32.NewProc("GetMessageW")
	procTranslateMessage              = user32.NewProc("TranslateMessage")
	procDispatchMessageW              = user32.NewProc("DispatchMessageW")
	procPostMessageW                  = user32.NewProc("PostMessageW")
	procPostQuitMessage               = user32.NewProc("PostQuitMessage")
	procRegisterHotKey                = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey              = user32.NewProc("UnregisterHotKey")
	procAddClipboardFormatListener    = user32.NewProc("AddClipboardFormatListener")
	procRemoveClipboardFormatListener = user32.NewProc("RemoveClipboardFormatListener")
	procGetClipboardSequenceNumber    = user32.NewProc("GetClipboardSequenceNumber")
	procRegisterClipboardFormatW      = user32.NewProc("RegisterClipboardFormatW")
	procIsClipboardFormatAvailable    = user32.NewProc("IsClipboardFormatAvailable")
	procOpenClipboard                 = user32.NewProc("OpenClipboard")
	procCloseClipboard                = user32.NewProc("CloseClipboard")
	procEmptyClipboard                = user32.NewProc("EmptyClipboard")
	procSetClipboardData              = user32.NewProc("SetClipboardData")
	procGetClipboardData              = user32.NewProc("GetClipboardData")
	procRegisterWindowMessageW        = user32.NewProc("RegisterWindowMessageW")
	procCreatePopupMenu               = user32.NewProc("CreatePopupMenu")
	procAppendMenuW                   = user32.NewProc("AppendMenuW")
	procTrackPopupMenu                = user32.NewProc("TrackPopupMenu")
	procDestroyMenu                   = user32.NewProc("DestroyMenu")
	procEndMenu                       = user32.NewProc("EndMenu")
	procGetMenuState                  = user32.NewProc("GetMenuState")
	procSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	procGetCursorPos                  = user32.NewProc("GetCursorPos")
	procMonitorFromPoint              = user32.NewProc("MonitorFromPoint")
	procSetThreadDpiAwarenessContext  = user32.NewProc("SetThreadDpiAwarenessContext")
	procGetDpiForMonitor              = syscall.NewLazyDLL("shcore.dll").NewProc("GetDpiForMonitor")
	procLoadIconW                     = user32.NewProc("LoadIconW")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procCreateIconIndirect            = user32.NewProc("CreateIconIndirect")
	procDestroyIcon                   = user32.NewProc("DestroyIcon")
	procMessageBoxW                   = user32.NewProc("MessageBoxW")
	procSHBrowseForFolderW            = shell32.NewProc("SHBrowseForFolderW")
	procSHGetPathFromIDListW          = shell32.NewProc("SHGetPathFromIDListW")
	procCoInitializeEx                = ole32.NewProc("CoInitializeEx")
	procCoUninitialize                = ole32.NewProc("CoUninitialize")
	procCoTaskMemFree                 = ole32.NewProc("CoTaskMemFree")
	procCreateDIBSection              = gdi32.NewProc("CreateDIBSection")
	procCreateBitmap                  = gdi32.NewProc("CreateBitmap")
	procDeleteObject                  = gdi32.NewProc("DeleteObject")
	procRtlGetVersion                 = ntdll.NewProc("RtlGetVersion")
	procGetProcAddress                = kernel32.NewProc("GetProcAddress")
	procLoadLibraryW                  = kernel32.NewProc("LoadLibraryW")
	procShellNotifyIconW              = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW              = kernel32.NewProc("GetModuleHandleW")
	procGlobalLock                    = kernel32.NewProc("GlobalLock")
	procGlobalUnlock                  = kernel32.NewProc("GlobalUnlock")
	procGlobalAlloc                   = kernel32.NewProc("GlobalAlloc")
	procGlobalFree                    = kernel32.NewProc("GlobalFree")
	procGlobalSize                    = kernel32.NewProc("GlobalSize")
	procRtlMoveMemory                 = kernel32.NewProc("RtlMoveMemory")
	procCreateMutexW                  = kernel32.NewProc("CreateMutexW")
)

const (
	wmNull            = 0x0000
	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmCommand         = 0x0111
	wmMenuChar        = 0x0120
	wmHotkey          = 0x0312
	wmClipboardUpdate = 0x031D
	wmLButtonUp       = 0x0202
	wmRButtonUp       = 0x0205
	wmApp             = 0x8000
	wmTray            = wmApp + 1 // the tray icon's callback message
	wmUpdate          = wmApp + 2 // apply the tooltip and notifications queued from other goroutines

	nimAdd      = 0
	nimModify   = 1
	nimDelete   = 2
	nifMessage  = 0x01
	nifIcon     = 0x02
	nifTip      = 0x04
	nifInfo     = 0x10
	niifInfo    = 0x01
	niifWarning = 0x02

	mfString       = 0x0000
	mfGrayed       = 0x0001
	mfChecked      = 0x0008
	mfPopup        = 0x0010
	mfSeparator    = 0x0800
	tpmRightButton = 0x0002
	tpmNoNotify    = 0x0080
	tpmReturnCmd   = 0x0100

	modNoRepeat         = 0x4000
	idiApplication      = 32512
	smCxSmIcon          = 49
	bifReturnOnlyFsDirs = 0x0001
	bifNewDialogStyle   = 0x0040
	coinitApartment     = 0x2
	maxPath             = 260
	mbOK                = 0x0000
	mbYesNo             = 0x0004
	mbIconQuestion      = 0x0020
	mbIconInformation   = 0x0040
	mbDefButton2        = 0x0100
	mbSetForeground     = 0x10000
	mbTopmost           = 0x40000
	idYes               = 6
	hotkeyID            = 1
	menuHotkeyID        = 2
	errorAlreadyExists  = 183

	cfBitmap      = 2
	cfDIB         = 8
	cfUnicodeText = 13
	cfHDrop       = 15
	cfDIBV5       = 17
	gmemMoveable  = 0x0002
)

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	iconSm     uintptr
}

type point struct{ x, y int32 }

type msg struct {
	hwnd    uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
	private uint32
}

type guid struct {
	data1 uint32
	data2 uint16
	data3 uint16
	data4 [8]byte
}

// notifyIconData is NOTIFYICONDATAW (the full, Vista+ layout).
type notifyIconData struct {
	size            uint32
	wnd             uintptr
	id              uint32
	flags           uint32
	callbackMessage uint32
	icon            uintptr
	tip             [128]uint16
	state           uint32
	stateMask       uint32
	info            [256]uint16
	version         uint32
	infoTitle       [64]uint16
	infoFlags       uint32
	guidItem        guid
	balloonIcon     uintptr
}

// bitmapInfoHeader is BITMAPINFOHEADER (the color table that follows it in BITMAPINFO is not used for 32-bit pixels).
type bitmapInfoHeader struct {
	size          uint32
	width         int32
	height        int32
	planes        uint16
	bitCount      uint16
	compression   uint32
	sizeImage     uint32
	xPelsPerMeter int32
	yPelsPerMeter int32
	clrUsed       uint32
	clrImportant  uint32
}

// browseInfo is BROWSEINFOW.
type browseInfo struct {
	owner       uintptr
	root        uintptr
	displayName *uint16
	title       *uint16
	flags       uint32
	callback    uintptr
	lParam      uintptr
	image       int32
}

// iconInfo is ICONINFO.
type iconInfo struct {
	icon     int32
	xHotspot uint32
	yHotspot uint32
	mask     uintptr
	color    uintptr
}

// osVersionInfo is RTL_OSVERSIONINFOW.
type osVersionInfo struct {
	size     uint32
	major    uint32
	minor    uint32
	build    uint32
	platform uint32
	csd      [128]uint16
}

// Desktop is a running message loop with its window, hotkey, clipboard listener and tray icon.
type Desktop struct {
	opt Options
	// HotkeyErr says why a hotkey could not be registered (another program holds it); the rest keeps working.
	HotkeyErr error

	hwnd           uintptr
	taskbarCreated uint32
	done           chan struct{}
	mu             sync.Mutex
	tooltip        string
	iconState      IconState
	icon           uintptr // the tray icon being shown when it is ours (destroyed when replaced); loop's thread only
	iconShown      IconState
	menu           []MenuItem
	drawing        *menuBuild // the menu being shown (loop's thread only): WM_MEASUREITEM and WM_DRAWITEM draw from it
	notes          [][2]string
	writes         []textWrite
	trayAdded      bool
	closeOnce      sync.Once
}

var (
	current   *Desktop // the window procedure is a plain function: it finds its Desktop here (one per process)
	currentMu sync.Mutex
	wndProcCb = syscall.NewCallback(wndProc)
)

// Start creates the window on a dedicated OS thread and runs its message loop until Close. It returns once the window, the
// hotkey, the clipboard listener and the tray icon exist.
func Start(opt Options) (*Desktop, error) {
	currentMu.Lock()
	if current != nil {
		currentMu.Unlock()
		return nil, errors.New("the desktop loop is already running in this process")
	}
	d := &Desktop{opt: opt, tooltip: opt.Tooltip, iconState: opt.Icon, menu: append([]MenuItem(nil), opt.Menu...), done: make(chan struct{})}
	current = d
	currentMu.Unlock()

	ready := make(chan error, 1)
	go d.loop(ready)
	if err := <-ready; err != nil {
		currentMu.Lock()
		current = nil
		currentMu.Unlock()
		return nil, err
	}
	return d, nil
}

func (d *Desktop) loop(ready chan<- error) {
	runtime.LockOSThread() // a window belongs to the thread that created it: its messages arrive on that thread only
	defer runtime.UnlockOSThread()
	defer close(d.done)
	defer func() {
		currentMu.Lock()
		current = nil
		currentMu.Unlock()
	}()

	defer sharpThread()()
	allowDarkMenus()
	inst, _, _ := procGetModuleHandleW.Call(0)
	cls, _ := syscall.UTF16PtrFromString("gitsiDesktopWindow")
	wc := wndClassEx{wndProc: wndProcCb, instance: inst, className: cls}
	wc.size = uint32(unsafe.Sizeof(wc))
	// a class registered earlier in this process (Start after Close) is reused: ERROR_CLASS_ALREADY_EXISTS is not a failure
	procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
	title, _ := syscall.UTF16PtrFromString("gitsi")
	// A hidden top-level window (not a message-only one): only top-level windows receive the TaskbarCreated broadcast, which says
	// the tray must be filled again after Explorer restarts.
	hwnd, _, err := procCreateWindowExW.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(title)), 0, 0, 0, 0, 0, 0, 0, inst, 0)
	if hwnd == 0 {
		ready <- fmt.Errorf("could not create the desktop window: %v", err)
		return
	}
	d.hwnd = hwnd
	tc, _ := syscall.UTF16PtrFromString("TaskbarCreated")
	r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tc)))
	d.taskbarCreated = uint32(r)

	d.HotkeyErr = errors.Join(registerHotkey(hwnd, hotkeyID, d.opt.Hotkey, "clip.hotkey"),
		registerHotkey(hwnd, menuHotkeyID, d.opt.MenuHotkey, "watch.menu_hotkey"))
	if d.opt.Clipboard {
		if ok, _, err := procAddClipboardFormatListener.Call(hwnd); ok == 0 {
			procDestroyWindow.Call(hwnd)
			ready <- fmt.Errorf("could not listen to clipboard changes: %v", err)
			return
		}
	}
	if d.opt.Tray {
		if err := d.addTray(); err != nil {
			procDestroyWindow.Call(hwnd)
			ready <- err
			return
		}
	}
	ready <- nil

	runMessagePump(func(m *msg) int32 {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(m)), 0, 0, 0)
		return int32(r)
	}, func(m *msg) { procTranslateMessage.Call(uintptr(unsafe.Pointer(m))) }, func(m *msg) { procDispatchMessageW.Call(uintptr(unsafe.Pointer(m))) })
}

// registerHotkey asks Windows for a global hotkey ("" = none); key is the setting that changes it.
func registerHotkey(hwnd, id uintptr, hotkey, key string) error {
	if hotkey == "" {
		return nil
	}
	mods, vk, err := ParseHotkey(hotkey)
	if err != nil {
		return err
	}
	if ok, _, err := procRegisterHotKey.Call(hwnd, id, uintptr(mods|modNoRepeat), uintptr(vk)); ok == 0 {
		return fmt.Errorf("%s is already used by another program (%v): choose another one with gitsi config set %s <keys>", HotkeyLabel(hotkey), err, key)
	}
	return nil
}

func runMessagePump(get func(*msg) int32, translate, dispatch func(*msg)) {
	var m msg
	for get(&m) > 0 { // 0: WM_QUIT; -1: error
		translate(&m)
		dispatch(&m)
	}
}

func wndProc(hwnd, message, wParam, lParam uintptr) uintptr {
	currentMu.Lock()
	d := current
	currentMu.Unlock()
	if d == nil || d.hwnd != hwnd {
		r, _, _ := procDefWindowProcW.Call(hwnd, message, wParam, lParam)
		return r
	}
	return dispatchWindowMessage(d, message, wParam, lParam,
		func() uintptr { r, _, _ := procDefWindowProcW.Call(hwnd, message, wParam, lParam); return r },
		func() { procDestroyWindow.Call(hwnd) },
		func() { procPostQuitMessage.Call(0) },
		func() error { return d.addTray() })
}

// dispatchWindowMessage contains the per-window decisions separately from the Win32 callback so they can be exercised without
// creating a native window. The callbacks are the handful of OS effects that dispatch itself performs.
func dispatchWindowMessage(d *Desktop, message, wParam, lParam uintptr, defaultProc func() uintptr, destroy func(), quit func(), addTray func() error) uintptr {
	switch uint32(message) {
	case wmHotkey:
		switch {
		case wParam == hotkeyID && d.opt.OnHotkey != nil:
			d.opt.OnHotkey()
		case wParam == menuHotkeyID && d.drawing != nil: // the open menu runs its own message loop, which brings this one here
			endMenu()
		case wParam == menuHotkeyID:
			d.popup(true)
		}
		return 0
	case wmMenuChar:
		if d.drawing != nil {
			return d.drawing.menuChar(rune(wParam&0xffff), lParam)
		}
	case wmClipboardUpdate:
		if d.opt.OnClipboard != nil {
			d.opt.OnClipboard()
		}
		return 0
	case wmTray:
		switch uint32(lParam) {
		case wmRButtonUp, wmLButtonUp:
			d.popup(false)
		}
		return 0
	case wmUpdate:
		d.apply()
		return 0
	case wmMeasureItem:
		if m := *(**measureItem)(unsafe.Pointer(&lParam)); m.ctlType == odtMenu && d.drawing != nil {
			d.drawing.measure(m)
			return 1
		}
	case wmDrawItem:
		if di := *(**drawItem)(unsafe.Pointer(&lParam)); di.ctlType == odtMenu && d.drawing != nil {
			d.drawing.draw(di)
			return 1
		}
	case wmClose:
		d.teardown()
		destroy()
		return 0
	case wmDestroy:
		quit()
		return 0
	}
	if d.taskbarCreated != 0 && uint32(message) == d.taskbarCreated && d.opt.Tray {
		_ = addTray() // Explorer restarted: the icon must be added again
		return 0
	}
	return defaultProc()
}

func (d *Desktop) iconData() notifyIconData {
	var n notifyIconData
	n.size = uint32(unsafe.Sizeof(n))
	n.wnd = d.hwnd
	n.id = 1
	return n
}

func (d *Desktop) addTray() error {
	return d.installTray(func(n *notifyIconData) error {
		if err := shellNotifyIcon(nimAdd, n); err != nil {
			return fmt.Errorf("could not add the tray icon: %v", err)
		}
		return nil
	})
}

var shellNotifyIcon = func(command uintptr, n *notifyIconData) error {
	if ok, _, err := procShellNotifyIconW.Call(command, uintptr(unsafe.Pointer(n))); ok == 0 {
		return err
	}
	return nil
}

func (d *Desktop) installTray(add func(*notifyIconData) error) error {
	n := d.iconData()
	n.flags = nifMessage | nifIcon | nifTip
	n.callbackMessage = wmTray
	d.mu.Lock()
	copyUTF16(n.tip[:], d.tooltip)
	st := d.iconState
	d.mu.Unlock()
	n.icon = d.setIconHandle(st)
	if err := add(&n); err != nil {
		return err
	}
	d.trayAdded = true
	return nil
}

// apply runs on the loop's thread: the clipboard writes, the tooltip and the notifications other goroutines queued.
func (d *Desktop) apply() {
	d.mu.Lock()
	tip, notes, writes, st := d.tooltip, d.notes, d.writes, d.iconState
	d.notes, d.writes = nil, nil
	d.mu.Unlock()
	for _, w := range writes {
		w.done <- writeText(d.hwnd, w.text)
	}
	if !d.trayAdded {
		return
	}
	d.applyTray(tip, notes, st, func(n *notifyIconData) {
		_ = shellNotifyIcon(nimModify, n)
	})
}

func (d *Desktop) applyTray(tip string, notes [][2]string, st IconState, emit func(*notifyIconData)) {
	n := d.iconData()
	n.flags = nifTip
	copyUTF16(n.tip[:], tip)
	if st != d.iconShown || d.icon == 0 {
		n.flags |= nifIcon
		n.icon = d.setIconHandle(st)
	}
	emit(&n)
	for _, note := range notes {
		n := d.iconData()
		n.flags = nifInfo
		n.infoFlags = niifInfo
		if note[0] != "" && note[0][0] == '!' {
			n.infoFlags, note[0] = niifWarning, note[0][1:]
		}
		copyUTF16(n.infoTitle[:], note[0])
		copyUTF16(n.info[:], note[1])
		emit(&n)
	}
}

// popup shows the menu and runs what the user chooses. letters underlines the letter that chooses each entry.
func (d *Desktop) popup(letters bool) {
	d.mu.Lock()
	items := append([]MenuItem(nil), d.menu...)
	d.mu.Unlock()
	if len(items) == 0 {
		return
	}
	if d.opt.OnOpen != nil {
		go d.opt.OnOpen()
	}
	// The actions come from the very copy shown: a refresh while the menu is open cannot change what an entry does.
	d.mu.Lock()
	st := d.iconState
	d.mu.Unlock()
	b, menu := buildPopupMenu(st, items) // ids start at 1: 0 is "nothing chosen"
	b.letters = letters
	defer b.free() // fonts, brushes and bitmaps outlive the menu's window, not the menu
	d.drawing = b
	defer func() { d.drawing = nil }()
	if menu == 0 {
		return
	}
	defer destroyPopupMenu(menu) // it destroys the submenus attached to it too
	id := trackPopupMenu(d.hwnd, menu, b.actions)
	if action := popupAction(id, b.actions); action != nil {
		go action() // never on the loop's thread: an action may wait for the network or a dialog
	}
}

// These seams keep popup decisions testable without showing a native menu in the user's desktop session.
var (
	buildPopupMenu = func(st IconState, items []MenuItem) (*menuBuild, uintptr) {
		b := newMenuBuild(st, lightTheme(), pointerDPI())
		return b, b.build(items)
	}
	destroyPopupMenu = func(menu uintptr) { procDestroyMenu.Call(menu) }
	endMenu          = func() { procEndMenu.Call() }
	trackPopupMenu   = func(hwnd, menu uintptr, actions []func()) uintptr {
		var p point
		procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
		// Without the foreground the menu does not close when the user clicks elsewhere (a documented quirk of tray menus).
		procSetForegroundWindow.Call(hwnd)
		id, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd|tpmNoNotify, uintptr(p.x), uintptr(p.y), 0, hwnd, 0)
		procPostMessageW.Call(hwnd, wmNull, 0, 0)
		return id
	}
)

// sharpThread makes this thread's windows draw in the monitor's own pixels: without it, on a scaled display, Windows stretches what
// gitsi draws and it looks blurred. The caller holds the OS thread and runs the function returned to leave it as it was. Before Windows
// 10 1703 it changes nothing.
func sharpThread() func() {
	if procSetThreadDpiAwarenessContext.Find() != nil {
		return func() {}
	}
	const perMonitorV2 = ^uintptr(3) // -4
	old, _, _ := procSetThreadDpiAwarenessContext.Call(perMonitorV2)
	return func() {
		if old != 0 {
			procSetThreadDpiAwarenessContext.Call(old)
		}
	}
}

// pointerDPI is the scale of the monitor under the pointer, where the menu opens (96 = 100%).
func pointerDPI() int32 {
	var p point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	const nearest = 2
	mon, _, _ := procMonitorFromPoint.Call(uintptr(uint32(p.x))|uintptr(uint32(p.y))<<32, nearest) // a POINT travels in one register
	var x, y uint32
	if procGetDpiForMonitor.Find() != nil {
		return 96
	}
	if r, _, _ := procGetDpiForMonitor.Call(mon, 0, uintptr(unsafe.Pointer(&x)), uintptr(unsafe.Pointer(&y))); r != 0 || x == 0 {
		return 96
	}
	return int32(x)
}

func popupAction(id uintptr, actions []func()) func() {
	if id > 0 && int(id) < len(actions) {
		return actions[id]
	}
	return nil
}

// lightTheme reports whether applications use the light theme (the menu's glyphs then go dark). Unknown means dark: the menu
// follows the system's dark mode on the builds allowDarkMenus enables.
func lightTheme() bool {
	var k syscall.Handle
	p, _ := syscall.UTF16PtrFromString(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`)
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, p, 0, syscall.KEY_READ, &k) != nil {
		return false
	}
	defer syscall.RegCloseKey(k)
	return lightThemeValue(func() (uint32, error) {
		name, _ := syscall.UTF16PtrFromString("AppsUseLightTheme")
		var v, typ uint32
		n := uint32(4)
		err := syscall.RegQueryValueEx(k, name, nil, &typ, (*byte)(unsafe.Pointer(&v)), &n)
		return v, err
	})
}

func lightThemeValue(read func() (uint32, error)) bool {
	v, err := read()
	return err == nil && v != 0
}

// setIconHandle makes the icon for a state at the size the tray uses and keeps it as the one shown; the previous one is destroyed
// (the caller hands the new one to Shell_NotifyIcon right away). When drawing fails, the system's application icon stands in.
func (d *Desktop) setIconHandle(st IconState) uintptr {
	d.iconShown = st
	h := makeTrayIcon(st)
	if h == 0 {
		return applicationIcon()
	}
	if d.icon != 0 {
		procDestroyIcon.Call(d.icon)
	}
	d.icon = h
	return h
}

var makeTrayIcon = makeIcon

var applicationIcon = func() uintptr {
	h, _, _ := procLoadIconW.Call(0, idiApplication)
	return h
}

// makeIcon turns IconPixels into a 32-bit icon with alpha; 0 when Windows refuses.
func makeIcon(st IconState) uintptr {
	size := 16
	if r, _, _ := procGetSystemMetrics.Call(smCxSmIcon); int(r) > 0 {
		size = int(r)
	}
	px := IconPixels(size, st)
	bi := bitmapInfoHeader{width: int32(size), height: -int32(size), planes: 1, bitCount: 32} // negative height: rows top-down
	bi.size = uint32(unsafe.Sizeof(bi))
	var bits uintptr
	color, _, _ := procCreateDIBSection.Call(0, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if color == 0 || bits == 0 {
		return 0
	}
	defer procDeleteObject.Call(color)
	procRtlMoveMemory.Call(bits, uintptr(unsafe.Pointer(&px[0])), uintptr(len(px)))
	maskBits := make([]byte, ((size+15)/16)*2*size) // all zero: with 32-bit pixels the alpha decides, the mask only has to exist
	mask, _, _ := procCreateBitmap.Call(uintptr(size), uintptr(size), 1, 1, uintptr(unsafe.Pointer(&maskBits[0])))
	if mask == 0 {
		return 0
	}
	defer procDeleteObject.Call(mask)
	ii := iconInfo{icon: 1, mask: mask, color: color}
	h, _, _ := procCreateIconIndirect.Call(uintptr(unsafe.Pointer(&ii)))
	return h
}

// allowDarkMenus lets the tray menu follow Windows' dark mode. Windows offers that to applications only through uxtheme's unnamed
// exports 135 (SetPreferredAppMode) and 136 (FlushMenuThemes), stable since Windows 10 1903 (build 18362); on older builds those
// numbers are other functions, so nothing is called there and the menu stays light.
func allowDarkMenus() {
	allowDarkMenusWith(func() (uintptr, osVersionInfo) {
		vi := osVersionInfo{size: uint32(unsafe.Sizeof(osVersionInfo{}))}
		r, _, _ := procRtlGetVersion.Call(uintptr(unsafe.Pointer(&vi)))
		return r, vi
	}, func(name *uint16) uintptr {
		h, _, _ := procLoadLibraryW.Call(uintptr(unsafe.Pointer(name)))
		return h
	}, func(h, ordinal uintptr) uintptr {
		p, _, _ := procGetProcAddress.Call(h, ordinal)
		return p
	}, func(p uintptr, args ...uintptr) { syscall.SyscallN(p, args...) })
}

func allowDarkMenusWith(version func() (uintptr, osVersionInfo), load func(*uint16) uintptr, getProc func(uintptr, uintptr) uintptr, call func(uintptr, ...uintptr)) {
	r, vi := version()
	if r != 0 || vi.major < 10 || (vi.major == 10 && vi.build < 18362) {
		return
	}
	name, _ := syscall.UTF16PtrFromString("uxtheme.dll")
	h := load(name)
	if h == 0 {
		return
	}
	const allowDark = 1
	if p := getProc(h, 135); p != 0 {
		call(p, allowDark)
	}
	if p := getProc(h, 136); p != 0 {
		call(p)
	}
}

func (d *Desktop) teardown() {
	procUnregisterHotKey.Call(d.hwnd, hotkeyID) // one that is not registered only fails
	procUnregisterHotKey.Call(d.hwnd, menuHotkeyID)
	if d.opt.Clipboard {
		procRemoveClipboardFormatListener.Call(d.hwnd)
	}
	if d.trayAdded {
		n := d.iconData()
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&n)))
		d.trayAdded = false
	}
	if d.icon != 0 {
		procDestroyIcon.Call(d.icon)
		d.icon = 0
	}
}

// SetTooltip changes the tray icon's tooltip.
func (d *Desktop) SetTooltip(s string) {
	d.mu.Lock()
	d.tooltip = s
	d.mu.Unlock()
	procPostMessageW.Call(d.hwnd, wmUpdate, 0, 0)
}

// SetIcon changes the state the tray icon shows.
func (d *Desktop) SetIcon(st IconState) {
	d.mu.Lock()
	d.iconState = st
	d.mu.Unlock()
	procPostMessageW.Call(d.hwnd, wmUpdate, 0, 0)
}

// SetMenu replaces the tray menu (it is built each time it opens).
func (d *Desktop) SetMenu(items []MenuItem) {
	d.mu.Lock()
	d.menu = append([]MenuItem(nil), items...)
	d.mu.Unlock()
}

// Notify shows a tray notification. warning shows it with the warning icon.
func (d *Desktop) Notify(title, message string, warning bool) {
	if warning {
		title = "!" + title
	}
	d.mu.Lock()
	d.notes = append(d.notes, [2]string{title, message})
	d.mu.Unlock()
	procPostMessageW.Call(d.hwnd, wmUpdate, 0, 0)
}

// Done is closed when the message loop ends: after Close, or when the window is closed from outside (watch then stops too, instead
// of living on without its icon).
func (d *Desktop) Done() <-chan struct{} { return d.done }

// Close removes the icon, the hotkey and the listener, destroys the window and waits for the loop to end.
func (d *Desktop) Close() {
	d.closeOnce.Do(func() {
		procPostMessageW.Call(d.hwnd, wmClose, 0, 0)
		select {
		case <-d.done:
		case <-time.After(5 * time.Second):
		}
	})
}

func copyUTF16(dst []uint16, s string) {
	u, err := syscall.UTF16FromString(s)
	if err != nil {
		u = []uint16{0}
	}
	if len(u) > len(dst) {
		u = u[:len(dst)]
		u[len(u)-1] = 0
	}
	copy(dst, u)
}
