package clipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestClipboardBitmapKeepsAlphaAndExcludesClipboardPadding(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 11, G: 22, B: 33, A: 44})
	var pngFile bytes.Buffer
	if err := png.Encode(&pngFile, img); err != nil {
		t.Fatal(err)
	}
	dib, pngData, err := encodeBitmap(pngFile.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	if height := int32(binary.LittleEndian.Uint32(dib[8:])); height != -1 {
		t.Fatalf("expected top-down bitmap, got height %d", height)
	}
	if got := dib[124:]; !bytes.Equal(got, []byte{33, 22, 11, 44}) {
		t.Fatalf("unexpected bitmap pixel %v", got)
	}
	padded := append(bytes.Clone(pngData), 99, 98, 97)
	if data := clipboardPNG(padded); !bytes.Equal(data, pngFile.Bytes()) {
		t.Fatal("bytes beyond the PNG end marker reached the payload")
	}
}

func TestWindowsClipboardUnicodeTextIgnoresDataAfterTerminator(t *testing.T) {
	const text = "caf\u00e9 \U0001f4cb"
	prefix := []byte{5, 6}
	data, err := appendClipboardString(prefix, text)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data[:2], prefix) || !bytes.Equal(data[len(data)-2:], []byte{0, 0}) {
		t.Fatalf("expected prefix and UTF-16 terminator in %x", data)
	}
	data = append(data, 'x', 0, 0xff)
	if got := utf16Clipboard(data[2:]); got != text {
		t.Fatalf("decoded %q, want %q", got, text)
	}
	if _, err := appendClipboardString(nil, "first\x00second"); err == nil {
		t.Fatal("embedded NUL was accepted")
	}
}

func TestWindowsClipboardConvertsJPEGAndRejectsTruncatedPNG(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 2, 3))
	var input bytes.Buffer
	if err := jpeg.Encode(&input, img, nil); err != nil {
		t.Fatal(err)
	}
	_, data, err := encodeBitmap(input.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 2 || cfg.Height != 3 {
		t.Fatalf("converted PNG configuration %+v, error %v", cfg, err)
	}
	if got := clipboardPNG(data[:len(data)-1]); got != nil {
		t.Fatal("a PNG missing the complete IEND chunk was accepted")
	}
	if _, _, err := encodeBitmap([]byte("invalid bitmap")); err == nil {
		t.Fatal("unsupported image data was accepted")
	}
}

func TestWindowsClipboardWriteRejectsInvalidContentBeforeOpeningClipboard(t *testing.T) {
	for _, content := range []Content{
		{Text: "invalid\x00text"},
		{PNG: []byte("invalid image")},
		{Files: []string{""}},
		{Files: []string{"invalid\x00file"}},
	} {
		if err := writeSystemClipboard(t.Context(), content); err == nil || errors.Is(err, ErrEmpty) {
			t.Fatalf("invalid content %+v returned %v", content, err)
		}
	}
	if err := writeSystemClipboard(t.Context(), Content{}); !errors.Is(err, ErrEmpty) {
		t.Fatalf("empty clipboard content returned %v", err)
	}
}

func TestClipboardFileDropUsesWidePathsAndDoubleTerminator(t *testing.T) {
	paths := []string{`C:\test folder\note.txt`, "C:\\pictures\\caf\u00e9-\U0001f4cb.png"}
	data, err := encodeClipboardFiles(paths)
	if err != nil {
		t.Fatal(err)
	}
	if offset := binary.LittleEndian.Uint32(data); offset != 20 {
		t.Fatalf("path list begins at %d", offset)
	}
	if wide := binary.LittleEndian.Uint32(data[16:]); wide != 1 {
		t.Fatalf("wide path flag %d", wide)
	}
	payload := data[20:]
	for _, want := range paths {
		if got := utf16Clipboard(payload); got != want {
			t.Fatalf("decoded path %q, expected %q", got, want)
		}
		terminated, err := appendClipboardString(nil, want)
		if err != nil {
			t.Fatal(err)
		}
		payload = payload[len(terminated):]
	}
	if !bytes.Equal(payload, []byte{0, 0}) {
		t.Fatalf("missing list terminator: %x", payload)
	}
}
