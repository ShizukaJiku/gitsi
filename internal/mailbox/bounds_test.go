package mailbox_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

func declared(data string) mailbox.Item {
	sum := sha256.Sum256([]byte(data))
	sha := hex.EncodeToString(sum[:])
	return mailbox.Item{ID: mailbox.NewID(mailbox.File, "f.txt", sha), Kind: mailbox.File, Name: "f.txt", Size: int64(len(data)), SHA256: sha}
}

// One byte past the declared size is refused when it is sent, and a partial that long is not resumed.
func TestUploadStopsAtTheDeclaredSize(t *testing.T) {
	root := t.TempDir()
	s := &mailbox.Store{Root: root}
	it := declared("12345")
	if _, _, err := s.Begin(mailbox.Inbox, it); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(mailbox.Inbox, it.ID, 0, []byte("123456")); err == nil || !strings.Contains(err.Error(), "exceeds the declared size") {
		t.Fatalf("size+1: %v", err)
	}
	if _, err := s.Append(mailbox.Inbox, it.ID, 0, []byte("12345")); err != nil {
		t.Fatalf("the exact size: %v", err)
	}
	if off, _, err := s.Begin(mailbox.Inbox, it); err != nil || off != 5 {
		t.Fatalf("a partial of the exact size is resumed: %d %v", off, err)
	}
	if err := os.WriteFile(filepath.Join(root, string(mailbox.Inbox), ".part-"+it.ID, "data"), []byte("123456"), 0o600); err != nil {
		t.Fatal(err)
	}
	if off, _, err := s.Begin(mailbox.Inbox, it); err != nil || off != 0 {
		t.Fatalf("a partial of size+1 starts over: %d %v", off, err)
	}
}
