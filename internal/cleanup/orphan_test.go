package cleanup

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// A send cut off half way (closed window, power cut) leaves its content where no list shows it: it goes like any partial.
func TestMailboxRemovesWhatACutSendLeft(t *testing.T) {
	root := t.TempDir()
	old := PartMaxAge + time.Hour
	put(t, filepath.Join(root, "inbox", ".add-old"), "x", old)
	put(t, filepath.Join(root, "inbox", ".add-new"), "x", time.Hour)
	put(t, filepath.Join(root, "outbox", "0123456789abcdef", "data"), "x", old)
	when := time.Now().Add(-old)
	if err := os.Chtimes(filepath.Join(root, "outbox", "0123456789abcdef"), when, when); err != nil {
		t.Fatal(err)
	}
	Mailbox(&mailbox.Store{Root: root}, time.Now(), false)
	if !gone(filepath.Join(root, "inbox", ".add-old")) || gone(filepath.Join(root, "inbox", ".add-new")) ||
		!gone(filepath.Join(root, "outbox", "0123456789abcdef")) {
		t.Fatal("old leftovers go, recent ones stay")
	}
}
