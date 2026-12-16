package mailbox

import (
	"errors"
	"strings"
	"testing"
)

// What one machine leaves in the shared box reaches every other one: each takes it for itself, the sender never gets it back,
// and the item goes once every machine it was for took it (#59). -to narrows it (#48).
func TestSharedItemsReachEveryOtherMachine(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	everyone := []string{Hub, "me@a", "me@b"}
	it, err := s.AddFor(Outbox, Text, "", "note", strings.NewReader("hello"), "me@a", nil)
	if err != nil || it.From != "me@a" {
		t.Fatalf("%+v %v", it, err)
	}
	if it.For("me@a") || it.For("ME@A") || !it.For("me@b") || !it.For(Hub) {
		t.Fatalf("addressing: %+v", it)
	}
	if gone, err := s.Taken(Outbox, it.ID, "me@b", everyone); err != nil || gone {
		t.Fatalf("taken by b: %v %v", gone, err)
	}
	items, _ := s.List(Outbox)
	if len(items) != 1 || items[0].For("me@b") || !items[0].For(Hub) {
		t.Fatalf("b took it, the hub has not: %+v", items)
	}
	if gone, err := s.Taken(Outbox, it.ID, Hub, everyone); err != nil || !gone {
		t.Fatalf("everyone took it: %v %v", gone, err)
	}
	if _, err := s.Find(Outbox, it.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal("an item every recipient took must go")
	}

	only, _ := s.AddFor(Outbox, Text, "", "only-b", strings.NewReader("b"), Hub, []string{"me@b"})
	if only.For("me@a") || !only.For("me@b") {
		t.Fatalf("-to: %+v", only)
	}
	if gone, _ := s.Taken(Outbox, only.ID, "me@b", nil); !gone {
		t.Fatal("an item for one machine goes when it takes it, even without the list of machines")
	}
	open, _ := s.AddFor(Outbox, Text, "", "all", strings.NewReader("all"), Hub, nil)
	if gone, _ := s.Taken(Outbox, open.ID, "me@a", nil); gone {
		t.Fatal("without the list of machines an item for everyone stays until the retention")
	}
	if _, err := s.Taken(Outbox, open.ID, "me@a", nil); err != nil {
		t.Fatal("taking twice is harmless")
	}
}

// Numbers are unique across both boxes: the hub lists its own inbox together with what the shared box has for it.
func TestNumbersAreSharedAcrossBoxes(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	a, _ := s.Add(Inbox, Text, "a", strings.NewReader("a"))
	b, _ := s.AddFor(Outbox, Text, "", "b", strings.NewReader("b"), "me@a", nil)
	if a.N == b.N {
		t.Fatalf("%d %d", a.N, b.N)
	}
}
