package drop

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

type errorReader struct{}

func (errorReader) Read([]byte) (int, error) { return 0, errors.New("read failed") }

func TestFromPathAndSourcesCoverFileFolderAndCleanupErrors(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "note.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := fromPath(file, archive.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if f.Kind != mailbox.File || f.Name != "note.txt" || f.Size != 5 {
		t.Fatalf("file source = %+v", f)
	}
	f.Close()

	dir := filepath.Join(root, "folder")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("inside"), 0o600); err != nil {
		t.Fatal(err)
	}
	packed, err := fromPath(dir, archive.Options{Gzip: true})
	if err != nil {
		t.Fatal(err)
	}
	if packed.Kind != mailbox.Dir || packed.Name != "folder" || packed.Size == 0 || packed.Uncompressed == 0 || packed.SHA256 == "" {
		t.Fatalf("packed source = %+v", packed)
	}
	packed.Close()
	if _, err := fromPath(filepath.Join(root, "missing"), archive.Options{}); err == nil {
		t.Fatal("missing path accepted")
	}
	text := "body"
	if _, err := sources([]string{file, filepath.Join(root, "missing")}, nil, "", nil, archive.Options{}); err == nil {
		t.Fatal("source list with a missing path accepted")
	}
	got, err := sources(nil, &text, "", nil, archive.Options{})
	if err != nil || len(got) != 1 {
		t.Fatalf("text source = %+v, %v", got, err)
	}
	got[0].Close()
}

func TestCheckUncompressedAndMaterializeReadFailure(t *testing.T) {
	old := maxUncompressed
	maxUncompressed = 4
	t.Cleanup(func() { maxUncompressed = old })
	if err := checkUncompressed([]*source{{Kind: mailbox.File, Uncompressed: 100}}); err != nil {
		t.Fatalf("file should not use folder extraction limit: %v", err)
	}
	if err := checkUncompressed([]*source{{Kind: mailbox.Dir, Name: "large", Uncompressed: 5}}); err == nil || !strings.Contains(err.Error(), "large") {
		t.Fatalf("oversized folder = %v", err)
	}
	var out bytes.Buffer
	if _, err := materialize(mailbox.Item{Kind: mailbox.Text}, errorReader{}, t.TempDir(), &out, 10); err == nil {
		t.Fatal("text read error was ignored")
	}
	if _, err := io.Copy(io.Discard, errorReader{}); err == nil {
		t.Fatal("test reader did not return its error")
	}
}
