package desktop

import (
	"runtime"
	"syscall"
	"unsafe"
)

// Confirm asks a yes/no question in a dialog of its own and waits for the answer. No is the default button, so a stray Enter does
// not agree. It blocks: call it from a menu action, never from the loop.
func (d *Desktop) Confirm(title, text string) bool {
	return showMessageBox(title, text, mbYesNo|mbIconQuestion|mbDefButton2) == idYes
}

// Message shows a text in a dialog of its own and waits until it is closed. Like Confirm, it blocks.
func (d *Desktop) Message(title, text string) {
	showMessageBox(title, text, mbOK|mbIconInformation)
}

// showMessageBox is the private seam for the synchronous Win32 dialog calls.
var showMessageBox = messageBox

var messageBoxNativeCall = func(title, text *uint16, flags uintptr) uintptr {
	r, _, _ := procMessageBoxW.Call(0, uintptr(unsafe.Pointer(text)), uintptr(unsafe.Pointer(title)), flags)
	return r
}

func messageBox(title, text string, flags uintptr) uintptr {
	runtime.LockOSThread() // the dialog runs its own message loop on this thread
	defer runtime.UnlockOSThread()
	defer sharpThread()()
	return messageBoxWith(title, text, flags, messageBoxNativeCall)
}

func messageBoxWith(title, text string, flags uintptr, call func(title, text *uint16, flags uintptr) uintptr) uintptr {
	t, _ := syscall.UTF16PtrFromString(title)
	m, _ := syscall.UTF16PtrFromString(text)
	return call(t, m, flags|mbSetForeground|mbTopmost)
}

// PickFolder asks for a folder in the system's dialog and waits for it. ok is false when the user cancels. Like Confirm, it
// blocks: call it from a menu action.
func (d *Desktop) PickFolder(title string) (string, bool) {
	return pickFolderDialog(title)
}

// pickFolderDialog keeps the COM and shell dialog interaction behind a seam so the Desktop surface can be tested headlessly.
var pickFolderDialog = func(title string) (string, bool) {
	runtime.LockOSThread() // the dialog and COM belong to this thread
	defer runtime.UnlockOSThread()
	if r, _, _ := procCoInitializeEx.Call(0, coinitApartment); int32(r) >= 0 {
		defer procCoUninitialize.Call() // only when this call initialized it (S_OK or S_FALSE)
	}
	t, _ := syscall.UTF16PtrFromString(title)
	var name [maxPath]uint16
	bi := browseInfo{title: t, displayName: &name[0], flags: bifReturnOnlyFsDirs | bifNewDialogStyle}
	pidl, _, _ := procSHBrowseForFolderW.Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return "", false
	}
	defer procCoTaskMemFree.Call(pidl)
	var path [maxPath]uint16
	if r, _, _ := procSHGetPathFromIDListW.Call(pidl, uintptr(unsafe.Pointer(&path[0]))); r == 0 {
		return "", false // a place that is not a folder on disk (a library, "This PC")
	}
	return syscall.UTF16ToString(path[:]), true
}
