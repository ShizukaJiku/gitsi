package drop

// The options of take and send, and the rules between them, are the same on both machines; only the mailbox behind differs.

import (
	"context"
	"errors"
	"flag"
	"fmt"

	"github.com/ShizukaJiku/gitsi/internal/cleanup"
	"github.com/ShizukaJiku/gitsi/internal/clipboard"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

type takeOptions struct {
	dir                              string
	keep, list, last, clip, show, rm bool
	ids                              []string
}

// takeBox is the mailbox take reads from: the hub's outbox on an edge, its inbox on the hub.
type takeBox struct {
	name  string // "outbox" or "inbox"
	empty string // what is said when it holds nothing
	fetch func(mailbox.Item) fetchFunc
	del   func(mailbox.Item) error
	shown func(mailbox.Item) // records a text -show brought here; nil when there is nothing to record
}

// parseTake reads take's options; box is the mailbox's name, for the help.
func parseTake(env *module.Env, args []string, box string) (takeOptions, error) {
	var o takeOptions
	fs := module.NewFlagSet("take", env.Stderr)
	fs.StringVar(&o.dir, "dir", "", `target folder (default Downloads\gitsi)`)
	fs.BoolVar(&o.keep, "keep", false, "do not take the item out of the "+box+" after receiving it")
	fs.BoolVar(&o.list, "list", false, "only list what is in the "+box)
	fs.BoolVar(&o.last, "last", false, "only the "+box+"'s most recent item (without typing its id)")
	fs.BoolVar(&o.clip, "clip", false, "copy to the clipboard instead of saving (text as text; a file or folder to paste); a single item")
	fs.BoolVar(&o.show, "show", false, "show a text without taking it out of the "+box+": take -show <n|id>")
	fs.BoolVar(&o.rm, "rm", false, "discard without receiving: take -rm <n|id>...")
	var err error
	if o.ids, err = module.ParseInterleaved(fs, args); err != nil {
		return o, err
	}
	if len(args) == 0 {
		o.last, o.clip = true, true // plain 'gitsi take' brings the latest to the clipboard
	}
	if o.dir == "" { // resolved here and not as the flag's default, which -h would print as a second, escaped "(default ...)"
		o.dir = cleanup.ReceiveDir()
	}
	if o.last && len(o.ids) > 0 {
		return o, errors.New("-last does not combine with ids: choose one of the two")
	}
	return o, nil
}

// takeFrom does what the options ask with the items of box, except saving to a folder: it returns the items left to save there.
func (m mod) takeFrom(ctx context.Context, env *module.Env, o takeOptions, box takeBox, items []mailbox.Item) ([]mailbox.Item, error) {
	switch {
	case o.show:
		it, err := pickOne(items, o.ids)
		if err != nil {
			return nil, err
		}
		return nil, showItem(env, it, func(dir string) (string, error) {
			part, err := box.fetch(it)(dir)
			if err == nil && box.shown != nil {
				box.shown(it)
			}
			return part, err
		})
	case o.rm:
		return nil, discard(env, items, o.ids, box.del)
	case o.list:
		printItems(env, items)
		return nil, nil
	}
	if len(o.ids) > 0 {
		var err error
		if items, err = pick(items, o.ids); err != nil {
			return nil, err
		}
	}
	if len(items) == 0 {
		fmt.Fprintln(env.Stdout, box.empty)
		return nil, nil
	}
	if o.last {
		items = []mailbox.Item{newest(items)}
	}
	if !o.clip {
		return items, nil
	}
	if len(items) != 1 {
		return nil, fmt.Errorf("-clip copies a single item and there are %d in the %s: use -last or give its id", len(items), box.name)
	}
	it := items[0]
	return nil, m.takeToClipboard(ctx, env, it, o.keep, box.fetch(it), func() error { return box.del(it) })
}

type sendOptions struct {
	name    string
	text    *string // nil without -text
	clip    bool
	exclude excludeFlag
	to      toFlag
	paths   []string
	sending string // the verb of the messages

	queued, list, rm bool // what waits here for the hub, instead of something new
}

// parseSend reads send's options. On the hub nothing travels yet: what it sends is left for the edges.
func parseSend(env *module.Env, args []string, onHub bool) (sendOptions, error) {
	o := sendOptions{sending: "sending"}
	verb, to := "send", "only for these machines: hub, an alias or user@machine, repeatable (with the hub's mailbox.shared; default: every other machine)"
	if onHub {
		o.sending = "leaving"
		verb, to = "leave", "only for these edges (alias or user@machine), repeatable (with mailbox.shared; default: every edge)"
	}
	fs := module.NewFlagSet("send", env.Stderr)
	text := fs.String("text", "", "text to "+verb+"; '-' reads stdin")
	fs.StringVar(&o.name, "name", "", "name of the text item (default text.txt)")
	fs.BoolVar(&o.clip, "clip", false, verb+" the clipboard: files or folders copied in Explorer, an image or a text. It is what plain 'gitsi send' does")
	fs.Var(&o.exclude, "exclude", "when "+o.sending+" a folder, leave out what matches this pattern (e.g. node_modules, *.log); repeatable")
	fs.Var(&o.to, "to", to)
	fs.BoolVar(&o.queued, "queued", false, "send what waits here since the hub did not answer (gitsi watch does it by itself)")
	fs.BoolVar(&o.list, "list", false, "with -queued: only list it")
	fs.BoolVar(&o.rm, "rm", false, "with -queued: discard without sending: send -queued -rm <n|id>...")
	var err error
	if o.paths, err = module.ParseInterleaved(fs, args); err != nil {
		return o, err
	}
	if len(args) == 0 {
		o.clip = true // plain 'gitsi send' sends the clipboard
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "text" {
			o.text = text
		}
	})
	switch {
	case !o.queued && (o.list || o.rm):
		return o, errors.New("-list and -rm go with -queued (what is in the mailbox: gitsi take -list)")
	case o.queued && (o.list && o.rm || o.rm != (len(o.paths) > 0) || o.clip || o.text != nil || o.name != "" || len(o.exclude)+len(o.to) > 0):
		return o, errors.New("usage: gitsi send -queued [-list | -rm <n|id>...]")
	}
	if o.clip && (len(o.paths) > 0 || o.text != nil) {
		return o, errors.New("-clip does not combine with paths or -text")
	}
	if len(o.exclude) > 0 && o.text != nil {
		return o, fmt.Errorf("-exclude only applies when %s folders, not with -text", o.sending)
	}
	return o, nil
}

// readClip reads the clipboard for -clip. Files or folders copied in Explorer become o's paths, to be sent as any other; an image
// or a text is returned.
func (m mod) readClip(ctx context.Context, env *module.Env, o *sendOptions) (*clipboard.Content, error) {
	if !o.clip {
		return nil, nil
	}
	c, err := m.clip(ctx)
	if err != nil {
		return nil, err
	}
	if c.Kind == clipboard.Files {
		o.paths = c.Files
		fmt.Fprintf(env.Stdout, "From the clipboard: %d file(s) or folder(s) copied in Explorer\n", len(o.paths))
		return nil, nil
	}
	if len(o.exclude) > 0 {
		return nil, fmt.Errorf("-exclude only applies when %s folders, and the clipboard holds an image or a text", o.sending)
	}
	return &c, nil
}
