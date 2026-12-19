package clip

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/clipboard"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// The wire accepts clip data only, and no more bytes than the header announced.
func TestReadItemRefusals(t *testing.T) {
	data := []byte("four")
	header := proto.Frame{Payload: []byte(`{"id":"0123456789abcdef0123456789abcdef","kind":"text","size":4,"sha256":"` + Sum(data) + `"}`)}
	for name, c := range map[string]struct {
		frame proto.Frame
		want  string
	}{
		"another frame":     {proto.Frame{Kind: proto.KindChunk, Payload: data}, "expected clipboard content"},
		"one byte too many": {proto.Frame{Kind: proto.KindClipData, Payload: []byte("four!")}, "longer than its header"},
	} {
		var b bytes.Buffer
		if err := proto.WriteFrame(&b, c.frame); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadItem(header, &b, 100); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Only files under the folder of the item just received are an echo: the user's own copies are sent.
func TestOwnFilesAreNotAnEcho(t *testing.T) {
	root := t.TempDir()
	s := &Sharer{FilesRoot: root, lastIn: Item{ID: "abc"}}
	files := func(path string) clipboard.Content {
		return clipboard.Content{Kind: clipboard.Files, Files: []string{path}}
	}
	if !s.isEcho(files(filepath.Join(root, "abc", "f.txt"))) || s.isEcho(files(filepath.Join(t.TempDir(), "mine.txt"))) {
		t.Fatal("echo suppression takes the wrong files")
	}
}

// An archive with nothing in it would put an empty list on the clipboard.
func TestAnEmptyArchiveIsRefused(t *testing.T) {
	var packed bytes.Buffer
	z := gzip.NewWriter(&packed)
	if err := errors.Join(tar.NewWriter(z).Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	_, err := (&Sharer{FilesRoot: t.TempDir()}).decode(Item{ID: NewID(), Kind: KindFiles}, packed.Bytes())
	if err == nil {
		t.Fatal("accepted")
	}
}

// An empty slot changes nothing: a Put may be writing its content just now.
func TestEmptySlotIsLeftAlone(t *testing.T) {
	s := &Slot{Dir: t.TempDir()}
	content := filepath.Join(s.Dir, "0123456789abcdef0123456789abcdef.bin")
	if err := os.WriteFile(content, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Current(time.Now()); ok {
		t.Fatal("there is no item")
	}
	if _, err := os.Stat(content); err != nil {
		t.Fatal("the content was removed", err)
	}
}
