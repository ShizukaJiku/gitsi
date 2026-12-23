package provision

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"slices"

	"fmt"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

// movedMail is an item for the new hub: with the box and the addressing it has there, and the box its content is in here.
type movedMail struct {
	mailbox.Item
	from mailbox.Box
}

// readdressMail turns what waits on this hub, called old, into what waits on the new one, called now. "hub" means another machine
// there: what waited for this one is for an edge, and what was for that one is for the hub. A mailbox that is not shared has no names,
// only boxes: what was for any edge is for the hub when that one was the only edge, and stays for the others otherwise.
func readdressMail(items []mailbox.Item, old, now string, shared, others bool) []movedMail {
	there := func(who string) string {
		switch {
		case who == mailbox.Hub:
			return old
		case mailbox.SameMachine(who, now):
			return mailbox.Hub
		}
		return who
	}
	all := func(list []string) (out []string) {
		for _, who := range list {
			out = append(out, there(who))
		}
		return out
	}
	var out []movedMail
	for _, it := range items { // the outbox first: what was for this machine joins it
		if it.Box != mailbox.Outbox {
			continue
		}
		m := movedMail{Item: it, from: it.Box}
		if m.From = there(it.Sender()); m.From == mailbox.Hub {
			m.From = "" // as the hub's own are stored
		}
		m.To, m.TakenBy = all(it.To), all(it.TakenBy)
		if !shared && (!others || slices.Equal(m.To, []string{mailbox.Hub})) {
			m.Box, m.From, m.To, m.TakenBy = mailbox.Inbox, "", nil, nil
		}
		out = append(out, m)
	}
	for _, it := range items {
		if it.Box != mailbox.Inbox {
			continue
		}
		i := slices.IndexFunc(out, func(m movedMail) bool { return m.Box == mailbox.Outbox && m.ID == it.ID })
		if i < 0 {
			m := movedMail{Item: it, from: it.Box}
			m.Box, m.To = mailbox.Outbox, []string{old}
			out = append(out, m)
			continue
		}
		// the same content was left for the edges too: one item, for all of them
		same := func(who string) bool { return mailbox.SameMachine(who, old) }
		m := &out[i]
		if len(m.To) > 0 && !slices.ContainsFunc(m.To, same) {
			m.To = append(m.To, old)
		}
		m.TakenBy = slices.DeleteFunc(m.TakenBy, same)
	}
	return out
}

func mailToMove(root string) (items []mailbox.Item, err error) {
	for _, box := range []mailbox.Box{mailbox.Inbox, mailbox.Outbox} {
		list, err := (&mailbox.Store{Root: root}).List(box)
		if err != nil {
			return nil, err
		}
		items = append(items, list...)
	}
	return slices.DeleteFunc(items, func(it mailbox.Item) bool { return it.Name == moveItem }), nil // left by a copy to this hub that was cut
}

// mailFits refuses, before the hub is closed, a mailbox that the last copy could not take.
func (w *hubMove) mailFits() error {
	lay, _, err := ownPlaces(w.env.Config)
	if err != nil {
		return err
	}
	items, err := mailToMove(filepath.FromSlash(lay.Mailbox))
	if err != nil {
		return err
	}
	var total int64
	for _, it := range items {
		total += it.Size
	}
	if total > moveLimit {
		return fmt.Errorf("what waits in the hub's mailbox takes %s, over the limit of %s of a move: take it or delete it first (gitsi take)", progress.Bytes(total), progress.Bytes(moveLimit))
	}
	return nil
}

// addMail adds to h what waits in the mailbox, as the new hub has to hold it. Nothing changes here: this hub may go on.
func (w *hubMove) addMail(h *holdings) error {
	root := filepath.FromSlash(h.lay.Mailbox)
	items, err := mailToMove(root)
	if err != nil {
		return err
	}
	reg := machines.Of(w.env.Config)
	others := slices.ContainsFunc(w.env.Config.Edges, func(e config.Edge) bool { return !mailbox.SameMachine(reg.Name(e.Name), w.p.To.Name) })
	for _, m := range readdressMail(items, localName(), w.p.To.Name, w.env.Config.Mailbox.Shared, others) {
		data := filepath.Join(root, string(m.from), m.ID, "data")
		sum, size, err := fileSum(data)
		if err != nil {
			return err
		}
		meta, err := json.Marshal(m.Item)
		if err != nil {
			return err
		}
		to, metaSum := mailPrefix+string(m.Box)+"/"+m.ID+"/", sha256.Sum256(meta)
		h.files[to+"data"] = movedFile{path: data, sum: sum, size: size}
		h.files[to+"meta.json"] = movedFile{data: meta, sum: hex.EncodeToString(metaSum[:]), size: int64(len(meta))}
	}
	return nil
}
