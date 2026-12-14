package drop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

func TestLocalFetchCopiesOnlyVerifiedInboxContent(t *testing.T) {
	store := &mailbox.Store{Root: t.TempDir()}
	item, err := store.Add(mailbox.Inbox, mailbox.File, "note.txt", strings.NewReader("trusted"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	part, err := localFetch(store, item)(dir)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(part) != ".gitsi-"+item.ID+".part" {
		t.Fatalf("partial path = %s", part)
	}
	if got, err := os.ReadFile(part); err != nil || string(got) != "trusted" {
		t.Fatalf("copied content = %q, %v", got, err)
	}

	corruptDir := filepath.Join(store.Root, string(mailbox.Inbox), item.ID)
	if err := os.WriteFile(filepath.Join(corruptDir, "data"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := localFetch(store, item)(t.TempDir()); err == nil || !strings.Contains(err.Error(), "stored content does not match") {
		t.Fatalf("corrupt source = %v", err)
	}
	if _, err := localFetch(store, item)(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("failed destination creation was ignored")
	}
	missing := item
	missing.ID = "ffffffffffffffff"
	if _, err := localFetch(store, missing)(dir); err == nil {
		t.Fatal("missing inbox item was accepted")
	}
}
