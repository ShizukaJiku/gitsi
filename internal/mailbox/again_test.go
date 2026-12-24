package mailbox

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

// Two edges, each with a session that is a process of its own, upload the same: both finish, and it is for the recipients of both.
func TestTwoSessionsUploadTheSame(t *testing.T) {
	root, data := t.TempDir(), bytes.Repeat([]byte("content"), 200_000)
	it, err := NewItem(File, "a.bin", bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var sessions []*Store
	for from, to := range map[string]string{"a@pc": "c@pc", "b@pc": "d@pc"} {
		s := &Store{Root: root}
		sessions = append(sessions, s)
		it.From, it.To = from, []string{to}
		if offset, _, err := s.Begin(Outbox, it); err != nil {
			t.Fatal(err)
		} else if offset == 0 {
			if _, err := s.Append(Outbox, it.ID, 0, data); err != nil {
				t.Fatal(err)
			}
		}
	}
	done := make(chan error)
	for _, s := range sessions {
		go func() {
			got, err := s.Commit(Outbox, it.ID)
			if err == nil && !slices.Equal(got.To, []string{"c@pc", "d@pc"}) {
				err = fmt.Errorf("to %q", got.To)
			}
			done <- err
		}()
	}
	for range sessions {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// Who gave up an upload days ago does not decide whom the next one goes to.
func TestAnOldPartialKeepsNoRecipients(t *testing.T) {
	s := &Store{Root: t.TempDir()}
	it, err := NewItem(File, "a.bin", strings.NewReader("content"), 7)
	if err != nil {
		t.Fatal(err)
	}
	it.From = "a@pc" // for everyone
	if _, _, err := s.Begin(Outbox, it); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(s.part(Outbox, it.ID), "data"), old, old); err != nil {
		t.Fatal(err)
	}
	it.From, it.To = "b@pc", []string{"c@pc"}
	if _, _, err := s.Begin(Outbox, it); err != nil {
		t.Fatal(err)
	}
	if got, err := readMeta(s.part(Outbox, it.ID)); err != nil || !slices.Equal(got.To, it.To) {
		t.Fatal(got.To, err)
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
