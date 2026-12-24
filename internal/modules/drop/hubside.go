package drop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/cleanup"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

// hubTake is 'gitsi take' on the hub: it takes out of the inbox what the edge sent, with the same options as on the edge. Plain
// (nothing else) it brings the most recent one to the clipboard.
func (m mod) hubTake(ctx context.Context, env *module.Env, args []string) error {
	hubCleanup(env)
	o, err := parseTake(env, args, "inbox")
	if err != nil {
		return err
	}
	st := store(env.Config)
	items, err := mailview.HubItems(env.Config)
	if err != nil {
		return err
	}
	took := func(it mailbox.Item) error { return mailview.Taken(env.Config, it) }
	items, err = m.takeFrom(ctx, env, o, takeBox{name: "inbox", empty: "There is nothing in the inbox (what the edge sends with 'gitsi send').",
		fetch: func(it mailbox.Item) fetchFunc { return localFetch(st, it) }, del: took}, items)
	if err != nil || len(items) == 0 {
		return err
	}
	if err := os.MkdirAll(o.dir, 0o755); err != nil {
		return err
	}
	failed := 0
	for _, it := range items {
		dest, err := fetchAndPlace(env, it, o.dir, localFetch(st, it))
		if err != nil {
			failed++
			fmt.Fprintf(env.Stderr, "%s (%s): %v\n", it.Name, progress.ShortID(it.ID), err)
			continue
		}
		if it.Kind != mailbox.Text {
			fmt.Fprintf(env.Stdout, "Received: %s -> %s\n", it.Name, dest)
		}
		if !o.keep {
			if err := took(it); err != nil {
				return err
			}
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d item(s) were not received; they stay in the inbox", failed)
	}
	return nil
}

// localFetch copies an item from this hub's mailbox to dir/.gitsi-<id>.part verifying its hash (what is stored may be damaged).
func localFetch(st *mailbox.Store, it mailbox.Item) fetchFunc {
	return func(dir string) (string, error) {
		box := it.Box
		if box == "" {
			box = mailbox.Inbox
		}
		src, _, err := st.Open(box, it.ID)
		if err != nil {
			return "", err
		}
		defer src.Close()
		if err := mailbox.Verify(it, src); err != nil {
			return "", fmt.Errorf("the stored content does not match its hash: %w", err)
		}
		if _, err := src.Seek(0, 0); err != nil {
			return "", err
		}
		part := filepath.Join(dir, ".gitsi-"+it.ID+".part")
		dst, err := os.Create(part)
		if err != nil {
			return "", err
		}
		if _, err := io.Copy(dst, src); err != nil {
			dst.Close()
			os.Remove(part)
			return "", err
		}
		return part, dst.Close()
	}
}

// hubSend is 'gitsi send' on the hub: it leaves content in the outbox for the edge to receive with 'gitsi take'. Plain, it sends
// the clipboard (files or folders copied in Explorer, an image or a text), as on the edge.
func (m mod) hubSend(ctx context.Context, env *module.Env, args []string) error {
	hubCleanup(env)
	o, err := parseSend(env, args, true)
	if err != nil {
		return err
	}
	if o.queued {
		return m.queued(ctx, env, o)
	}
	if o.to, err = recipients(env.Config, o.to); err != nil {
		return err
	}
	content, err := m.readClip(ctx, env, &o)
	if err != nil {
		return err
	}
	var srcs []*source
	if content != nil {
		s, err := fromClipboard(*content, time.Now())
		if err != nil {
			return err
		}
		srcs = []*source{s}
	} else if srcs, err = sources(o.paths, o.text, o.name, env.Stdin, archive.Options{Exclude: o.exclude, Gzip: true}); err != nil {
		return err
	}
	defer func() {
		for _, s := range srcs {
			s.Close()
		}
	}()
	for _, s := range srcs {
		if s.Excluded > 0 {
			fmt.Fprintf(env.Stderr, "%s: %d item(s) left out by -exclude or .gitsiignore\n", s.Name, s.Excluded)
		}
	}
	if err := checkUncompressed(srcs); err != nil {
		return err
	}
	st := store(env.Config)
	for _, s := range srcs {
		it, err := st.AddFor(mailbox.Outbox, s.Kind, s.Enc, s.Name, newSectionReader(s), mailbox.Hub, o.to)
		if err != nil {
			return fmt.Errorf("%s: %w", s.Name, err)
		}
		fmt.Fprintf(env.Stdout, "Left for the edges: %s (%s, %s)  id %s%s\n", it.Name, it.Kind, human(it.Size), it.ID, forWhom(o.to))
	}
	return nil
}

// recipients are the edges to names, by the name the mailbox knows.
func recipients(cfg *config.Config, to []string) ([]string, error) {
	var names []string
	for _, who := range to {
		names = append(names, mailview.Recipient(cfg, who))
	}
	return names, checkRecipients(cfg, names)
}

// checkRecipients validates send -to on the hub: it needs the shared mailbox, and names an admitted edge.
func checkRecipients(cfg *config.Config, to []string) error {
	if len(to) == 0 {
		return nil
	}
	if !cfg.Mailbox.Shared {
		return mailbox.ErrNotShared
	}
	known := mailview.Machines(cfg)
	for _, who := range to {
		if who == mailbox.Hub {
			return errors.New("-to hub: this is the hub; what it leaves is for the edges")
		}
		if known != nil && !slices.ContainsFunc(known, func(k string) bool { return mailbox.SameMachine(k, who) }) {
			return fmt.Errorf("-to %s: not an edge of this hub (%s)", who, strings.Join(known[1:], ", "))
		}
	}
	return nil
}

// hubCleanup applies the hub's retention (mailbox and jobs older than 14 days) at most once per hour.
func hubCleanup(env *module.Env) {
	home, _ := os.UserHomeDir()
	cleanup.HubAuto(layout.ForHub(env.Config, home), time.Now())
}

// pickOne resolves exactly one id (or prefix) among the items.
func pickOne(items []mailbox.Item, ids []string) (mailbox.Item, error) {
	if len(ids) != 1 {
		return mailbox.Item{}, errors.New("usage: gitsi take -show <n|id>")
	}
	got, err := pick(items, ids)
	if err != nil {
		return mailbox.Item{}, err
	}
	return got[0], nil
}

// showItem shows a text (verified against its hash) without taking it out of the mailbox; for a file or a folder, its details.
func showItem(env *module.Env, it mailbox.Item, fetch fetchFunc) error {
	if it.Kind != mailbox.Text {
		fmt.Fprintf(env.Stdout, "%s  %s  %s  %s  (%s)\nNot a text: receive it with  gitsi take %s [-dir D] [-keep]\n",
			it.ID, it.Kind, human(it.Size), it.Name, it.Created.Local().Format("2006-01-02 15:04"), it.ID)
		return nil
	}
	tmp, err := os.MkdirTemp("", "gitsi-show-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	part, err := fetch(tmp)
	if err != nil {
		return err
	}
	f, err := os.Open(part)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = materialize(it, f, "", env.Stdout, mailbox.DefaultMaxSize)
	return err
}

// discard discards items without receiving them. It first resolves every id: if any is missing, it removes none.
func discard(env *module.Env, items []mailbox.Item, ids []string, del func(mailbox.Item) error) error {
	if len(ids) == 0 {
		return errors.New("usage: gitsi take -rm <n|id>; provide one or more message ids")
	}
	got, err := pick(items, ids)
	if err != nil {
		return err
	}
	for _, it := range got {
		if err := del(it); err != nil {
			return err
		}
		fmt.Fprintf(env.Stdout, "Discarded: %s  %s\n", it.ID, it.Name)
	}
	return nil
}
