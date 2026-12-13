//go:build !windows

package desktop

import (
	"errors"
	"testing"
)

func TestDesktopUnavailableOutsideWindows(t *testing.T) {
	if d, err := Start(Options{}); d != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Start returned %v, %v", d, err)
	}
	var d Desktop
	d.SetTooltip("status")
	d.SetIcon(IconConnected)
	d.SetMenu([]MenuItem{})
	d.Message("title", "message")
	d.Notify("title", "message", false)
	if d.Confirm("title", "message") {
		t.Fatal("unsupported confirmation approved the action")
	}
	if folder, ok := d.PickFolder("choose"); folder != "" || ok {
		t.Fatalf("unsupported folder chooser returned %q, %v", folder, ok)
	}
	if d.Done() != nil {
		t.Fatal("unsupported desktop exposed an active lifecycle")
	}
	d.Close()
	if err := d.WriteText("text"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("WriteText returned %v", err)
	}
	if text, ok, err := ReadText(); text != "" || ok || err != nil {
		t.Fatalf("ReadText returned %q, %v, %v", text, ok, err)
	}
	if Seq() != 0 || Private() {
		t.Fatal("unsupported clipboard reported a native state")
	}
	release, err := Lock("test")
	if err != nil {
		t.Fatal(err)
	}
	release()
	var auto Autostart
	if err := auto.Set("gitsi"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("autostart Set returned %v", err)
	}
	if err := auto.Remove(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("autostart Remove returned %v", err)
	}
	if value, ok, err := auto.Get(); value != "" || ok || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("autostart Get returned %q, %v, %v", value, ok, err)
	}
}
