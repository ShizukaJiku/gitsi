package drop

import (
	"context"
	"errors"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/clipboard"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
)

func TestReceiveClipboardFailureKeepsItemForRetry(t *testing.T) {
	r := newRig(t)
	r.edge.Config.Policy.AllowTake = true
	r.putOutbox(mailbox.Text, "note.txt", "retry me")
	unavailable := errors.New("clipboard is busy")
	r.m.toClip = func(context.Context, clipboard.Content) error { return unavailable }
	if err := r.m.take(t.Context(), r.edge, []string{"-clip"}); !errors.Is(err, unavailable) {
		t.Fatalf("take returned %v", err)
	}
	outbox := store(r.hubEnv.Config)
	left, err := outbox.List(mailbox.Outbox)
	if err != nil || len(left) != 1 || left[0].Name != "note.txt" {
		t.Fatalf("failed clipboard write changed the outbox: %+v, %v", left, err)
	}

	rec := &clipRecorder{}
	r.m.toClip = rec.write
	if err := r.m.take(t.Context(), r.edge, []string{"-clip", "-keep"}); err != nil {
		t.Fatal(err)
	}
	if len(rec.got) != 1 || rec.got[0].Text != "retry me" {
		t.Fatalf("retry copied %+v", rec.got)
	}
	left, err = outbox.List(mailbox.Outbox)
	if err != nil || len(left) != 1 {
		t.Fatalf("keep changed the outbox: %+v, %v", left, err)
	}
	if err := r.m.take(t.Context(), r.edge, []string{"-clip"}); err != nil {
		t.Fatal(err)
	}
	left, err = outbox.List(mailbox.Outbox)
	if err != nil || len(left) != 0 {
		t.Fatalf("successful take left items in the outbox: %+v, %v", left, err)
	}
}
