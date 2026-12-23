package drop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/proto"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// What an edge sends while no hub answers waits on the edge, in a mailbox of its own (mailview.Unsent; docs/DECISIONS.md, D59). It goes
// with the next send, with `gitsi send -queued`, or by itself while `gitsi watch` runs.

// dial opens a mailbox session for sending. close may always be called.
func (m mod) dial(ctx context.Context, env *module.Env) (c *mailbox.Client, close func(), err error) {
	sess, err := m.open(ctx, env)
	if err != nil {
		return nil, func() {}, err
	}
	c = mailview.Client(sess.RW)
	c.Abort, c.Share = sess.Close, true
	return c, sess.Close, nil
}

// unanswered says whether err is a hub that does not answer: anything else (a key, a setting) would not fix itself by waiting.
func unanswered(ctx context.Context, err error) bool {
	fe, ok := fault.As(err)
	return ok && ctx.Err() == nil && (fe.Kind == fault.Unreachable || fe.Kind == fault.Timeout)
}

// keepUnsent leaves srcs here until the hub answers.
func keepUnsent(ctx context.Context, env *module.Env, srcs []*source, to []string, why error) error {
	st, err := mailview.Unsent()
	if err != nil {
		return errors.Join(why, err)
	}
	fmt.Fprintf(env.Stderr, "%s\n", watch.Printable(why.Error(), 500))
	for _, s := range srcs {
		it, err := st.AddFor(mailbox.Outbox, s.Kind, s.Enc, s.Name, newSectionReader(s), "", to)
		if err != nil {
			return fmt.Errorf("%s: it was not sent, and it could not be kept to send it later: %w", s.Name, err)
		}
		_ = policy.Audit(env.Config.Policy, "send.keep", fmt.Sprintf("kind=%s name=%s size=%d id=%s", it.Kind, it.Name, it.Size, it.ID))
		fmt.Fprintf(env.Stdout, "Kept here: %s (%s, %s)  id %s%s\n", it.Name, it.Kind, human(it.Size), it.ID, forWhom(to))
	}
	// only now: looking for the hub on other machines may take a while, and what was sent is safe already
	next := "Not sent yet: it goes by itself when the hub answers, while 'gitsi watch' runs, or with the next send. Now: gitsi send -queued"
	if env.Follow != nil {
		if hub, _ := env.Follow(ctx, env.Config, why); hub != "" {
			next = fmt.Sprintf("Not sent yet: the hub is %s now, and this machine already uses it. To send it there: gitsi send -queued", watch.Printable(hub, 100))
		}
	}
	fmt.Fprintln(env.Stdout, next)
	return nil
}

// queued is `gitsi send -queued`.
func (m mod) queued(ctx context.Context, env *module.Env, o sendOptions) error {
	st, err := mailview.Unsent()
	if err != nil {
		return err
	}
	items, err := st.List(mailbox.Outbox)
	switch {
	case err != nil:
		return err
	case o.rm:
		if _, err := pick(items, o.paths); err != nil {
			return errors.New("no such item waits to be sent; see them with: gitsi send -queued -list")
		}
		return discard(env, items, o.paths, func(it mailbox.Item) error { return st.Remove(mailbox.Outbox, it.ID) })
	case len(items) == 0:
		fmt.Fprintln(env.Stdout, "Nothing waits to be sent.")
		return nil
	case o.list:
		printItems(env, items)
		return nil
	case env.Config.Role == config.RoleHub: // it became the hub meanwhile
		return m.sendUnsent(ctx, env, nil)
	}
	c, closeSession, err := m.dial(ctx, env)
	if err != nil {
		return err
	}
	defer closeSession()
	return m.sendUnsent(ctx, env, c)
}

// errSending: another gitsi of this machine (watch, another terminal) is at it.
var errSending = errors.New("another gitsi is sending what waits here")

