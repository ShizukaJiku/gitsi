package mailbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/ShizukaJiku/gitsi/internal/ident"
	"github.com/ShizukaJiku/gitsi/internal/proto"
)

// Handler is the hub side of the mailbox protocol (it implements hub.Handler). There is one per session.
//
// Fixed direction: the edge only writes to the inbox and only reads from or deletes in the outbox. With Shared (mailbox.shared on
// the hub) what an edge sends with `gitsi send` goes to the outbox, addressed, and each machine lists and takes only what is for
// it: the outbox is the shared mailbox.
type Handler struct {
	Store  *Store
	Shared bool
	// Everyone names the machines that share the mailbox (Hub and the admitted edges), so an item goes once each one it is for
	// took it; nil leaves it to the retention.
	Everyone func() []string
	// Known reports whether the hub knows machine who, to refuse a mistyped recipient; nil: any is taken.
	Known func(who string) bool
	// Resolve turns a recipient as the user typed it (an alias) into Hub or user@machine; nil leaves it as it is.
	Resolve func(string) string

	active    string // PartName of the upload in progress in this session
	activeBox Box
}

// ErrNotShared is what sending to a given machine answers when the hub does not share its mailbox.
var ErrNotShared = errors.New("sending to another machine needs the shared mailbox: on the hub, gitsi config set mailbox.shared on")

// ValidMachine reports whether s can name a machine of the shared mailbox: Hub or user@machine.
func ValidMachine(s string) bool { return s == Hub || ident.Valid(s) }

// destination is the box an upload goes to, and its addressing.
func (h *Handler) destination(req PutBeginReq) (Box, Item, error) {
	it := req.Item
	it.uploader = req.Who
	it.From, it.To, it.TakenBy = "", nil, nil // the addressing is the request's, never the item's
	if h.Resolve != nil {
		for i, to := range req.To {
			req.To[i] = h.Resolve(to)
		}
	}
	if !req.Share || (len(req.To) == 1 && req.To[0] == Hub) {
		return Inbox, it, nil
	}
	if !h.Shared {
		if len(req.To) > 0 {
			return "", it, ErrNotShared
		}
		return Inbox, it, nil
	}
	if !ValidMachine(req.Who) || req.Who == Hub {
		return "", it, errors.New("the edge did not say who it is (user@machine): update gitsi on it")
	}
	for _, to := range req.To {
		if !ValidMachine(to) {
			return "", it, fmt.Errorf("no machine called %q: give its alias (see: gitsi machines), user@machine or hub", to)
		}
		if SameMachine(to, req.Who) {
			return "", it, fmt.Errorf("-to %s is the machine that sends it", to)
		}
		if h.Known != nil && to != Hub && !h.Known(to) {
			return "", it, fmt.Errorf("-to %s: not a machine of this hub (see: gitsi machines)", to)
		}
	}
	it.From, it.To = req.Who, slices.Compact(slices.Sorted(slices.Values(req.To)))
	return Outbox, it, nil
}

func (h *Handler) everyone() []string {
	if h.Everyone == nil {
		return nil
	}
	return h.Everyone()
}

// Handles reports the mailbox frames (to share the session with other handlers, hub.Mux).
func (h *Handler) Handles(k proto.Kind) bool {
	switch k {
	case proto.KindPutBegin, proto.KindChunk, proto.KindPutEnd, proto.KindList, proto.KindGetBegin, proto.KindDelete:
		return true
	}
	return false
}

