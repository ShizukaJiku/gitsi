package watch

import (
	"strings"
	"testing"
	"time"
)

// With the shared mailbox an edge hears only of what is for it: not of what it sent, nor of what is for another edge, nor of
// what it already took (#59).
func TestEdgeHearsOnlyOfItemsForIt(t *testing.T) {
	w := newWorld(t) // the edge is u@EDGE-1
	stop := w.run(t)
	waitFor(t, "hello", func() bool { return strings.Contains(w.out.String(), "listening to the hub") })
	w.src.set(func(s *fakeSource) {
		s.outbox = []OutboxItem{
			{ID: "1111111111111111", Kind: "file", Name: "mine.zip", Size: 1, From: "u@EDGE-1"},
			{ID: "2222222222222222", Kind: "file", Name: "other.zip", Size: 1, From: "hub", To: []string{"u@EDGE-2"}},
			{ID: "3333333333333333", Kind: "file", Name: "taken.zip", Size: 1, From: "u@EDGE-2", TakenBy: []string{"U@edge-1"}},
			{ID: "4444444444444444", Kind: "file", Name: "for-me.zip", Size: 1, From: "u@EDGE-2"},
		}
	})
	waitFor(t, "the item for it", func() bool { return strings.Contains(w.out.String(), "for-me.zip") })
	time.Sleep(60 * time.Millisecond)
	stop()
	for _, name := range []string{"mine.zip", "other.zip", "taken.zip"} {
		if strings.Contains(w.out.String(), name) {
			t.Fatalf("heard of %s:\n%s", name, w.out)
		}
	}
}
