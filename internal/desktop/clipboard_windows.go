package desktop

import (
	"errors"
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

// textWrite is a text to put on the clipboard from the loop's thread, and where to say how it went.
type textWrite struct {
	text string
	done chan error
}

// WriteText puts a text on the clipboard directly, in a few milliseconds (starting PowerShell takes most of a second). It runs on
// the loop's thread, with the window as the clipboard's owner, as Windows asks of SetClipboardData.
func (d *Desktop) WriteText(s string) error {
	w := textWrite{text: s, done: make(chan error, 1)}
	d.mu.Lock()
	d.writes = append(d.writes, w)
	d.mu.Unlock()
	procPostMessageW.Call(d.hwnd, wmUpdate, 0, 0)
	select {
	case err := <-w.done:
		return err
	case <-d.done:
		return errors.New("the desktop loop ended")
	case <-time.After(5 * time.Second):
		return errors.New("the clipboard did not answer")
	}
}

func writeText(hwnd uintptr, s string) error {
	return writeTextWith(hwnd, s, writeTextCalls)
}

type writeTextOperations struct {
	open   func(uintptr) bool
	close  func()
	empty  func()
	alloc  func(uintptr) (uintptr, error)
	lock   func(uintptr) uintptr
	free   func(uintptr)
	copy   func(uintptr, []uint16)
	unlock func(uintptr)
	set    func(uintptr, uintptr) (uintptr, error)
}

var writeTextCalls = writeTextOperations{
	open:  openClipboard,
	close: func() { procCloseClipboard.Call() },
	empty: func() { procEmptyClipboard.Call() },
	alloc: func(size uintptr) (uintptr, error) {
		h, _, err := procGlobalAlloc.Call(gmemMoveable, size)
		return h, err
	},
	lock: func(h uintptr) uintptr { p, _, _ := procGlobalLock.Call(h); return p },
	free: func(h uintptr) { procGlobalFree.Call(h) },
	copy: func(dst uintptr, src []uint16) {
		procRtlMoveMemory.Call(dst, uintptr(unsafe.Pointer(&src[0])), uintptr(len(src)*2))
	},
	unlock: func(h uintptr) { procGlobalUnlock.Call(h) },
	set: func(format, h uintptr) (uintptr, error) {
		r, _, err := procSetClipboardData.Call(format, h)
		return r, err
	},
}

func writeTextWith(hwnd uintptr, s string, ops writeTextOperations) error {
	u, err := syscall.UTF16FromString(s)
	if err != nil {
		return err
	}
	if !ops.open(hwnd) {
		return errors.New("another program has the clipboard open")
	}
	defer ops.close()
	ops.empty()
	size := uintptr(len(u) * 2)
	h, aerr := ops.alloc(size)
	if h == 0 {
		return fmt.Errorf("could not allocate the clipboard text: %v", aerr)
	}
	p := ops.lock(h)
	if p == 0 {
		ops.free(h)
		return errors.New("could not lock the clipboard text")
	}
	ops.copy(p, u)
	ops.unlock(h)
	if r, serr := ops.set(cfUnicodeText, h); r == 0 {
		ops.free(h) // on success the system owns the memory; on failure it is still ours
		return fmt.Errorf("could not set the clipboard text: %v", serr)
	}
	return nil
}

// ReadText returns the clipboard's text directly when text is what it holds. ok is false when it holds files or an image (they
// take precedence, as in the full reader) or nothing readable: then the full clipboard reader decides.
func ReadText() (text string, ok bool, err error) {
	return readTextWith(readTextCalls)
}

type readTextOperations struct {
	hasDirectText func() bool
	open          func() bool
	close         func()
	get           func(uintptr) uintptr
	size          func(uintptr) uintptr
	lock          func(uintptr) uintptr
	unlock        func(uintptr)
	copy          func([]uint16, uintptr, uintptr)
}

var readTextCalls = readTextOperations{
	hasDirectText: func() bool {
		return clipboardHasDirectText(clipboardHasFormat, func() bool { return available("PNG") != 0 })
	},
	open:   func() bool { return openClipboard(0) },
	close:  func() { procCloseClipboard.Call() },
	get:    func(format uintptr) uintptr { h, _, _ := procGetClipboardData.Call(format); return h },
	size:   func(h uintptr) uintptr { n, _, _ := procGlobalSize.Call(h); return n },
	lock:   func(h uintptr) uintptr { p, _, _ := procGlobalLock.Call(h); return p },
	unlock: func(h uintptr) { procGlobalUnlock.Call(h) },
	copy: func(dst []uint16, src, size uintptr) {
		procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&dst[0])), src, size)
	},
}