// Handle serves one frame; errors are returned and the server reports them to the edge.
func (h *Handler) Handle(ctx context.Context, f proto.Frame, w io.Writer) error {
	switch f.Kind {
	case proto.KindPutBegin:
		var req PutBeginReq
		if err := json.Unmarshal(f.Payload, &req); err != nil {
			return fmt.Errorf("invalid PutBegin: %w", err)
		}
		box, it, err := h.destination(req)
		if err != nil {
			return err
		}
		off, done, err := h.Store.Begin(box, it)
		if err != nil {
			return err
		}
		h.active, h.activeBox = PartName(it), box
		if done {
			h.active = ""
		}
		return proto.WriteJSON(w, proto.KindOK, PutBeginResp{Offset: off, Complete: done})

	case proto.KindChunk:
		if h.active == "" {
			return errors.New("no upload in progress")
		}
		off, data, err := decodeChunk(f.Payload)
		if err != nil {
			return err
		}
		n, err := h.Store.Append(h.activeBox, h.active, off, data)
		if err != nil {
			return err
		}
		return proto.WriteJSON(w, proto.KindOK, ChunkAck{Offset: n})

	case proto.KindPutEnd:
		if h.active == "" {
			return errors.New("no upload in progress")
		}
		id := h.active
		h.active = ""
		it, err := h.Store.Commit(h.activeBox, id)
		if err != nil {
			return err
		}
		return proto.WriteJSON(w, proto.KindOK, it)

	case proto.KindList:
		var req ListReq
		if err := json.Unmarshal(f.Payload, &req); err != nil {
			return fmt.Errorf("invalid List: %w", err)
		}
		if req.Box != Outbox {
			return errors.New("the edge can only list the outbox")
		}
		items, err := h.Store.List(Outbox)
		if err != nil {
			return err
		}
		if h.Shared {
			if !ValidMachine(req.Who) || req.Who == Hub {
				return errors.New("the edge did not say who it is (user@machine): update gitsi on it")
			}
			items = slices.DeleteFunc(items, func(it Item) bool { return !it.For(req.Who) })
		}
		return proto.WriteJSON(w, proto.KindOK, ListResp{Items: items})

	case proto.KindGetBegin:
		var req GetReq
		if err := json.Unmarshal(f.Payload, &req); err != nil {
			return fmt.Errorf("invalid GetBegin: %w", err)
		}
		if req.Box != Outbox {
			return errors.New("the edge can only read from the outbox")
		}
		return h.serveGet(ctx, req, w)

	case proto.KindDelete:
		var req DeleteReq
		if err := json.Unmarshal(f.Payload, &req); err != nil {
			return fmt.Errorf("invalid Delete: %w", err)
		}
		if req.Box != Outbox {
			return errors.New("the edge can only delete from the outbox")
		}
		if h.Shared {
			if !ValidMachine(req.Who) || req.Who == Hub {
				return errors.New("the edge did not say who it is (user@machine): update gitsi on it")
			}
			if _, err := h.Store.Taken(Outbox, req.ID, req.Who, h.everyone()); err != nil {
				return err
			}
		} else if err := h.Store.Remove(Outbox, req.ID); err != nil {
			return err
		}
		return proto.WriteFrame(w, proto.Frame{Kind: proto.KindOK})
	}
	return fmt.Errorf("frame kind %d is not supported by the mailbox", f.Kind)
}

// serveGet answers OK(item) and then sends blocks to the end, closed by a PutEnd frame.
func (h *Handler) serveGet(ctx context.Context, req GetReq, w io.Writer) error {
	f, it, err := h.Store.Open(Outbox, req.ID)
	if err != nil {
		return err
	}
	defer f.Close()
	if req.Offset < 0 || req.Offset > it.Size {
		return fmt.Errorf("offset out of range: %d", req.Offset)
	}
	if err := proto.WriteJSON(w, proto.KindOK, it); err != nil {
		return err
	}
	buf := make([]byte, ChunkSize)
	for off := req.Offset; off < it.Size; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, rerr := f.ReadAt(buf, off)
		if n > 0 {
			if err := proto.WriteFrame(w, proto.Frame{Kind: proto.KindChunk, Payload: encodeChunk(off, buf[:n])}); err != nil {
				return err
			}
			off += int64(n)
		}
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return rerr
		}
		if n == 0 { // it ends the answer cleanly, so the edge can go on with the next item
			return fmt.Errorf("the stored content is damaged: %d of %d bytes", off, it.Size)
		}
	}
	return proto.WriteFrame(w, proto.Frame{Kind: proto.KindPutEnd})
}
