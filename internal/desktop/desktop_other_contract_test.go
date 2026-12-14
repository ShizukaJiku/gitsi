//go:build !windows

package desktop

import (
	"errors"
	"testing"
)

func TestUnsupportedDesktopSurfaceContracts(t *testing.T) {
	if _, err := Start(Options{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Start error = %v", err)
	}
	d := &Desktop{}
	d.SetTooltip("tip")
	d.SetIcon(IconConnected)
	d.Message("title", "body")
	d.SetMenu([]MenuItem{{Label: "entry"}})
	d.Notify("title", "body", true)
	d.Close()
	if d.Confirm("title", "question") {
		t.Fatal("unsupported confirmation must default to no")
	}
	if path, ok := d.PickFolder("choose"); ok || path != "" {
		t.Fatalf("PickFolder = %q, %v", path, ok)
	}
	if d.Done() != nil {
		t.Fatal("unsupported desktop has no completion channel")
	}
	if !errors.Is(d.WriteText("text"), ErrUnsupported) {
		t.Fatal("WriteText must report unsupported")
	}
	if text, ok, err := ReadText(); text != "" || ok || err != nil {
		t.Fatalf("ReadText = %q, %v, %v", text, ok, err)
	}
	if Seq() != 0 || Private() {
		t.Fatal("unsupported clipboard must have no sequence or private marker")
	}
	release, err := Lock("ignored")
	if err != nil || release == nil {
		t.Fatalf("Lock returned a nil release function or error: %v", err)
	}
	release()
	a := Autostart{}
	if !errors.Is(a.Set("command"), ErrUnsupported) || !errors.Is(a.Remove(), ErrUnsupported) {
		t.Fatal("autostart mutations must report unsupported")
	}
	if command, ok, err := a.Get(); command != "" || ok || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("Get = %q, %v, %v", command, ok, err)
	}
}
