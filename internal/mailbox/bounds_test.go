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

// Removing an item that another session reads leaves its folder without meta.json on Windows: the same content can be sent again.
func TestAnUploadReplacesWhatACutRemovalLeft(t *testing.T) {
	s := &mailbox.Store{Root: t.TempDir()}
	it := declared("hello")
	dir := filepath.Join(s.Root, "outbox", it.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Begin(mailbox.Outbox, it); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(mailbox.Outbox, it.ID, 0, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Commit(mailbox.Outbox, it.ID); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "data")); err != nil || string(b) != "hello" {
		t.Fatalf("%q %v", b, err)
	}
}

// A truncated item fails by itself: the ones after it can still be taken over the same session.
func TestATruncatedItemDoesNotStopTheNextOnes(t *testing.T) {
	s := &mailbox.Store{Root: t.TempDir()}
	bad, err := s.Add(mailbox.Outbox, mailbox.Text, "bad.txt", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	good, err := s.Add(mailbox.Outbox, mailbox.Text, "good.txt", strings.NewReader("fine"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Root, "outbox", bad.ID, "data"), []byte("he"), 0o600); err != nil {
		t.Fatal(err)
	}
	rw, _ := serveWith(t, &mailbox.Handler{Store: s})
	c := mailbox.NewClient(rw)
	var out strings.Builder
	if _, err := c.Get(t.Context(), bad.ID, 0, &out, nil); err == nil || !strings.Contains(err.Error(), "damaged: 2 of 5") {
		t.Fatal(err)
	}
	out.Reset()
	if _, err := c.Get(t.Context(), good.ID, 0, &out, nil); err != nil || out.String() != "fine" {
		t.Fatalf("%q %v", out.String(), err)
	}
}
