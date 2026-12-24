package mailbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A second delivery does not cancel the first, and is for its own recipients again.
func TestSendingAgainKeepsWhoWaits(t *testing.T) {
	everyone := []string{Hub, "a@pc", "b@pc", "c@pc"}
	for name, c := range map[string]struct {
		old  Item
		from string
		to   []string
		want []string
	}{
		"to another":              {Item{From: "c@pc", To: []string{"a@pc"}}, "c@pc", []string{"b@pc"}, []string{"a@pc", "b@pc"}},
		"to another, first taken": {Item{From: "c@pc", To: []string{"a@pc", Hub}, TakenBy: []string{"A@PC"}}, "c@pc", []string{"b@pc"}, []string{Hub, "b@pc"}},
		"to the same, taken":      {Item{From: "c@pc", To: []string{"a@pc", Hub}, TakenBy: []string{"a@pc"}}, "c@pc", []string{"a@pc"}, []string{Hub, "a@pc"}},
		"for all, then one":       {Item{From: "c@pc", TakenBy: []string{"a@pc", "b@pc"}}, "c@pc", []string{"a@pc"}, []string{Hub, "a@pc"}},
		"one, then for all":       {Item{From: "c@pc", To: []string{"a@pc"}, TakenBy: []string{"a@pc"}}, "c@pc", nil, []string{Hub, "a@pc", "b@pc"}},
		"by who was to get it":    {Item{From: "c@pc", To: []string{"a@pc", "b@pc"}}, "a@pc", []string{"c@pc"}, []string{"b@pc", "c@pc"}},
		"for all, by another":     {Item{From: "c@pc", TakenBy: []string{Hub}}, "a@pc", []string{"b@pc"}, []string{"b@pc"}},
	} {
		it := c.old.again(c.from, c.to)
		var got []string
		for _, who := range everyone {
			if it.For(who) {
				got = append(got, who)
			}
		}
		want := slices.Clone(c.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %q, want %q", name, got, want)
		}
	}
}

// Metadata without its content is not an item that is already here.
func TestSendingAgainWhatLostItsContentStoresIt(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	add := func() Item {
		t.Helper()
		it, err := s.Add(Outbox, File, "a.bin", strings.NewReader("content"))
		if err != nil {
			t.Fatal(err)
		}
		return it
	}
	data := filepath.Join(s.dir(Outbox, add().ID), "data")
	if err := os.Remove(data); err != nil {
		t.Fatal(err)
	}
	it := add()
	if err := os.WriteFile(filepath.Join(filepath.Dir(data), "meta.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	add() // cut while it was written
	if _, err := os.Stat(data); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(Outbox, it.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove(Outbox, it.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

// The queue of an edge: the last send is the one that counts.
func TestAStoreThatReplacesTakesTheNewRecipients(t *testing.T) {
	s := &Store{Root: t.TempDir(), Replace: true}
	for _, to := range []string{"typo@pc", "b@pc"} {
		it, err := s.AddFor(Outbox, File, "", "a.bin", strings.NewReader("content"), "", []string{to})
		if err != nil || !slices.Equal(it.To, []string{to}) {
			t.Fatal(it.To, err)
		}
	}
}

// Two edges, each with a session that is a process of its own, upload the same: both finish, and it is for the recipients of both. So
// it is when the hub sends the same in between.
func TestSeveralUploadTheSame(t *testing.T) {
	root, data := t.TempDir(), []byte("the same content")
	it, err := NewItem(File, "a.bin", bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	a, b := &Store{Root: root}, &Store{Root: root}
	first, second := it, it
	first.From, first.To = "a@pc", []string{"c@pc"}
	second.From, second.To = "b@pc", []string{"d@pc"}
	step := func(s *Store, it Item, from, to int) {
		t.Helper()
		if from == 0 {
			if offset, done, err := s.Begin(Outbox, it); offset != 0 || done || err != nil {
				t.Fatal(offset, done, err)
			}
		}
		if _, err := s.Append(Outbox, PartName(it), int64(from), data[from:to]); err != nil {
			t.Fatal(err)
		}
	}
	step(a, first, 0, 4)
	step(b, second, 0, 8)
	step(a, first, 4, len(data))
	step(b, second, 8, len(data))
	if _, err := a.AddFor(Outbox, File, "", "a.bin", bytes.NewReader(data), Hub, []string{"e@pc"}); err != nil {
		t.Fatal(err)
	}
	var got Item
	for s, it := range map[*Store]Item{a: first, b: second} {
		if got, err = s.Commit(Outbox, PartName(it)); err != nil {
			t.Fatal(err)
		}
	}
	if !slices.Equal(got.To, []string{"c@pc", "d@pc", "e@pc"}) {
		t.Fatal(got.To)
	}
	if again, err := a.Commit(Outbox, PartName(first)); err != nil || again.N != got.N { // a session cut and still alive
		t.Fatal(again, err)
	}
	if left, _ := filepath.Glob(filepath.Join(root, "outbox", ".part-*")); len(left) > 0 {
		t.Fatal(left)
	}
}

func TestAnEdgeSendsOnlyToOthersThatExist(t *testing.T) {
	h := &Handler{Shared: true, Known: func(who string) bool { return who == "a@pc" || who == "b@pc" }}
	for to, ok := range map[string]bool{"b@pc": true, Hub: true, "a@pc": false, "nobody@pc": false} {
		if _, _, err := h.destination(PutBeginReq{Share: true, Who: "a@pc", To: []string{to}}); (err == nil) != ok {
			t.Errorf("%s: %v", to, err)
		}
	}
}
