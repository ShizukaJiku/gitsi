package drop

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/archive"
	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

func (m mod) send(ctx context.Context, env *module.Env, args []string) error {
	if env.Config.Role == config.RoleHub {
		return m.hubSend(ctx, env, args)
	}
	o, err := parseSend(env, args, false)
	if err != nil {
		return err
	}
	if o.queued {
		return m.queued(ctx, env, o)
	}
	// The clipboard is read before connecting: when it is empty no SSH connection is spent.
	clipContent, err := m.readClip(ctx, env, &o)
	if err != nil {
		return err
	}
	// Everything that can be validated without connecting is validated first: a usage error or a typo must not cost an SSH connection.
	if clipContent == nil {
		if err := checkSendArgs(o.paths, o.text, o.name, o.exclude); err != nil {
			return err
		}
	}

	// It connects before packing: that tells whether the hub accepts compressed folders, and a connection failure does not cost a packing.
	c, closeSession, away := m.dial(ctx, env)
	if away != nil && !unanswered(ctx, away) {
		return away
	}
	defer closeSession()

	var srcs []*source
	if clipContent != nil {
		s, cerr := fromClipboard(*clipContent, time.Now())
		if cerr != nil {
			return cerr
		}
		srcs = []*source{s}
	} else {
		endPack := env.Progress().Phase("Packing and compressing") // only announced when slow: fast work does not clutter the output
		srcs, err = sources(o.paths, o.text, o.name, env.Stdin, archive.Options{Exclude: o.exclude, Gzip: true})
		endPack()
		if err != nil {
			return err
		}
	}
	defer func() {
		for _, s := range srcs {
			s.Close()
		}
	}()

	if err := checkUncompressed(srcs); err != nil { // before the first Put: a batch must not be left half done
		return err
	}
	for _, s := range srcs {
		if s.Excluded > 0 {
			fmt.Fprintf(env.Stderr, "%s: %d item(s) left out by -exclude or .gitsiignore\n", s.Name, s.Excluded)
		}
	}
	if away != nil {
		return keepUnsent(ctx, env, srcs, o.to, away)
	}
	c.To = o.to
	for _, s := range srcs {
		var it mailbox.Item
		var err error
		if s.SHA256 != "" {
			it, err = mailbox.ItemFromSum(s.Kind, s.Name, s.SHA256, s.Size)
		} else {
			endHash := env.Progress().Phase("Hashing " + s.Name)
			it, err = mailbox.NewItem(s.Kind, s.Name, s.R, s.Size)
			endHash()
		}
		if err != nil {
			return err
		}
		it.Enc = s.Enc
		if _, err := c.Put(ctx, it, s.R, transfer(env, s.Name, s.Size, "verifying on the hub")); err != nil {
			return fmt.Errorf("%s: %w (the command can be repeated: it resumes)", s.Name, err)
		}
		_ = policy.Audit(env.Config.Policy, "send", fmt.Sprintf("kind=%s name=%s size=%d id=%s", it.Kind, it.Name, it.Size, it.ID))
		fmt.Fprintf(env.Stdout, "Sent: %s (%s, %s)  id %s%s\n", it.Name, it.Kind, human(it.Size), it.ID, forWhom(o.to))
		if err := replaceUnsent(env, it.ID); err != nil {
			fmt.Fprintf(env.Stderr, "Warning: %s may be sent again to whom it was for before: %v\n", it.Name, err)
		}
	}
	if err := m.sendUnsent(ctx, env, c); err != nil && !errors.Is(err, errSending) { // what was asked for is done
		fmt.Fprintf(env.Stderr, "Some of what was waiting to be sent is still here: %v\n", err)
	}
	return nil
}
