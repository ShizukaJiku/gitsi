// Package clipboard exchanges text, images and files through the local desktop.
package clipboard

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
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

// Parse interprets the legacy clipboard encoding.
func Parse(out string) (Content, error) {
	out = strings.TrimSpace(out)
	switch {
	case out == "NONE" || out == "":
		return Content{}, ErrEmpty
	case strings.HasPrefix(out, "FIL:"):
		b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(out, "FIL:"))
		if err != nil {
			return Content{}, fmt.Errorf("invalid clipboard file list: %v", err)
		}
		var files []string
		for _, f := range strings.Split(string(b), string(rune(10))) {
			if f = strings.TrimSpace(f); f != "" {
				files = append(files, f)
			}
		}
		if len(files) == 0 {
			return Content{}, ErrEmpty
		}
		return Content{Kind: Files, Files: files}, nil
	case strings.HasPrefix(out, "IMG:"):
		b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(out, "IMG:"))
		if err != nil || len(b) == 0 {
			return Content{}, fmt.Errorf("invalid clipboard image: %v", err)
		}
		return Content{Kind: Image, PNG: b}, nil
	case strings.HasPrefix(out, "TXT:"):
		b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(out, "TXT:"))
		if err != nil {
			return Content{}, fmt.Errorf("invalid clipboard text: %v", err)
		}
		if len(b) == 0 {
			return Content{}, ErrEmpty
		}
		return Content{Kind: Text, Text: string(b)}, nil
	}
	return Content{}, fmt.Errorf("unexpected answer while reading the clipboard: %.60q", out)
}

// Read retrieves the local desktop clipboard.
func Read(ctx context.Context) (Content, error) { return readSystemClipboard(ctx) }

// Encode builds the legacy clipboard encoding with every format present in c.
func Encode(c Content) (string, error) {
	var b strings.Builder
	if c.Text != "" || (c.Kind == Text && len(c.PNG) == 0 && len(c.Files) == 0) {
		b.WriteString("TXT:" + base64.StdEncoding.EncodeToString([]byte(c.Text)) + "\n")
	}
	if len(c.PNG) > 0 {
		b.WriteString("IMG:" + base64.StdEncoding.EncodeToString(c.PNG) + "\n")
	}
	for _, f := range c.Files {
		if f == "" {
			return "", errors.New("empty path")
		}
		b.WriteString("FIL:" + base64.StdEncoding.EncodeToString([]byte(f)) + "\n")
	}
	if b.Len() == 0 {
		return "", errors.New("nothing to copy: no text, image or files")
	}
	return b.String(), nil
}

// Write replaces the local desktop clipboard.
func Write(ctx context.Context, c Content) error { return writeSystemClipboard(ctx, c) }
