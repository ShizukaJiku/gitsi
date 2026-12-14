package mailbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreListSkipsAnItemWithMalformedMetadata(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	broken, err := store.Add(Outbox, Text, "broken.txt", strings.NewReader("one"))
	if err != nil {
		t.Fatal(err)
	}
	healthy, err := store.Add(Outbox, Text, "healthy.txt", strings.NewReader("two"))
	if err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(store.dir(Outbox, broken.ID), "meta.json")
	if err := os.WriteFile(meta, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	items, err := store.List(Outbox)
	if err != nil || len(items) != 1 || items[0].ID != healthy.ID {
		t.Fatalf("listed %+v, error %v", items, err)
	}
	if _, err := store.Find(Outbox, broken.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Find on broken item returned %v", err)
	}
	if file, _, err := store.Open(Outbox, broken.ID); err == nil {
		file.Close()
		t.Fatal("Open accepted malformed metadata")
	}
	if err := store.Remove(Outbox, broken.ID); err == nil {
		t.Fatal("Remove accepted malformed metadata")
	}
	if _, err := os.Stat(meta); err != nil {
		t.Fatalf("Remove changed the broken item: %v", err)
	}
}
