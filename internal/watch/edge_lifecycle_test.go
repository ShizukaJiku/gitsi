package watch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/clip"
)

func TestHandleRendersRemainingLifecycleEventsAndRunsReactions(t *testing.T) {
	var out strings.Builder
	var actions []string
	c := &Client{Out: &out, Quit: "q to quit", React: func(context.Context, Event) bool { return false }, Audit: func(action, detail string) { actions = append(actions, action) }}
	st := state{}
	c.handle(context.Background(), Event{Type: EvHello, Version: "1"}, &st)
	for _, e := range []Event{
		{Type: EvDevstack, Name: "shop/api"},
		{Type: EvDevstackFailed, Name: "shop/api", Detail: "bad build"},
		{Type: EvProxyLost},
		{Type: EvUpdate, SHA256: shaA},
	} {
		if c.handle(context.Background(), e, &st) {
			t.Fatalf("unexpected restart for %s", e.Type)
		}
	}
	if st.Announced != shaA || st.Tried != shaA {
		t.Fatalf("update state not persisted: %+v", st)
	}
	if got := out.String(); !strings.Contains(got, "q to quit") || !strings.Contains(got, "build") || !strings.Contains(got, "build proxy") || !strings.Contains(got, shaA[:12]) {
		t.Fatalf("missing lifecycle notices: %s", got)
	}
	if len(actions) != 5 {
		t.Fatalf("audit actions: %v", actions)
	}

	c.React = func(context.Context, Event) bool { return true }
	if !c.handle(context.Background(), Event{Type: EvDevstack, Name: "app"}, &st) {
		t.Fatal("reaction must request restart")
	}
	if !c.handle(context.Background(), Event{Type: EvUpdate, SHA256: shaB}, &st) {
		t.Fatal("new version reaction must request restart")
	}
	if c.handle(context.Background(), Event{Type: EvUpdate, SHA256: shaB}, &st) {
		t.Fatal("same version is not reacted to twice")
	}
}

func TestSendClipReturnsWhenUnavailableOrWaitingContextIsCanceled(t *testing.T) {
	c := &Client{}
	if err := c.SendClip(context.Background(), clip.Item{}, nil); err != ErrNoClip {
		t.Fatalf("without a live session: %v", err)
	}
	c.clipLive.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.SendClip(ctx, clip.Item{}, nil); err != context.Canceled {
		t.Fatalf("canceled while waiting to send: %v", err)
	}
	// A live flag can outlast the session briefly; with no receiver, SendClip's bounded wait ends.
	c.clipLive.Store(false)
	ctx, cancel = context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if err := c.SendClip(ctx, clip.Item{}, nil); err != ErrNoClip {
		t.Fatalf("session unavailable: %v", err)
	}
}
