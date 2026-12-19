package mailbox

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// Sending again is a new delivery: the retention, which counts from Created, starts over.
func TestSendingAgainRenewsTheRetention(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := &Store{Root: t.TempDir(), Now: func() time.Time { return now }}
	first, err := s.Add(Outbox, File, "a.bin", strings.NewReader("content"))
	if err != nil {
		t.Fatal(err)
	}
	for day, send := range map[int]func() error{
		13: func() error { _, err := s.Add(Outbox, File, "a.bin", strings.NewReader("content")); return err },
		26: func() error {
			it, err := NewItem(File, "a.bin", bytes.NewReader([]byte("content")), 7)
			if err == nil {
				_, _, err = s.Begin(Outbox, it)
			}
			return err
		},
	} {
		now = first.Created.AddDate(0, 0, day)
		if err := send(); err != nil {
			t.Fatal(err)
		}
		items, err := s.List(Outbox)
		if err != nil || len(items) != 1 || !items[0].Created.Equal(now) || items[0].N != first.N {
			t.Fatalf("day %d: %+v %v", day, items, err)
		}
	}
}
