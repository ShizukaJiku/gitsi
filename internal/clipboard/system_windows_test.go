package clipboard

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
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
