package devstackcmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

func TestReadPatchVerifiesTheMailboxItem(t *testing.T) {
	store := &mailbox.Store{Root: t.TempDir()}
	if _, err := readPatch(store, "0000000000000000"); !errors.Is(err, mailbox.ErrNotFound) {
		t.Fatalf("missing patch = %v", err)
	}
	patch := []byte("diff --git a/file b/file\n")
	item, err := store.Add(mailbox.Inbox, mailbox.File, patchName, bytes.NewReader(patch))
	if err != nil {
		t.Fatal(err)
	}
	got, err := readPatch(store, item.ID)
	if err != nil || !bytes.Equal(got, patch) {
		t.Fatalf("read patch = %q, %v", got, err)
	}
	if _, err := readPatch(store, "invalid"); err == nil {
		t.Fatal("invalid item id accepted")
	}

	wrong, err := store.Add(mailbox.Inbox, mailbox.Text, patchName, strings.NewReader("not a file"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readPatch(store, wrong.ID); err == nil || !strings.Contains(err.Error(), "not a devstack patch") {
		t.Fatalf("wrong item type accepted: %v", err)
	}

	corrupt := &mailbox.Store{Root: t.TempDir()}
	bad, err := corrupt.Add(mailbox.Inbox, mailbox.File, patchName, strings.NewReader("valid hash initially"))
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(corrupt.Root, string(mailbox.Inbox), bad.ID, "data")
	if err := os.WriteFile(data, []byte("altered after upload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readPatch(corrupt, bad.ID); err == nil || !strings.Contains(err.Error(), "hash") {
		t.Fatalf("corrupt patch accepted: %v", err)
	}
}
