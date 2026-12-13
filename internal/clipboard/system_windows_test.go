package clipboard

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"slices"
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
	badChunk := bytes.Clone(data)
	binary.BigEndian.PutUint32(badChunk[8:12], ^uint32(0))
	if got := clipboardPNG(badChunk); got != nil {
		t.Fatal("a PNG chunk length outside the clipboard payload was accepted")
	}
	if got := clipboardPNG([]byte("not an image")); got != nil {
		t.Fatal("non-PNG clipboard bytes were accepted")
	}
	if _, _, err := encodeBitmap([]byte("invalid bitmap")); err == nil {
		t.Fatal("unsupported image data was accepted")
	}
}

func TestClipboardFileDropEncoderHandlesEmptyList(t *testing.T) {
	data, err := encodeClipboardFiles(nil)
	if err != nil || len(data) != 22 || binary.LittleEndian.Uint32(data) != 20 ||
		!bytes.Equal(data[20:], []byte{0, 0}) {
		t.Fatalf("empty DROPFILES payload = %x, %v", data, err)
	}
}

func TestBitmapPixelsBecomeOpaquePng(t *testing.T) {
	data, err := bitmapPNGFromPixels(1, 1, []byte{33, 22, 11, 44}) // BGRA from GetDIBits
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if got := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA); got != (color.NRGBA{R: 11, G: 22, B: 33, A: 255}) {
		t.Fatalf("decoded bitmap pixel = %+v", got)
	}
	for _, tc := range []struct {
		w, h int
		pix  []byte
	}{{0, 1, nil}, {1, 1, []byte{1, 2, 3}}} {
		if _, err := bitmapPNGFromPixels(tc.w, tc.h, tc.pix); err == nil {
			t.Errorf("invalid bitmap %dx%d with %d bytes accepted", tc.w, tc.h, len(tc.pix))
		}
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
	if err := Write(t.Context(), Content{Kind: Text, Text: "invalid\x00text"}); err == nil {
		t.Fatal("public clipboard writer accepted invalid text")
	}
}

func TestWindowsClipboardValidWritesHonorCanceledContextBeforeOpeningClipboard(t *testing.T) {
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	for _, content := range []Content{
		{Kind: Text, Text: "clipboard text"},
		{PNG: pngData.Bytes()},
		{Files: []string{`C:\clipboard.txt`}},
	} {
		t.Run(contentKindName(content), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := writeSystemClipboard(ctx, content); !errors.Is(err, context.Canceled) {
				t.Fatalf("write with canceled context returned %v", err)
			}
		})
	}
}

func contentKindName(c Content) string {
	switch {
	case len(c.PNG) > 0:
		return "image"
	case len(c.Files) > 0:
		return "files"
	default:
		return "text"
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

func TestReadClipboardFormatsPrefersFilesThenImagesThenText(t *testing.T) {
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	words, err := appendClipboardString(nil, "note")
	if err != nil {
		t.Fatal(err)
	}
	unavailable := errors.New("clipboard format unavailable")
	for _, tc := range []struct {
		name                       string
		files                      []string
		png, bitmap, text          []byte
		pngErr, bitmapErr, textErr error
		want                       Content
		wantErr                    error
		calls                      []string
	}{
		{name: "files win", files: []string{"file.txt"}, png: imageBytes.Bytes(), want: Content{Kind: Files, Files: []string{"file.txt"}}, calls: []string{"files"}},
		{name: "native PNG", png: imageBytes.Bytes(), want: Content{Kind: Image, PNG: imageBytes.Bytes()}, calls: []string{"files", "png"}},
		{name: "malformed PNG falls back to bitmap", png: []byte("invalid"), bitmap: imageBytes.Bytes(), want: Content{Kind: Image, PNG: imageBytes.Bytes()}, calls: []string{"files", "png", "bitmap"}},
		{name: "text fallback", text: words, want: Content{Kind: Text, Text: "note"}, calls: []string{"files", "png", "bitmap", "text"}},
		{name: "empty", wantErr: ErrEmpty, calls: []string{"files", "png", "bitmap", "text"}},
		{name: "PNG read error", pngErr: unavailable, wantErr: unavailable, calls: []string{"files", "png"}},
		{name: "bitmap read error", bitmapErr: unavailable, wantErr: unavailable, want: Content{Kind: Image}, calls: []string{"files", "png", "bitmap"}},
		{name: "text read error", textErr: unavailable, wantErr: unavailable, calls: []string{"files", "png", "bitmap", "text"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			source := func(name string, data []byte, err error) func() ([]byte, error) {
				return func() ([]byte, error) {
					calls = append(calls, name)
					return data, err
				}
			}
			got, err := readClipboardFormats(func() []string {
				calls = append(calls, "files")
				return tc.files
			}, source("png", tc.png, tc.pngErr), source("bitmap", tc.bitmap, tc.bitmapErr), source("text", tc.text, tc.textErr))
			if !errors.Is(err, tc.wantErr) || got.Kind != tc.want.Kind || got.Text != tc.want.Text ||
				!bytes.Equal(got.PNG, tc.want.PNG) || !slices.Equal(got.Files, tc.want.Files) {
				t.Fatalf("got %+v, error %v", got, err)
			}
			if !slices.Equal(calls, tc.calls) {
				t.Fatalf("called %v, want %v", calls, tc.calls)
			}
		})
	}
}
