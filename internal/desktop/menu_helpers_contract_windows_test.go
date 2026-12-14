package desktop

import (
	"reflect"
	"testing"
)

func TestMenuUTF16ZStopsAtNULAndEncodesUnicode(t *testing.T) {
	got := utf16z("A界\x00ignored")
	want := []uint16{'A', 0x754c, 0}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("utf16z = %#v, want %#v", got, want)
	}
	if got := utf16z(""); !reflect.DeepEqual(got, []uint16{0}) {
		t.Fatalf("utf16z empty = %#v, want terminator", got)
	}
}

func TestMenuGlyphAndSizeHelpers(t *testing.T) {
	b := &menuBuild{state: IconConnected, size: 16}
	if got := b.glyphBitmap(glyphCheck, 0, [3]uint8{1, 2, 3}); got != 0 {
		t.Fatalf("zero-size glyph bitmap = %d", got)
	}
	if got := b.glyphSize(MenuItem{Icon: GlyphLogo, Note: "title"}); got != 20 {
		t.Fatalf("title glyph size = %d, want 20", got)
	}
	if got := b.glyphSize(MenuItem{Icon: GlyphLogo}); got != 16 {
		t.Fatalf("ordinary glyph size = %d, want 16", got)
	}
	if got := b.glyphSize(MenuItem{Icon: glyphCheck, Note: "note"}); got != 16 {
		t.Fatalf("non-logo glyph size = %d, want 16", got)
	}

	bmp := b.glyphBitmap(glyphCheck, 16, [3]uint8{255, 255, 255})
	if bmp == 0 || len(b.bitmaps) != 1 || b.bitmaps[0] != bmp {
		t.Fatalf("glyph bitmap handle/list = %d/%v", bmp, b.bitmaps)
	}
	b.free()
	if len(b.bitmaps) != 0 {
		t.Fatalf("free retained bitmap handles: %v", b.bitmaps)
	}
}

func TestMenuBrushCachesAndRecreatesAfterFree(t *testing.T) {
	b := &menuBuild{}
	first := b.brush(colorref(1, 2, 3))
	if first == 0 {
		t.Fatal("CreateSolidBrush returned null")
	}
	if again := b.brush(colorref(1, 2, 3)); again != first {
		t.Fatalf("cached brush = %d, want %d", again, first)
	}
	other := b.brush(colorref(4, 5, 6))
	if other == 0 || other == first || len(b.brushes) != 2 {
		t.Fatalf("distinct brush = %d; handles = %#v", other, b.brushes)
	}
	b.free()
	if len(b.brushes) != 0 {
		t.Fatalf("free retained brushes: %#v", b.brushes)
	}
}

func TestMenuTextAndBadgeWidth(t *testing.T) {
	hdc, _, _ := procCreateCompatibleDC.Call(0)
	if hdc == 0 {
		t.Fatal("CreateCompatibleDC returned null")
	}
	defer procDeleteDC.Call(hdc)
	font, _, _ := procGetStockObject.Call(17) // DEFAULT_GUI_FONT
	if got := textWidth(hdc, font, ""); got != 0 {
		t.Fatalf("empty text width = %d, want 0", got)
	}
	if got := textWidth(hdc, font, "Gitsi"); got <= 0 {
		t.Fatalf("non-empty text width = %d", got)
	}
	b := &menuBuild{small: font}
	if got := b.badgeWidth(hdc, ""); got != badgeHeight {
		t.Fatalf("empty badge width = %d, want minimum %d", got, badgeHeight)
	}
	if got := b.badgeWidth(hdc, "123456789"); got <= badgeHeight {
		t.Fatalf("long badge width = %d, want wider than minimum", got)
	}
}