func readTextWith(ops readTextOperations) (text string, ok bool, err error) {
	if !ops.hasDirectText() {
		return "", false, nil
	}
	if !ops.open() {
		return "", false, nil
	}
	defer ops.close()
	h := ops.get(cfUnicodeText)
	if h == 0 {
		return "", false, nil
	}
	size := ops.size(h)
	if size < 2 {
		return "", false, nil
	}
	p := ops.lock(h)
	if p == 0 {
		return "", false, nil
	}
	defer ops.unlock(h)
	buf := make([]uint16, size/2)
	ops.copy(buf, p, size/2*2)
	return syscall.UTF16ToString(buf), true, nil
}

func clipboardHasFormat(format uintptr) bool {
	available, _, _ := procIsClipboardFormatAvailable.Call(format)
	return available != 0
}

func clipboardHasDirectText(hasFormat func(uintptr) bool, hasPNG func() bool) bool {
	for _, f := range []uintptr{cfHDrop, cfBitmap, cfDIB, cfDIBV5} {
		if hasFormat(f) {
			return false
		}
	}
	return !hasPNG() && hasFormat(cfUnicodeText)
}

// openClipboard opens the clipboard, retrying briefly: another program may hold it for an instant.
func openClipboard(hwnd uintptr) bool {
	return openClipboardWith(hwnd, openClipboardNative, func() { time.Sleep(10 * time.Millisecond) })
}

var openClipboardNative = func(hwnd uintptr) bool {
	ok, _, _ := procOpenClipboard.Call(hwnd)
	return ok != 0
}

func openClipboardWith(hwnd uintptr, open func(uintptr) bool, wait func()) bool {
	for i := 0; i < 20; i++ {
		if open(hwnd) {
			return true
		}
		wait()
	}
	return false
}

// Seq returns the clipboard's change counter: it grows with every change, whoever makes it.
func Seq() uint32 {
	return clipboardSequenceNumber()
}

var clipboardSequenceNumber = func() uint32 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(r)
}

// Private reports whether what is on the clipboard is marked as not to be monitored or kept: the formats password managers set
// (ExcludeClipboardContentFromMonitorProcessing, or CanIncludeInClipboardHistory / CanUploadToCloudClipboard set to 0), which
// Windows' own clipboard history honors.
func Private() bool {
	return clipboardPrivate(privateFormatAvailable, privateDWORDFormat)
}

var (
	privateFormatAvailable = available
	privateDWORDFormat     = dwordFormat
)

func clipboardPrivate(format func(string) uintptr, readDWORD func(uintptr) (uint32, bool)) bool {
	if format("ExcludeClipboardContentFromMonitorProcessing") != 0 {
		return true
	}
	for _, name := range []string{"CanIncludeInClipboardHistory", "CanUploadToCloudClipboard"} {
		if f := format(name); f != 0 {
			if v, ok := readDWORD(f); ok && v == 0 {
				return true
			}
		}
	}
	return false
}

// available returns the format's id when the clipboard holds it, 0 otherwise.
func available(name string) uintptr {
	return availableWith(name, registerClipboardFormat, clipboardHasFormat)
}

func registerClipboardFormat(name string) uintptr {
	p, _ := syscall.UTF16PtrFromString(name)
	f, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(p)))
	return f
}

func availableWith(name string, register func(string) uintptr, isAvailable func(uintptr) bool) uintptr {
	f := register(name)
	if f == 0 || !isAvailable(f) {
		return 0
	}
	return f
}

// dwordFormat reads a format that holds a DWORD. Another program may have the clipboard open for an instant: it retries briefly.
var (
	openDWORDClipboard    = func() bool { return openClipboard(0) }
	closeDWORDClipboard   = func() { procCloseClipboard.Call() }
	getDWORDClipboardData = func(format uintptr) uintptr {
		h, _, _ := procGetClipboardData.Call(format)
		return h
	}
	lockDWORDClipboardMemory = func(handle uintptr) uintptr {
		p, _, _ := procGlobalLock.Call(handle)
		return p
	}
	unlockDWORDClipboardMemory = func(handle uintptr) { procGlobalUnlock.Call(handle) }
	readDWORDClipboardValue    = func(p uintptr) uint32 {
		var v uint32
		procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&v)), p, 4)
		return v
	}
)

func dwordFormat(f uintptr) (uint32, bool) {
	if !openDWORDClipboard() {
		return 0, false
	}
	defer closeDWORDClipboard()
	h := getDWORDClipboardData(f)
	if h == 0 {
		return 0, false
	}
	p := lockDWORDClipboardMemory(h)
	if p == 0 {
		return 0, false
	}
	defer unlockDWORDClipboardMemory(h)
	return readDWORDClipboardValue(p), true
}
