package drop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// A download cut halfway into the clipboard folder is resumed by the next take, as its message promises.
func TestTakeClipKeepsItsPartialDownload(t *testing.T) {
	r := newRig(t)
	it := mailbox.Item{ID: "0123456789abcdef", Kind: mailbox.File, Name: "a.bin", Size: 8}
	var part string
	var resumedFrom []byte
	fetch := func(dir string) (string, error) {
		part = filepath.Join(dir, ".gitsi-"+it.ID+".part")
		resumedFrom, _ = os.ReadFile(part)
		if err := os.WriteFile(part, []byte("half"), 0o600); err != nil {
			t.Fatal(err)
		}
		return "", errors.New("connection lost")
	}
	for range 2 {
		if err := r.m.takeToClipboard(context.Background(), r.edge, it, true, fetch, nil); err == nil {
			t.Fatal("the cut must be reported")
		}
	}
	if string(resumedFrom) != "half" {
		t.Fatalf("the second take found %q to resume from", resumedFrom)
	}
}
