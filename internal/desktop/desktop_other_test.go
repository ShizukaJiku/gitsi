//go:build !windows

package desktop

import (
	"errors"
	"testing"
)

func TestUnsupportedDesktopSurface(t *testing.T) {
	if d, err := Start(Options{}); d != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Start() = %v, %v", d, err)
	}
	d := &Desktop{}
	d.SetTooltip("test")
	d.SetIcon(IconHub)
	d.SetMenu([]MenuItem{{Label: "test"}})
	d.Notify("title", "message", true)
	if d.Confirm("title", "question") {
		t.Fatal("unsupported confirmation returned yes")
	}
	d.Message("title", "message")
	if path, ok := d.PickFolder("choose"); path != "" || ok {
		t.Fatalf("PickFolder() = %q, %v", path, ok)
	}
	if d.Done() != nil {
		t.Fatal("Done() returned a channel")
	}
	d.Close()
	if err := d.WriteText("text"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("WriteText() = %v", err)
	}
	if text, ok, err := ReadText(); text != "" || ok || err != nil {
		t.Fatalf("ReadText() = %q, %v, %v", text, ok, err)
	}
	if Seq() != 0 || Private() {
		t.Fatal("unsupported clipboard reported state")
	}
	release, err := Lock("test")
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := (Autostart{}).Set("test"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Set() = %v", err)
	}
	if err := (Autostart{}).Remove(); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Remove() = %v", err)
	}
	if _, ok, err := (Autostart{}).Get(); ok || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Get() = %v, %v", ok, err)
	}
}
