package mailbox

import (
	"bytes"
	"slices"
	"testing"
)

// Another sender who uploads the same content resumes the partial: the item is theirs, and goes to whom each of the two says.
func TestResumingAPartialTakesTheNewAddressing(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	data := []byte("the same content")
	it, err := NewItem(File, "a.bin", bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	it.From, it.To = "ana@one", []string{"dan@four"}
	if _, _, err := s.Begin(Inbox, it); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(Inbox, it.ID, 0, data[:4]); err != nil {
		t.Fatal(err)
	}
	it.From, it.To = "bob@two", []string{"cal@three"}
	if offset, done, err := s.Begin(Inbox, it); err != nil || done || offset != 4 {
		t.Fatal(offset, done, err)
	}
	if _, err := s.Append(Inbox, it.ID, 4, data[4:]); err != nil {
		t.Fatal(err)
	}
	got, err := s.Commit(Inbox, it.ID)
	if err != nil || got.From != "bob@two" || !slices.Equal(got.To, []string{"cal@three", "dan@four"}) {
		t.Fatalf("from=%q to=%q %v", got.From, got.To, err)
	}
	if same, err := s.Commit(Inbox, it.ID); err != nil || same.N != got.N { // the other one finishes too
		t.Fatalf("%+v %v", same, err)
	}
}
