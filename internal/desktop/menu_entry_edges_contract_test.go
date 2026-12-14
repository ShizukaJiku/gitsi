//go:build windows

package desktop

import "testing"

func TestMenuEntryRejectsUnknownItemData(t *testing.T) {
	want := entry{it: MenuItem{Label: "status"}, label: "status"}
	b := &menuBuild{entries: []entry{want}}

	got, ok := b.entry(0)
	if !ok || got.label != want.label || got.it.Label != want.it.Label {
		t.Fatalf("entry(0) = %+v, %v; want %+v, true", got, ok, want)
	}
	for _, index := range []uintptr{1, 2} {
		if got, ok := b.entry(index); ok || got.label != "" || got.it.Label != "" || got.glyph != 0 {
			t.Errorf("entry(%d) = %+v, %v; want empty, false", index, got, ok)
		}
	}
}
