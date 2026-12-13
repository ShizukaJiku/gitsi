//go:build windows

package clipboard

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func restoreWindowsClipboardCalls(t *testing.T) {
	t.Helper()
	old := []any{getClipboardHandle, queryDroppedFile, allocateGlobal, lockGlobal, unlockGlobal, freeGlobal, moveMemory, writeClip, getDisplayContext, releaseDisplayContext, readDIBits}
	t.Cleanup(func() {
		getClipboardHandle = old[0].(func(uintptr) uintptr)
		queryDroppedFile = old[1].(func(uintptr, uintptr, []uint16) uintptr)
		allocateGlobal = old[2].(func(uintptr, uintptr) (uintptr, error))
		lockGlobal = old[3].(func(uintptr) (uintptr, error))
		unlockGlobal = old[4].(func(uintptr))
		freeGlobal = old[5].(func(uintptr))
		moveMemory = old[6].(func(uintptr, []byte))
		writeClip = old[7].(func(uintptr, uintptr) (uintptr, error))
		getDisplayContext = old[8].(func(uintptr) (uintptr, error))
		releaseDisplayContext = old[9].(func(uintptr, uintptr))
		readDIBits = old[10].(func(uintptr, uintptr, uintptr, uintptr, []byte, []byte, uintptr) (uintptr, error))
	})
}

func TestClipboardFilesUsesWideDropPathsAndSkipsInvalidEntries(t *testing.T) {
	restoreWindowsClipboardCalls(t)
	getClipboardHandle = func(format uintptr) uintptr {
		if format != cfHDrop {
			t.Fatalf("requested clipboard format = %d", format)
		}
		return 7
	}
	path := []uint16{'C', ':', '\\', 'x'}
	queryDroppedFile = func(handle, index uintptr, dst []uint16) uintptr {
		if handle != 7 {
			t.Fatalf("drop handle = %d", handle)
		}
		if index == 0xffffffff {
			return 3
		}
		switch index {
		case 0:
			if dst == nil {
				return uintptr(len(path))
			}
			copy(dst, path)
			return uintptr(len(path))
		case 1:
			return 0
		case 2:
			return 32768
		default:
			return 0
		}
	}
	if got := clipboardFiles(); len(got) != 1 || got[0] != `C:\x` {
		t.Fatalf("clipboard files = %#v", got)
	}
	getClipboardHandle = func(uintptr) uintptr { return 0 }
	if got := clipboardFiles(); got != nil {
		t.Fatalf("missing drop handle returned %#v", got)
	}
}

func TestSetClipboardBytesHandlesWin32AllocationAndWriteResults(t *testing.T) {
	restoreWindowsClipboardCalls(t)
	payload := []byte{4, 5, 6}
	var allocated, locked, unlocked, freed bool
	var memory []byte
	allocateGlobal = func(flags, size uintptr) (uintptr, error) {
		if flags != 2 || size != uintptr(len(payload)) {
			t.Fatalf("allocation request flags=%d size=%d", flags, size)
		}
		allocated = true
		return 9, nil
	}
	lockGlobal = func(handle uintptr) (uintptr, error) {
		if handle != 9 {
			t.Fatalf("locked handle = %d", handle)
		}
		locked = true
		memory = make([]byte, len(payload))
		return 9, nil
	}
	unlockGlobal = func(uintptr) { unlocked = true }
	freeGlobal = func(uintptr) { freed = true }
	moveMemory = func(uintptr, []byte) {
		memory = append(memory[:0], payload...)
	}
	writeClip = func(format, handle uintptr) (uintptr, error) {
		if format != 23 || handle != 9 {
			t.Fatalf("clipboard write format=%d handle=%d", format, handle)
		}
		return 1, nil
	}
	if err := setClipboardBytes(23, payload); err != nil {
		t.Fatal(err)
	}
	if !allocated || !locked || !unlocked || freed || !bytes.Equal(memory, payload) {
		t.Fatalf("successful write state allocated=%v locked=%v unlocked=%v freed=%v data=%v", allocated, locked, unlocked, freed, memory)
	}

	winErr := errors.New("win32 failed")
	allocated, locked, unlocked, freed = false, false, false, false
	allocationAttempted := false
	allocateGlobal = func(uintptr, uintptr) (uintptr, error) { allocationAttempted = true; return 0, winErr }
	if err := setClipboardBytes(23, payload); !errors.Is(err, winErr) {
		t.Fatalf("allocation error = %v", err)
	}
	if !allocationAttempted || locked || unlocked || freed {
		t.Fatalf("allocation failure state attempted=%v locked=%v unlocked=%v freed=%v", allocationAttempted, locked, unlocked, freed)
	}

	allocated, locked, unlocked, freed = false, false, false, false
	allocateGlobal = func(uintptr, uintptr) (uintptr, error) { allocated = true; return 9, nil }
	lockGlobal = func(uintptr) (uintptr, error) { locked = true; return 0, winErr }
	if err := setClipboardBytes(23, payload); !errors.Is(err, winErr) {
		t.Fatalf("lock error = %v", err)
	}
	if !allocated || !locked || unlocked || !freed {
		t.Fatalf("lock failure state allocated=%v locked=%v unlocked=%v freed=%v", allocated, locked, unlocked, freed)
	}

	allocated, locked, unlocked, freed = false, false, false, false
	lockGlobal = func(uintptr) (uintptr, error) {
		locked = true
		memory = make([]byte, len(payload))
		return 9, nil
	}
	writeClip = func(uintptr, uintptr) (uintptr, error) { return 0, winErr }
	if err := setClipboardBytes(23, payload); !errors.Is(err, winErr) {
		t.Fatalf("SetClipboardData error = %v", err)
	}
	if !locked || !unlocked || !freed || !bytes.Equal(memory, payload) {
		t.Fatalf("write failure state locked=%v unlocked=%v freed=%v data=%v", locked, unlocked, freed, memory)
	}
}

