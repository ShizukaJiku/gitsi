package mailbox_test

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// hostileHub answers List and GetBegin with the item it holds, exactly as given: a damaged, old or compromised hub. The
// item is empty, so a download is the header and the end frame.
type hostileHub struct {
	item mailbox.Item
	more []mailbox.Item // listed after it
}

func (h *hostileHub) Handle(_ context.Context, f proto.Frame, w io.Writer) error {
	switch f.Kind {
	case proto.KindList:
		return proto.WriteJSON(w, proto.KindOK, mailbox.ListResp{Items: append([]mailbox.Item{h.item}, h.more...)})
	case proto.KindGetBegin:
		if err := proto.WriteJSON(w, proto.KindOK, h.item); err != nil {
			return err
		}
		return proto.WriteFrame(w, proto.Frame{Kind: proto.KindPutEnd})
	}
	return nil
}

// goodItem is an item as the hub stores it: its id derives from its kind, name and content hash.
func goodItem() mailbox.Item {
	it := mailbox.Item{Kind: mailbox.File, Name: "notes.txt", SHA256: strings.Repeat("ab", 32)}
	it.ID = mailbox.NewID(it.Kind, it.Name, it.SHA256)
	return it
}

func TestTheEdgeRefusesAnItemWhoseNameOrIDWouldLeaveItsFolder(t *testing.T) {
	badName := goodItem()
	badName.Name = `..\..\Startup\x.bat`
	badName.ID = mailbox.NewID(badName.Kind, badName.Name, badName.SHA256)
	badID := goodItem()
	badID.ID = `..\..`
	badEnc := goodItem()
	badEnc.Enc = "zip"
	for name, it := range map[string]mailbox.Item{"name": badName, "id": badID, "encoding": badEnc} {
		t.Run(name, func(t *testing.T) {
			rw, _ := serveWith(t, &hostileHub{item: it, more: []mailbox.Item{goodItem()}})
			c := mailbox.NewClient(rw)
			var left []error
			c.Skipped = func(err error) { left = append(left, err) }
			items, err := c.List()
			if err != nil || len(items) != 1 || items[0].ID != goodItem().ID || len(left) != 1 {
				t.Fatalf("List must leave out only the item the hub would never accept, and say so: %+v, %v, %v", items, left, err)
			}
			rw, _ = serveWith(t, &hostileHub{item: it})
			if _, err := mailbox.NewClient(rw).Get(context.Background(), goodItem().ID, 0, io.Discard, nil); err == nil {
				t.Fatal("Get must refuse a header the hub would never accept")
			}
		})
	}
}

func TestTheEdgeRefusesAGetHeaderForAnotherItem(t *testing.T) {
	other := goodItem()
	other.Name = "other.txt"
	other.ID = mailbox.NewID(other.Kind, other.Name, other.SHA256)
	rw, _ := serveWith(t, &hostileHub{item: other})
	c := mailbox.NewClient(rw)
	if _, err := c.Get(context.Background(), goodItem().ID, 0, io.Discard, nil); err == nil || !strings.Contains(err.Error(), "asked for") {
		t.Fatalf("a header for another item must be refused: %v", err)
	}
	if _, err := c.List(); err == nil {
		t.Fatal("after refusing a header the hub's stream is out of sync: the channel must be marked broken")
	}
}

func TestTheEdgeAcceptsAWellFormedItem(t *testing.T) {
	rw, _ := serveWith(t, &hostileHub{item: goodItem()})
	items, err := mailbox.NewClient(rw).List()
	if err != nil || len(items) != 1 {
		t.Fatalf("a well-formed item must be listed: %v %v", items, err)
	}
}
