package mailbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

type rejectWrite struct{}

func (rejectWrite) Write([]byte) (int, error) { return 0, errors.New("writer closed") }

func TestServeGetRejectsMissingItemsOffsetsAndFailedWrites(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	item, err := store.Add(Outbox, Text, "note.txt", bytes.NewBufferString("body"))
	if err != nil {
		t.Fatal(err)
	}
	h := &Handler{Store: store}
	for _, offset := range []int64{-1, item.Size + 1} {
		if err := h.serveGet(context.Background(), GetReq{ID: item.ID, Offset: offset}, io.Discard); err == nil {
			t.Fatalf("offset %d accepted", offset)
		}
	}
	if err := h.serveGet(context.Background(), GetReq{ID: "0123456789abcdef"}, io.Discard); err == nil {
		t.Fatal("missing item accepted")
	}
	if err := h.serveGet(context.Background(), GetReq{ID: item.ID}, rejectWrite{}); err == nil {
		t.Fatal("failed response writer ignored")
	}
}

func TestServeGetHonorsCancellationBeforeStreaming(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	item, err := store.Add(Outbox, Text, "note.txt", bytes.NewBufferString("body"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var response bytes.Buffer
	err = (&Handler{Store: store}).serveGet(ctx, GetReq{ID: item.ID}, &response)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled stream = %v", err)
	}
	if response.Len() == 0 {
		t.Fatal("expected item header before canceled body stream")
	}
}
