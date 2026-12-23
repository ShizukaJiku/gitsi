package clipboard

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	user32            = syscall.NewLazyDLL("user32.dll")
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	gdi32             = syscall.NewLazyDLL("gdi32.dll")
	dragQueryFile     = syscall.NewLazyDLL("shell32.dll").NewProc("DragQueryFileW")
	openClip          = user32.NewProc("OpenClipboard")
	closeClip         = user32.NewProc("CloseClipboard")
	emptyClip         = user32.NewProc("EmptyClipboard")
	getClip           = user32.NewProc("GetClipboardData")
	setClip           = user32.NewProc("SetClipboardData")
	registerClip      = user32.NewProc("RegisterClipboardFormatW")
	createClipWindow  = user32.NewProc("CreateWindowExW")
	destroyClipWindow = user32.NewProc("DestroyWindow")
	globalAlloc       = kernel32.NewProc("GlobalAlloc")
	globalFree        = kernel32.NewProc("GlobalFree")
	globalSize        = kernel32.NewProc("GlobalSize")
	globalLock        = kernel32.NewProc("GlobalLock")
	globalUnlock      = kernel32.NewProc("GlobalUnlock")
	copyMemory        = kernel32.NewProc("RtlMoveMemory")
	getDC             = user32.NewProc("GetDC")
	releaseDC         = user32.NewProc("ReleaseDC")
	getDIBits         = gdi32.NewProc("GetDIBits")
)

const (
	cfBitmap        = 2
	cfUnicodeText   = 13
	cfHDrop         = 15
	cfDIBV5         = 17
	maxBitmapPixels = 64 << 20
)

