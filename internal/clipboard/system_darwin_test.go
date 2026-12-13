//go:build darwin

package clipboard

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestParsePasteboardFiles(t *testing.T) {
	got, err := parsePasteboardFiles("/tmp/report with spaces ñ.pdf\n/Users/test/folder\n")
	if err != nil || got.Kind != Files || len(got.Files) != 2 || got.Files[0] != "/tmp/report with spaces ñ.pdf" || got.Files[1] != "/Users/test/folder" {
		t.Fatalf("%+v %v", got, err)
	}
	for _, input := range []string{"", "relative/file\n", "/tmp/one\n\n/tmp/two\n", "/tmp/line\nbreak\n"} {
		if _, err := parsePasteboardFiles(input); err == nil {
			t.Errorf("accepted invalid paths %q", input)
		}
	}
}

// This changes the disposable macOS runner's clipboard. It saves and restores supported text, image or file-list contents.
func TestMacClipboardRoundTrip(t *testing.T) {
	if runtime.GOOS != "darwin" || os.Getenv("GITSI_MAC_CLIPBOARD_TEST") != "1" {
		t.Skip("requires an explicit macOS pasteboard session")
	}
	ctx := context.Background()
	before, beforeErr := readSystemClipboard(ctx)
	defer func() {
		if beforeErr == nil {
			if err := writeSystemClipboard(ctx, before); err != nil {
				t.Errorf("restore previous clipboard: %v", err)
			}
		}
	}()

	textValue := "gitsi clipboard ñandú"
	if err := writeSystemClipboard(ctx, Content{Kind: Text, Text: textValue}); err != nil {
		t.Fatal(err)
	}
	if got, err := readSystemClipboard(ctx); err != nil || got.Kind != Text || got.Text != textValue {
		t.Fatalf("text round trip: %+v %v", got, err)
	}

	png, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=")
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSystemClipboard(ctx, Content{Kind: Image, PNG: png}); err != nil {
		t.Fatal(err)
	}
	if got, err := readSystemClipboard(ctx); err != nil || got.Kind != Image || !bytes.HasPrefix(got.PNG, []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("image round trip: kind=%v err=%v", got.Kind, err)
	}

	file := filepath.Join(t.TempDir(), "archivo con espacios ñ.txt")
	if err := os.WriteFile(file, []byte("clipboard file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeSystemClipboard(ctx, Content{Kind: Files, Files: []string{file}}); err != nil {
		t.Fatal(err)
	}
	var got Content
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, err = readSystemClipboard(ctx)
		if err == nil && got.Kind == Files && len(got.Files) == 1 {
			break
		}
		if time.Now().After(deadline) {
			if errors.Is(err, ErrEmpty) {
				t.Skip("the macOS runner pasteboard did not expose file URLs")
			}
			t.Fatalf("file round trip: %+v %v", got, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	gotInfo, gotErr := os.Stat(got.Files[0])
	wantInfo, wantErr := os.Stat(file)
	if gotErr != nil || wantErr != nil || !os.SameFile(gotInfo, wantInfo) {
		t.Fatalf("file round trip returned a different path: %+v", got.Files)
	}
}