func TestBitmapPNGReadsDIBThroughPrivateWin32Seam(t *testing.T) {
	restoreWindowsClipboardCalls(t)
	var released bool
	getDisplayContext = func(window uintptr) (uintptr, error) {
		if window != 0 {
			t.Fatalf("display context window = %d", window)
		}
		return 5, nil
	}
	releaseDisplayContext = func(window, dc uintptr) { released = window == 0 && dc == 5 }
	readDIBits = func(dc, bitmap, start, rows uintptr, pixels, info []byte, usage uintptr) (uintptr, error) {
		if dc != 5 || bitmap != 8 || start != 0 || usage != 0 {
			t.Fatalf("GetDIBits args: dc=%d bitmap=%d start=%d usage=%d", dc, bitmap, start, usage)
		}
		if rows == 0 {
			binary.LittleEndian.PutUint32(info[4:], 1)
			binary.LittleEndian.PutUint32(info[8:], 1)
			return 1, nil
		}
		if rows != 1 {
			t.Fatalf("requested rows = %d", rows)
		}
		copy(pixels, []byte{33, 22, 11, 44})
		return 1, nil
	}
	data, err := bitmapPNG(8)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if got := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA); got != (color.NRGBA{R: 11, G: 22, B: 33, A: 255}) {
		t.Fatalf("decoded DIB pixel = %+v", got)
	}
	if !released {
		t.Fatal("display context was not released")
	}
}

func TestBitmapPNGReportsWin32FailuresWithoutRealClipboard(t *testing.T) {
	winErr := errors.New("win32 failed")
	t.Run("display context", func(t *testing.T) {
		restoreWindowsClipboardCalls(t)
		getDisplayContext = func(uintptr) (uintptr, error) { return 0, winErr }
		if _, err := bitmapPNG(1); !errors.Is(err, winErr) {
			t.Fatalf("bitmap error = %v", err)
		}
	})
	t.Run("query", func(t *testing.T) {
		restoreWindowsClipboardCalls(t)
		getDisplayContext = func(uintptr) (uintptr, error) { return 5, nil }
		readDIBits = func(uintptr, uintptr, uintptr, uintptr, []byte, []byte, uintptr) (uintptr, error) { return 0, winErr }
		if _, err := bitmapPNG(1); !errors.Is(err, winErr) {
			t.Fatalf("bitmap error = %v", err)
		}
	})
	t.Run("invalid dimensions", func(t *testing.T) {
		restoreWindowsClipboardCalls(t)
		getDisplayContext = func(uintptr) (uintptr, error) { return 5, nil }
		readDIBits = func(_ uintptr, _, _, rows uintptr, _, info []byte, _ uintptr) (uintptr, error) {
			if rows == 0 {
				binary.LittleEndian.PutUint32(info[4:], 0)
				binary.LittleEndian.PutUint32(info[8:], 1)
				return 1, nil
			}
			return rows, nil
		}
		if _, err := bitmapPNG(1); err == nil {
			t.Fatal("invalid dimensions accepted")
		}
	})
	t.Run("read rows", func(t *testing.T) {
		restoreWindowsClipboardCalls(t)
		getDisplayContext = func(uintptr) (uintptr, error) { return 5, nil }
		readDIBits = func(_ uintptr, _, _, rows uintptr, _, info []byte, _ uintptr) (uintptr, error) {
			if rows == 0 {
				binary.LittleEndian.PutUint32(info[4:], 1)
				binary.LittleEndian.PutUint32(info[8:], 1)
				return 1, nil
			}
			return 0, winErr
		}
		if _, err := bitmapPNG(1); !errors.Is(err, winErr) {
			t.Fatalf("bitmap error = %v", err)
		}
	})
}

func TestClipboardImageFitLimit(t *testing.T) {
	for _, tc := range []struct {
		w, h int
		want bool
	}{{1, 1, true}, {maxBitmapPixels, 1, true}, {maxBitmapPixels + 1, 1, false}, {1, maxBitmapPixels + 1, false}, {1, 0, false}, {0, 1, false}} {
		if got := clipboardImageFits(tc.w, tc.h); got != tc.want {
			t.Errorf("clipboardImageFits(%d, %d) = %v, want %v", tc.w, tc.h, got, tc.want)
		}
	}
}

func TestEncodeBitmapRejectsOversizedAndTruncatedImages(t *testing.T) {
	var valid bytes.Buffer
	if err := png.Encode(&valid, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	oversized := bytes.Clone(valid.Bytes())
	binary.BigEndian.PutUint32(oversized[16:20], uint32(maxBitmapPixels+1))
	binary.BigEndian.PutUint32(oversized[29:33], crc32.ChecksumIEEE(oversized[12:29]))
	if _, _, err := encodeBitmap(oversized); err == nil {
		t.Fatal("oversized image dimensions were accepted")
	}

	// DecodeConfig can read the PNG header even when image data is truncated.
	truncated := valid.Bytes()[:33]
	if _, _, err := encodeBitmap(truncated); err == nil {
		t.Fatal("image with a valid header and truncated pixels was accepted")
	}
}