func winClipboard(ctx context.Context, write bool, action func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var window uintptr
	if write {
		class, _ := syscall.UTF16PtrFromString("STATIC")
		var err error
		window, err = createClipboardWindow(class)
		if window == 0 {
			return fmt.Errorf("create clipboard owner: %w", err)
		}
		defer destroyClipboardWindow(window)
	}
	for attempts := 0; ; attempts++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := openClipboard(window)
		if ok != 0 {
			break
		}
		if attempts == 99 { // over a second: another program may hold it for a while
			return fmt.Errorf("open clipboard: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer closeClipboard()
	return action()
}

func pngFormat() uintptr { return registeredFormat("PNG") }

// registeredFormat is the id of a named clipboard format (0 when it cannot be registered).
func registeredFormat(name string) uintptr {
	p, _ := syscall.UTF16PtrFromString(name)
	format, _, _ := registerClip.Call(uintptr(unsafe.Pointer(p)))
	return format
}

func clipBytes(format uintptr) ([]byte, error) {
	handle, _, _ := getClip.Call(format)
	if handle == 0 {
		return nil, nil
	}
	n, _, _ := globalSize.Call(handle)
	if n == 0 || n > 256<<20 {
		return nil, fmt.Errorf("unsupported clipboard data size: %d", n)
	}
	ptr, _, err := globalLock.Call(handle)
	if ptr == 0 {
		return nil, fmt.Errorf("read clipboard format %d: %w", format, err)
	}
	defer globalUnlock.Call(handle)
	data := make([]byte, n)
	copyMemory.Call(uintptr(unsafe.Pointer(&data[0])), ptr, n)
	return data, nil
}

func readSystemClipboard(ctx context.Context) (c Content, err error) {
	err = winClipboard(ctx, false, func() error {
		var readErr error
		c, readErr = readClipboardFormats(
			clipboardFiles,
			func() ([]byte, error) {
				if format := pngFormat(); format != 0 {
					return clipBytes(format)
				}
				return nil, nil
			},
			func() ([]byte, error) {
				if h, _, _ := getClip.Call(cfBitmap); h != 0 {
					return bitmapPNG(h)
				}
				return nil, nil
			},
			func() ([]byte, error) { return clipBytes(cfUnicodeText) },
		)
		return readErr
	})
	return c, err
}

func readClipboardFormats(files func() []string, pngBytes, bitmap, text func() ([]byte, error)) (Content, error) {
	if paths := files(); len(paths) != 0 {
		return Content{Kind: Files, Files: paths}, nil
	}
	raw, err := pngBytes()
	if err != nil {
		return Content{}, err
	}
	if data := clipboardPNG(raw); data != nil {
		return Content{Kind: Image, PNG: data}, nil
	}
	data, err := bitmap()
	if data != nil || err != nil {
		return Content{Kind: Image, PNG: data}, err
	}
	raw, err = text()
	if err != nil {
		return Content{}, err
	}
	if value := utf16Clipboard(raw); value != "" {
		return Content{Kind: Text, Text: value}, nil
	}
	return Content{}, ErrEmpty
}

func clipboardFiles() []string {
	handle := getClipboardHandle(cfHDrop)
	if handle == 0 {
		return nil
	}
	count := queryDroppedFile(handle, 0xffffffff, nil)
	var paths []string
	for i := uintptr(0); i < count; i++ {
		size := queryDroppedFile(handle, i, nil)
		if size == 0 || size >= 32768 {
			continue
		}
		path := make([]uint16, size+1)
		if n := queryDroppedFile(handle, i, path); n != 0 {
			paths = append(paths, syscall.UTF16ToString(path))
		}
	}
	return paths
}

var (
	createClipboardWindow = func(class *uint16) (uintptr, error) {
		window, _, err := createClipWindow.Call(0, uintptr(unsafe.Pointer(class)), 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
		return window, err
	}
	destroyClipboardWindow = func(window uintptr) { destroyClipWindow.Call(window) }
	openClipboard          = func(window uintptr) (uintptr, error) {
		ok, _, err := openClip.Call(window)
		return ok, err
	}
	closeClipboard = func() { closeClip.Call() }
	emptyClipboard = func() (uintptr, error) {
		ok, _, err := emptyClip.Call()
		return ok, err
	}
	getClipboardHandle = func(format uintptr) uintptr {
		handle, _, _ := getClip.Call(format)
		return handle
	}
	queryDroppedFile = func(handle, index uintptr, path []uint16) uintptr {
		var dst uintptr
		if len(path) > 0 {
			dst = uintptr(unsafe.Pointer(&path[0]))
		}
		count, _, _ := dragQueryFile.Call(handle, index, dst, uintptr(len(path)))
		return count
	}
	allocateGlobal = func(flags, size uintptr) (uintptr, error) {
		h, _, err := globalAlloc.Call(flags, size)
		return h, err
	}
	lockGlobal = func(handle uintptr) (uintptr, error) {
		p, _, err := globalLock.Call(handle)
		return p, err
	}
	unlockGlobal = func(handle uintptr) { globalUnlock.Call(handle) }
	freeGlobal   = func(handle uintptr) { globalFree.Call(handle) }
	moveMemory   = func(dst uintptr, data []byte) {
		copyMemory.Call(dst, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	}
	writeClip = func(format, handle uintptr) (uintptr, error) {
		ok, _, err := setClip.Call(format, handle)
		return ok, err
	}
	getDisplayContext = func(window uintptr) (uintptr, error) {
		dc, _, err := getDC.Call(window)
		return dc, err
	}
	releaseDisplayContext = func(window, dc uintptr) { releaseDC.Call(window, dc) }
	readDIBits            = func(dc, bitmap, start, rows uintptr, pixels, info []byte, usage uintptr) (uintptr, error) {
		var pixelsPtr, infoPtr uintptr
		if len(pixels) > 0 {
			pixelsPtr = uintptr(unsafe.Pointer(&pixels[0]))
		}
		if len(info) > 0 {
			infoPtr = uintptr(unsafe.Pointer(&info[0]))
		}
		got, _, err := getDIBits.Call(dc, bitmap, start, rows, pixelsPtr, infoPtr, usage)
		return got, err
	}
)

func clipboardPNG(raw []byte) []byte {
	if _, err := png.DecodeConfig(bytes.NewReader(raw)); err != nil {
		return nil
	}
	// GlobalSize includes heap padding. Stop at the PNG end marker.
	for i := 8; len(raw)-i >= 12; {
		size := int(binary.BigEndian.Uint32(raw[i:]))
		if size < 0 || size > len(raw)-i-12 {
			break
		}
		end := i + size + 12
		if size == 0 && string(raw[i+4:i+8]) == "IEND" {
			return raw[:end]
		}
		i = end
	}
	return nil
}

func utf16Clipboard(data []byte) string {
	words := make([]uint16, 0, len(data)/2)
	for i := 0; i+1 < len(data); i += 2 {
		word := binary.LittleEndian.Uint16(data[i:])
		if word == 0 {
			break
		}
		words = append(words, word)
	}
	return syscall.UTF16ToString(words)
}

func appendClipboardString(dst []byte, value string) ([]byte, error) {
	text, err := syscall.UTF16FromString(value)
	if err != nil {
		return nil, err
	}
	for _, word := range text {
		dst = binary.LittleEndian.AppendUint16(dst, word)
	}
	return dst, nil
}

func writeSystemClipboard(ctx context.Context, c Content) error {
	type formatData struct {
		format uintptr
		data   []byte
	}
	var items []formatData
	if c.Text != "" || (c.Kind == Text && len(c.PNG) == 0 && len(c.Files) == 0) {
		data, err := appendClipboardString(nil, c.Text)
		if err != nil {
			return err
		}
		items = append(items, formatData{cfUnicodeText, data})
	}
	if len(c.PNG) > 0 {
		dib, data, err := encodeBitmap(c.PNG)
		switch {
		case err == nil:
			if format := pngFormat(); format != 0 {
				items = append(items, formatData{format, data})
			}
			items = append(items, formatData{cfDIBV5, dib})
		case c.Text == "" && len(c.Files) == 0: // otherwise a damaged image does not keep the text or the files from being pasted
			return err
		}
	}
	if len(c.Files) > 0 {
		data, err := encodeClipboardFiles(c.Files)
		if err != nil {
			return err
		}
		items = append(items, formatData{cfHDrop, data})
	}
	if len(items) == 0 {
		return ErrEmpty
	}
	if c.Private { // the marks password managers set: out of clipboard history, cloud sync and monitors (gitsi's own auto mode)
		zero := []byte{0, 0, 0, 0}
		for _, name := range []string{"ExcludeClipboardContentFromMonitorProcessing", "CanIncludeInClipboardHistory", "CanUploadToCloudClipboard"} {
			if format := registeredFormat(name); format != 0 {
				items = append(items, formatData{format, zero})
			}
		}
	}
	return winClipboard(ctx, true, func() error {
		if ok, err := emptyClipboard(); ok == 0 {
			return fmt.Errorf("empty clipboard: %w", err)
		}
		for _, item := range items {
			if err := setClipboardBytes(item.format, item.data); err != nil {
				return err
			}
		}
		return nil
	})
}

func encodeClipboardFiles(paths []string) ([]byte, error) {
	const headerSize = 20
	data := make([]byte, headerSize)
	binary.LittleEndian.PutUint32(data, headerSize)
	binary.LittleEndian.PutUint32(data[16:], 1) // DROPFILES.fWide
	for _, path := range paths {
		if path == "" {
			return nil, fmt.Errorf("empty clipboard file path")
		}
		var err error
		data, err = appendClipboardString(data, path)
		if err != nil {
			return nil, err
		}
	}
	return append(data, 0, 0), nil
}
func setClipboardBytes(format uintptr, data []byte) error {
	size := uintptr(len(data))
	const moveable = 2
	h, err := allocateGlobal(moveable, size)
	if h == 0 {
		return fmt.Errorf("allocate clipboard memory: %w", err)
	}
	p, err := lockGlobal(h)
	if p != 0 {
		moveMemory(p, data)
		unlockGlobal(h)
		if ok, setErr := writeClip(format, h); ok != 0 {
			return nil
		} else {
			err = setErr
		}
	}
	freeGlobal(h)
	return fmt.Errorf("write clipboard format %d: %w", format, err)
}

func encodeBitmap(raw []byte) ([]byte, []byte, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	if !clipboardImageFits(cfg.Width, cfg.Height) {
		return nil, nil, fmt.Errorf("unsupported clipboard image dimensions: %dx%d", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	const v5Size = 124
	dib := make([]byte, v5Size+4*cfg.Width*cfg.Height)
	bitmapHeader(dib, v5Size, cfg.Width, -cfg.Height)
	binary.LittleEndian.PutUint32(dib[16:], 3) // BI_BITFIELDS
	for i, value := range []uint32{0x00ff0000, 0x0000ff00, 0x000000ff, 0xff000000, 0x73524742} {
		binary.LittleEndian.PutUint32(dib[40+4*i:], value)
	}
	for y := 0; y < cfg.Height; y++ {
		for x := 0; x < cfg.Width; x++ {
			c := color.NRGBAModel.Convert(img.At(img.Bounds().Min.X+x, img.Bounds().Min.Y+y)).(color.NRGBA)
			i := v5Size + 4*(y*cfg.Width+x)
			dib[i], dib[i+1], dib[i+2], dib[i+3] = c.B, c.G, c.R, c.A
		}
	}
	if format != "png" {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return nil, nil, err
		}
		raw = buf.Bytes()
	}
	return dib, raw, nil
}

func clipboardImageFits(w, h int) bool {
	return w > 0 && h > 0 && w <= maxBitmapPixels/h
}

func bitmapHeader(b []byte, size, w, h int) {
	binary.LittleEndian.PutUint32(b, uint32(size))
	binary.LittleEndian.PutUint32(b[4:], uint32(w))
	binary.LittleEndian.PutUint32(b[8:], uint32(h))
	binary.LittleEndian.PutUint16(b[12:], 1)
	binary.LittleEndian.PutUint16(b[14:], 32)
}

func bitmapPNG(bitmap uintptr) ([]byte, error) {
	dc, err := getDisplayContext(0)
	if dc == 0 {
		return nil, fmt.Errorf("open clipboard bitmap display context: %w", err)
	}
	defer releaseDisplayContext(0, dc)
	var info [40]byte
	binary.LittleEndian.PutUint32(info[:], uint32(len(info)))
	if ok, err := readDIBits(dc, bitmap, 0, 0, nil, info[:], 0); ok == 0 {
		return nil, fmt.Errorf("query clipboard bitmap: %w", err)
	}
	w := int(int32(binary.LittleEndian.Uint32(info[4:])))
	h := int(int32(binary.LittleEndian.Uint32(info[8:])))
	if !clipboardImageFits(w, h) {
		return nil, fmt.Errorf("unsupported clipboard bitmap dimensions: %dx%d", w, h)
	}
	clear(info[:])
	bitmapHeader(info[:], len(info), w, -h)
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	rows, err := readDIBits(dc, bitmap, 0, uintptr(h), img.Pix, info[:], 0)
	runtime.KeepAlive(img)
	if rows != uintptr(h) {
		return nil, fmt.Errorf("read clipboard bitmap: %w", err)
	}
	return bitmapPNGFromPixels(w, h, img.Pix)
}

// bitmapPNGFromPixels converts the BGRA bytes GetDIBits returns into the opaque RGBA image PNG encodes.
func bitmapPNGFromPixels(w, h int, bgra []byte) ([]byte, error) {
	if !clipboardImageFits(w, h) || len(bgra) != 4*w*h {
		return nil, fmt.Errorf("unsupported clipboard bitmap pixels: %dx%d (%d bytes)", w, h, len(bgra))
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	copy(img.Pix, bgra)
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+2], img.Pix[i+3] = img.Pix[i+2], img.Pix[i], 255
	}
	var buf bytes.Buffer
	err := png.Encode(&buf, img)
	return buf.Bytes(), err
}
