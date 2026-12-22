// Package clipboard exchanges text, images and files through the local desktop.
package clipboard

import (
	"context"
	"errors"
)

// Kind is what the clipboard holds.
type Kind int

const (
	None  Kind = iota // empty or an unsupported format
	Image             // image, delivered as PNG
	Text              // UTF-8 text
	Files             // files or folders copied in Explorer (their paths)
)

// Content is the clipboard's content. Reading fills it according to Kind; writing sets every present format at once (e.g. an
// image as an image AND as a file, so it pastes both into a chat and into Explorer).
type Content struct {
	Kind  Kind
	PNG   []byte   // image bytes
	Text  string   // text
	Files []string // paths of files or folders, as when copied in Explorer
	// Private writes it marked the way password managers mark what they copy: out of clipboard history, cloud sync and
	// clipboard monitors.
	Private bool
}

// Reader reads the clipboard. It is injected so tests run without Windows or a real clipboard.
type Reader func(ctx context.Context) (Content, error)

// Writer writes to the clipboard (replacing what was there). Also injectable.
type Writer func(ctx context.Context, c Content) error

// ErrEmpty means nothing usable is copied.
var ErrEmpty = errors.New("the clipboard holds no files, image or text")

// Read retrieves the local desktop clipboard.
func Read(ctx context.Context) (Content, error) { return readSystemClipboard(ctx) }

// Write replaces the local desktop clipboard.
func Write(ctx context.Context, c Content) error { return writeSystemClipboard(ctx, c) }
