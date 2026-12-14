//go:build windows

package desktop

import (
	"syscall"
	"testing"
	"unsafe"
)

func TestLightThemeMatchesCurrentUserPreference(t *testing.T) {
	path, _ := syscall.UTF16PtrFromString(`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`)
	var key syscall.Handle
	want := false
	if syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, path, 0, syscall.KEY_READ, &key) == nil {
		defer syscall.RegCloseKey(key)
		want = lightThemeValue(func() (uint32, error) {
			name, _ := syscall.UTF16PtrFromString("AppsUseLightTheme")
			var value, kind uint32
			size := uint32(4)
			err := syscall.RegQueryValueEx(key, name, nil, &kind, (*byte)(unsafe.Pointer(&value)), &size)
			return value, err
		})
	}
	if got := lightTheme(); got != want {
		t.Fatalf("lightTheme() = %v, current user preference = %v", got, want)
	}
}
