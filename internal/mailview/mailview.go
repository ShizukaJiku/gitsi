// Package mailview reads the mailbox this machine takes from, typed and in the process: on the edge the hub's outbox over a session
// of its own, on the hub the inbox in its folder. `take` and the tray menu share the place where the mailbox lives (Store), and
// the tray reads the list here instead of running `gitsi take -list` as a child (plan 2.0, Q6; docs/DECISIONS.md, D27).
package mailview

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// Store is THIS machine's mailbox (the hub's): it lives where the hub decides (layout.ForHub), never where an edge asks.
func Store(cfg *config.Config) *mailbox.Store {
	home, _ := os.UserHomeDir()
	return &mailbox.Store{Root: filepath.FromSlash(layout.ForHub(cfg, home).Mailbox)}
}

// Unsent is where this machine keeps what it could not send because the hub did not answer (its outbox; the inbox is not used). It is
// the machine's own, next to its configuration: it is not part of the hub's state.
func Unsent() (*mailbox.Store, error) {
	cfg, err := config.Path()
	return &mailbox.Store{Root: filepath.Join(filepath.Dir(cfg), "unsent"), Replace: true}, err
}

// Me is this machine as the shared mailbox names it: user@machine, the name every session of this edge declares to the hub.
func Me() string {
	edge, user := watch.LocalIdentity()
	return user + "@" + edge
}

// Recipient turns, on the hub, what the user typed for a machine into its name in the shared mailbox: Hub or user@machine.
func Recipient(cfg *config.Config, who string) string {
	if who == mailbox.Hub {
		return who
	}
	name := machines.Of(cfg).Name(who)
	if mailbox.SameMachine(name, Me()) { // this hub, by its name or its alias
		return mailbox.Hub
	}
	return name
}

// Client is a mailbox client of this edge over a session whose greeting is done: the hub lists and takes for it.
func Client(rw io.ReadWriter) *mailbox.Client {
	c := mailbox.NewClient(rw)
	c.Who = Me()
	return c
}

// HubItems is what waits for the hub, oldest first: its inbox and, with the shared mailbox, what the outbox has for it. Each
// item's Box says where it is.
func HubItems(cfg *config.Config) ([]mailbox.Item, error) {
	st := Store(cfg)
	items, err := st.List(mailbox.Inbox)
	if err != nil || !cfg.Mailbox.Shared {
		return items, err
	}
	shared, err := st.List(mailbox.Outbox)
	if err != nil {
		return nil, err
	}
	for _, it := range shared {
		if it.For(mailbox.Hub) {
			items = append(items, it)
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Created.Before(items[j].Created) })
	return items, nil
}

// Machines are, on the hub, the machines that share its mailbox: the hub and the edges `setup hub` admitted. When an edge was
// admitted under a name that is not user@machine it cannot be told apart, so it is nil: an item then stays until the retention
// rather than going before that edge took it.
func Machines(cfg *config.Config) []string {
	out, reg := []string{mailbox.Hub}, machines.Of(cfg)
	for _, e := range cfg.Edges {
		if !mailbox.ValidMachine(e.Name) || e.Name == mailbox.Hub {
			return nil
		}
		out = append(out, reg.Name(e.Name)) // it may have another name since it was admitted
	}
	return out
}

// Known reports whether, on the hub, who can be sent something: an edge it admitted or that has ever watched. A hub that notes whom it
// admits nowhere (its keys were authorized by hand) or cannot tell them apart takes any name.
func Known(cfg *config.Config, who string) bool {
	all := Machines(cfg)
	if len(all) < 2 {
		return true
	}
	seen, _ := machines.Of(cfg).List()
	return slices.ContainsFunc(all, func(k string) bool { return mailbox.SameMachine(k, who) }) ||
		slices.ContainsFunc(seen, func(m machines.Machine) bool { return mailbox.SameMachine(m.Name, who) })
}

// Taken takes an item out of the hub's mailbox for the hub: from its inbox it goes; from the shared mailbox it goes once every
// machine it is for took it.
func Taken(cfg *config.Config, it mailbox.Item) error {
	st := Store(cfg)
	if it.Box == mailbox.Outbox {
		_, err := st.Taken(mailbox.Outbox, it.ID, mailbox.Hub, Machines(cfg))
		return err
	}
	return st.Remove(mailbox.Inbox, it.ID)
}

// List returns what waits to be taken, oldest first, with the same gate as `take`: the take policy on an edge, none on the hub.
// Reading it changes and audits nothing.
func List(ctx context.Context, cfg *config.Config, tr transport.Transport) ([]mailbox.Item, error) {
	if cfg.Role == config.RoleHub { // the hub's own inbox: as for `take`, the policy is the edge's opt-in (policy.Check is not asked here)
		return HubItems(cfg)
	}
	if err := policy.Check(cfg.Policy, policy.Take); err != nil {
		return nil, err
	}
	c, err := hubclient.Dial(ctx, tr, mailbox.CapDrop)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if !c.Has(mailbox.CapDrop) {
		return nil, errors.New("the hub does not offer the mailbox: on the hub: gitsi update -publish (and, if it was never set up, gitsi setup hub)")
	}
	return Client(c.RW).List()
}
