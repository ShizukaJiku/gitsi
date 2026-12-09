// Package mailview reads the mailbox this machine takes from, typed and in the process: on the edge the hub's outbox over a session
// of its own, on the hub the inbox in its folder. `take` and the tray menu share the place where the mailbox lives (Store), and
// the tray reads the list here instead of running `gitsi take -list` as a child (plan 2.0, Q6; docs/DECISIONS.md, D27).
package mailview

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// Store is THIS machine's mailbox (the hub's): it lives where the hub decides (layout.ForHub), never where an edge asks.
func Store(cfg *config.Config) *mailbox.Store {
	home, _ := os.UserHomeDir()
	return &mailbox.Store{Root: filepath.FromSlash(layout.ForHub(cfg, home).Mailbox)}
}

// List returns what waits to be taken, oldest first, with the same gate as `take`: the take policy on an edge, none on the hub.
// Reading it changes and audits nothing.
func List(ctx context.Context, cfg *config.Config, tr transport.Transport) ([]mailbox.Item, error) {
	if cfg.Role == config.RoleHub { // the hub's own inbox: as for `take`, the policy is the edge's opt-in (policy.Check is not asked here)
		return Store(cfg).List(mailbox.Inbox)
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
	return mailbox.NewClient(c.RW).List()
}