// sendUnsent sends what waits here, oldest first, through c; on the hub (nil) it leaves it for the edges. What the hub refuses stays,
// and does not stop the rest, nor does what is damaged here.
func (m mod) sendUnsent(ctx context.Context, env *module.Env, c *mailbox.Client) error {
	st, err := mailview.Unsent()
	if err != nil {
		return err
	}
	if items, err := st.List(mailbox.Outbox); err != nil || len(items) == 0 {
		return err
	}
	release, err := fsx.Lock(filepath.Join(st.Root, "sending.lock"), 0)
	if err != nil {
		return errSending
	}
	defer release()
	items, err := st.List(mailbox.Outbox) // the ones the other left
	if err != nil {
		return err
	}
	var refused []error
	for _, it := range items {
		err := sendOne(ctx, env, st, c, it)
		if errors.Is(err, mailbox.ErrBroken) { // the hub refused the one before halfway: this one needs another session
			again, closeSession, derr := m.dial(ctx, env)
			if derr != nil {
				return errors.Join(append(refused, derr)...)
			}
			defer closeSession()
			c = again
			err = sendOne(ctx, env, st, c, it)
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", it.Name, err)
			var re *proto.RemoteError
			if c != nil && !errors.As(err, &re) && !errors.Is(err, errDamaged) {
				return errors.Join(append(refused, err)...) // the connection: the rest would fail too
			}
			refused = append(refused, err)
			continue
		}
		if err := st.Remove(mailbox.Outbox, it.ID); err != nil {
			return err
		}
		_ = policy.Audit(env.Config.Policy, "send", fmt.Sprintf("kind=%s name=%s size=%d id=%s", it.Kind, it.Name, it.Size, it.ID))
		fmt.Fprintf(env.Stdout, "Sent: %s (%s, %s), waiting since %s  id %s%s\n", it.Name, it.Kind, human(it.Size), it.Created.Local().Format("2006-01-02 15:04"), it.ID, forWhom(it.To))
	}
	if len(refused) > 0 {
		return fmt.Errorf("%w\nTo discard one: gitsi send -queued -rm <n|id>", errors.Join(refused...))
	}
	return nil
}

var errDamaged = errors.New("the copy kept here is damaged")

func sendOne(ctx context.Context, env *module.Env, st *mailbox.Store, c *mailbox.Client, it mailbox.Item) error {
	f, _, err := st.Open(mailbox.Outbox, it.ID)
	if err != nil {
		return fmt.Errorf("%w: %w", errDamaged, err)
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || info.Size() != it.Size {
		return errDamaged
	}
	if c == nil {
		to, err := forFormerHub(env.Config, it.To)
		if err != nil {
			return err
		}
		to, err = recipients(env.Config, to)
		if err != nil {
			return err
		}
		_, err = store(env.Config).AddFor(mailbox.Outbox, it.Kind, it.Enc, it.Name, f, mailbox.Hub, to)
		return err
	}
	c.To = it.To
	_, err = c.Put(ctx, mailbox.Item{ID: it.ID, Kind: it.Kind, Name: it.Name, Size: it.Size, SHA256: it.SHA256, Enc: it.Enc}, f, transfer(env, it.Name, it.Size, "verifying on the hub"))
	return err
}

// forFormerHub is to, of an item kept before this machine was the hub: "hub" is the machine that was it then. A mailbox that is not
// shared has no names, so what was only for that one is for the edges.
func forFormerHub(cfg *config.Config, to []string) ([]string, error) {
	i := slices.Index(to, mailbox.Hub)
	if i < 0 {
		return to, nil
	}
	if !cfg.Mailbox.Shared && len(to) == 1 {
		return nil, nil
	}
	self, err := machines.LocalID()
	if err != nil {
		return nil, err
	}
	copies, err := machines.Of(cfg).Copies()
	if err != nil {
		return nil, err
	}
	if name := copies[self].From.Name; name != "" {
		to = slices.Clone(to)
		to[i] = name
	}
	return to, nil
}

// replaceUnsent forgets what waited here and was just sent again: later it would change on the hub who it is for.
func replaceUnsent(env *module.Env, id string) error {
	st, err := mailview.Unsent()
	if err != nil {
		return err
	}
	items, err := st.List(mailbox.Outbox)
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.ID != id {
			continue
		}
		if err := st.Remove(mailbox.Outbox, id); err != nil && !errors.Is(err, fs.ErrNotExist) { // watch may have sent it
			return err
		}
		fmt.Fprintf(env.Stdout, "  it was also waiting here%s: this one replaces it\n", forWhom(it.To))
	}
	return nil
}

// Unsent says, for `gitsi status`, what waits here for the hub to answer; nothing when there is nothing.
func Unsent(context.Context, *module.Env) (string, any, error) {
	st, err := mailview.Unsent()
	if err != nil {
		return "", nil, err
	}
	items, err := st.List(mailbox.Outbox)
	if err != nil || len(items) == 0 {
		return "", nil, err
	}
	return fmt.Sprintf("%d not sent yet, the oldest %s, %s (gitsi send -queued)", len(items), items[0].Name, ageText(time.Since(items[0].Created))),
		map[string]int{"waiting": len(items)}, nil
}
