package watch

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSendClipReturnsCanceledContextBeforeSessionReceives(t *testing.T) {
	client := &Client{}
	client.init()
	client.clipLive.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := client.SendClip(ctx, newItem([]byte("x")), []byte("x"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("SendClip error = %v, want context.Canceled", err)
	}
}

func TestSendClipReturnsCanceledContextWhileAwaitingHub(t *testing.T) {
	client := &Client{}
	client.init()
	client.clipLive.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	received := make(chan clipSend, 1)
	go func() { received <- <-client.out }()
	finished := make(chan error, 1)
	go func() { finished <- client.SendClip(ctx, newItem([]byte("x")), []byte("x")) }()

	select {
	case <-received:
		cancel()
	case <-time.After(time.Second):
		t.Fatal("session did not receive clipboard item")
	}
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("SendClip error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("SendClip did not stop after context cancellation")
	}
}
