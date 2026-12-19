package mailbox

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// The boundary between an edge and the hub's files: what it may read, delete and name itself.
func TestHandlerRefusals(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	item, err := store.Add(Inbox, Text, "note.txt", strings.NewReader("the hub's"))
	if err != nil {
		t.Fatal(err)
	}
	send := func(shared bool, kind proto.Kind, v any) error {
		var frame strings.Builder
		if err := proto.WriteJSON(&frame, kind, v); err != nil {
			t.Fatal(err)
		}
		f, err := proto.ReadFrame(strings.NewReader(frame.String()))
		if err != nil {
			t.Fatal(err)
		}
		return (&Handler{Store: store, Shared: shared}).Handle(context.Background(), f, io.Discard)
	}
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"read the inbox":           {send(false, proto.KindGetBegin, GetReq{Box: Inbox, ID: item.ID}), "only read from the outbox"},
		"delete from the inbox":    {send(false, proto.KindDelete, DeleteReq{Box: Inbox, ID: item.ID}), "only delete from the outbox"},
		"delete without a name":    {send(true, proto.KindDelete, DeleteReq{Box: Outbox, ID: item.ID}), "did not say who it is"},
		"delete as the hub":        {send(true, proto.KindDelete, DeleteReq{Box: Outbox, ID: item.ID, Who: Hub}), "did not say who it is"},
		"share without a name":     {send(true, proto.KindPutBegin, PutBeginReq{Item: item, Share: true}), "did not say who it is"},
		"share as the hub":         {send(true, proto.KindPutBegin, PutBeginReq{Item: item, Share: true, Who: Hub}), "did not say who it is"},
		"share with a bad machine": {send(true, proto.KindPutBegin, PutBeginReq{Item: item, Share: true, Who: "dev@laptop", To: []string{"../x"}}), "invalid recipient"},
	} {
		if c.err == nil || !strings.Contains(c.err.Error(), c.want) {
			t.Errorf("%s: %v", name, c.err)
		}
	}
	if left, err := store.List(Inbox); err != nil || len(left) != 1 {
		t.Fatalf("the hub's item must still be there: %v %v", left, err)
	}
}

func TestStoreAndItemRefusals(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	if _, _, err := store.Open(Inbox, "../escape"); err == nil || !strings.Contains(err.Error(), "invalid id") {
		t.Errorf("an id becomes a folder name: %v", err)
	}
	for name, add := range map[string]func() (Item, error){
		"box":      func() (Item, error) { return store.Add("elsewhere", Text, "a.txt", strings.NewReader("x")) },
		"kind":     func() (Item, error) { return store.Add(Inbox, "other", "a.txt", strings.NewReader("x")) },
		"encoding": func() (Item, error) { return store.AddEnc(Inbox, Text, "zip", "a.txt", strings.NewReader("x")) },
	} {
		if _, err := add(); err == nil || !strings.Contains(err.Error(), "invalid box, kind or encoding") {
			t.Errorf("%s: %v", name, err)
		}
	}
	good := Item{Kind: Text, Name: "a.txt", SHA256: strings.Repeat("a", 64), Size: 10}
	good.ID = NewID(good.Kind, good.Name, good.SHA256)
	if err := good.Validate(10); err != nil {
		t.Fatalf("an item of exactly the limit is accepted: %v", err)
	}
	if err := good.Validate(9); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one byte over: %v", err)
	}
	kind, sha := good, good
	kind.Kind, sha.SHA256 = "other", "zz"
	kind.ID, sha.ID = NewID(kind.Kind, kind.Name, kind.SHA256), NewID(sha.Kind, sha.Name, sha.SHA256)
	if err := kind.Validate(10); err == nil || !strings.Contains(err.Error(), "invalid kind") {
		t.Errorf("kind: %v", err)
	}
	if err := sha.Validate(10); err == nil || !strings.Contains(err.Error(), "invalid sha256") {
		t.Errorf("sha256: %v", err)
	}
}
