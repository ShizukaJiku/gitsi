package drop

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

// An item over the clipboard limit is neither downloaded nor removed, and the error says the limit.
func TestTextOverTheClipboardLimit(t *testing.T) {
	r := newRig(t)
	err := r.m.takeToClipboard(context.Background(), r.edge, mailbox.Item{Kind: mailbox.Text, Name: "huge.txt", Size: 64<<20 + 1}, false,
		func(string) (string, error) { t.Fatal("it was downloaded"); return "", nil },
		func() error { t.Fatal("it was removed"); return nil })
	if err == nil || !strings.Contains(err.Error(), "at most 64.0 MiB") {
		t.Fatalf("%v", err)
	}
}

func TestAgeText(t *testing.T) {
	for d, want := range map[time.Duration]string{59 * time.Minute: "just arrived", 61 * time.Minute: "1 h old"} {
		if got := ageText(d); got != want {
			t.Errorf("%v: %q, want %q", d, got, want)
		}
	}
}
