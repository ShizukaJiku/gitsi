package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/prompt"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// `gitsi move here -force` takes the place of a hub that is lost (docs/DECISIONS.md, D56). That hub did not hand over, so when it
// comes back there are two: the one with the earlier term stands down as soon as either sees the other, which the periodic copy to
// the reserves does (settle).

const moveYieldOp = "setup.move-yield"

func forceHere(ctx context.Context, env *module.Env, home string, dry, yes bool) error {
	cfg, out := env.Config, env.Stdout
	end := env.Progress().Phase("Looking for the hub")
	cause := env.CallHub(ctx, moveProgressOp, nil, &moveProgress{}, nil)
	end()
	if cause == nil {
		return errors.New("the hub answers. Without -force nothing is lost: gitsi move here")
	}
	_, moved := movedTo(cause)
	hub, latest, err := followHub(ctx, cfg, cause, dry || moved)
	if ctx.Err() != nil { // what was cut looks like a hub that does not answer
		return ctx.Err()
	}
	unreached := err
	switch {
	case dry && hub != "":
		fmt.Fprintf(out, "The hub is %s now, and any other command makes this machine use it: there is no hub to replace.\n\nNothing was changed (-dry-run).\n", watch.Printable(hub, 100))
		return nil
	case dry && err != nil && !noAnswer(err):
		return errors.New(err.Error()) // only its text: the caller follows the hub an error names
	case moved && !noAnswer(err):
		return cause // the hub is another machine, or this one already: following it settles it
	case hub != "":
		return errors.Join(fmt.Errorf("the hub is %s now, and this machine already uses it: nothing else was changed", watch.Printable(hub, 100)), err)
	case err != nil && !noAnswer(err):
		return err
	case !moved && !silent(cause):
		return fmt.Errorf("%s answers, although not as a hub should. Turn it off first, so that there are not two hubs: %w", cfg.Hub.Host, cause)
	}
	self, err := machines.LocalID()
	if err != nil {
		return err
	}
	copies, err := machines.Of(cfg).Copies()
	if err != nil {
		return err
	}
	last := copies[self]
	if last.At.IsZero() {
		return errors.New("this machine has no complete copy of what the hub holds, so it cannot take its place")
	}
	known, err := machines.KnownMandate()
	if err != nil {
		return err
	}
	lost, before := last.From, cfg.Hub
	name, how := before.User+"@"+before.Host, hubAsReserve(before, home)
	// it replaced the one this machine uses, and does not answer either. With the term of the copy, it was cut while it made its first one
	unknown := latest.Term > known.Term && (latest.Term > last.Term || latest.Term == last.Term && latest.Hub.ID != last.From.ID)
	if unknown && unreached == nil { // another process changed this machine's hub while it was looked for
		return errors.New("this machine uses another hub since a moment ago: nothing was changed. If that one is lost too, run it again")
	}
	if unknown {
		name, how = latest.Hub.Label(), latest.Hub.Reserve
	}
	fmt.Fprintf(out, "The hub (%s) does not answer. This machine can take its place with its last copy, of %s (%s).\n", name, last.At.Local().Format("2006-01-02 15:04"), progress.Ago(time.Now(), last.At))
	fmt.Fprintln(out, "  Not in the copy: what was done on the hub since then, its waiting mailbox items, containers, images and volumes.")
	fmt.Fprintln(out, "  When that machine is back it becomes an edge by itself, and sets aside what only it has.")
	term := max(known.Term, last.Term, latest.Term)
	if unknown {
		lost = latest.Hub
		fmt.Fprintf(out, "  How it was asked: %s\n", watch.Printable(unreached.Error(), 500)) // a tunnel whose access expired looks the same
		fmt.Fprintln(out, "  Warning: the copy is from before the last change of hub")
	} else if last.Term > known.Term { // the copy is of a later hub than the one this machine still used
		all, err := machines.KnownReserves()
		if err != nil {
			return err
		}
		name, how = lost.Label(), machines.Reserve{}
		if i := slices.IndexFunc(all, func(m machines.Machine) bool { return m.ID == lost.ID }); i >= 0 {
			how = all[i].Reserve
		}
	} else if known.Hub.ID != "" && known.Hub.ID != self && known.Hub.ID != lost.ID {
		lost = machines.Machine{ID: known.Hub.ID, Name: name}
		fmt.Fprintln(out, "  Warning: the copy is from before the last change of hub")
	}
	if before.TunnelHost != "" && cfg.Reserve.TunnelHost == "" {
		fmt.Fprintln(out, "  Warning: this machine has no tunnel, so the edges on other networks will not reach the hub (docs/TUNNEL.md)")
	}
	var names []string
	for _, e := range cfg.Edges {
		names = append(names, e.Name)
	}
	if len(names) > 0 {
		fmt.Fprintln(out, watch.Printable("  These log in here, as the last 'gitsi setup hub -reserve' left them: "+strings.Join(names, ", ")+". To remove one the hub had removed since: gitsi setup hub rm <name>", 2000))
	}
	fmt.Fprintln(out, "  If the hub works and it is this machine that has no network, do not go on: the work done there would be set aside.")
	if dry {
		fmt.Fprintln(out, "\nNothing was changed (-dry-run).")
		return nil
	}
	if !yes && !prompt.Confirm(env.Stdin, out, "Continue?") || ctx.Err() != nil {
		return errors.New("cancelled: nothing was changed")
	}
	lay, _, err := ownPlaces(cfg)
	if err != nil {
		return err
	}
	if err := publishOwn(cfg); err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	mail := filepath.FromSlash(lay.Mailbox)
	aside := asideOf(mail)
	// What a move that was cut left here may be on the lost hub too, so it is not handed out again. It may also be the only one.
	arrived, cerr := waitingMail(mail)
	if arrived > 0 || cerr != nil {
		if err := machines.Of(cfg).KeepCopy(self, func(c *machines.Copy) { c.Kept = union(c.Kept, aside) }); err != nil {
			return fmt.Errorf("nothing was changed: %w", err)
		}
	}
	if err := moveIfThere(mail, aside); err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	if err := takeOver(ctx, cfg, term+1); err != nil {
		return err
	}
	_ = policy.Audit(cfg.Policy, "hub.force", fmt.Sprintf("%s, copy of %s", name, last.At.Format(time.RFC3339)))
	fmt.Fprintln(out, "\nDone. This machine is the hub, and the other edges follow it by themselves.")
	if arrived > 0 || cerr != nil {
		fmt.Fprintf(out, "  %d mailbox items that a move cut halfway had brought are set aside, in %s\n", arrived, aside)
	}
	if err = how.Valid(); err == nil {
		err = machines.Of(cfg).SetReserve(lost, how)
	}
	if err != nil {
		fmt.Fprintf(out, "  %s will not be told: when it is back, make it an edge there with gitsi setup edge (%s)\n", name, watch.Printable(err.Error(), 300))
	}
	fmt.Fprintln(out, "  To publish gitsi for edges of other systems: gitsi update")
	fmt.Fprintln(out, "  Its devstack is not running here: gitsi devstack up builds the images this machine lacks")
	return nil
}

// settle decides between two hubs, when the machine this one is about to copy to is a hub too. It returns true when this machine is
// not the hub any more.
func (w *hubMove) settle(ctx context.Context) (bool, error) {
	me, err := machines.LocalID()
	if err != nil {
		return false, err
	}
	var st hubState
	if err := w.hub.call(ctx, w.env, moveStateOp, stateArgs{Me: me}, &st); err != nil || !st.Hub {
		return false, err
	}
	known, err := machines.KnownMandate()
	if err != nil {
		return false, err
	}
	if st.Term > known.Term {
		return true, w.standDown(ctx)
	}
	return false, w.hub.call(ctx, w.env, moveYieldOp, yieldArgs{ID: me}, nil)
}

type yieldArgs struct {
	ID string `json:"id"` // the hub of now
}

// hubMoveYield is asked by a machine that took this one's place. Its word is not enough: it must be a reserve this hub knows, which
// it logs in to, and say there that it is the hub with a later term.
func hubMoveYield(ctx context.Context, env *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
	var a yieldArgs
	if err := hubop.Args(raw, &a); err != nil {
		return nil, err
	}
	list, err := machines.Of(env.Config).Reserves("")
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(m machines.Machine) bool { return m.ID == a.ID })
	if i < 0 {
		return nil, &hubop.Error{Code: hubop.CodeForbidden, Message: "this hub does not know that machine as a possible hub"}
	}
	release, err := machines.LockCopies(yieldWait)
	if err != nil {
		return nil, err
	}
	defer release()
	w := &hubMove{env: env, p: moveProgress{To: list[i]}}
	if err := w.dial(ctx); err != nil {
		return nil, err
	}
	return struct{}{}, w.standDown(ctx)
}

// yieldWait is how long it waits for a copy in progress. A variable for tests.
var yieldWait = time.Minute

// standDown makes this hub an edge of the one that took its place while it was off. What that one lacks is set aside first: from
// then on what this machine holds is a copy of the other's, which follows it exactly.
func (w *hubMove) standDown(ctx context.Context) error {
	h, st, err := w.compare(ctx, false)
	if err != nil {
		return err
	}
	known, err := machines.KnownMandate()
	if err != nil {
		return err
	}
	if !st.Hub || st.Term <= known.Term {
		return fmt.Errorf("two machines are the hub, this one and %s, and neither replaced the other. Choose one, and on the other: gitsi setup edge", w.p.To.Label())
	}
	todo, projects := h.missingIn(st), map[string]bool{}
	for _, p := range todo.projects {
		projects[p.Name] = true
	}
	for _, file := range todo.files {
		if rel, ok := strings.CutPrefix(file, projectPrefix); ok {
			name, _, _ := strings.Cut(rel, "/")
			projects[name] = true
		}
	}
	lay, at, err := ownPlaces(w.env.Config)
	if err != nil {
		return err
	}
	only := map[string][]string{at.devstack: slices.Sorted(maps.Keys(projects))}
	for _, name := range todo.repos {
		only[at.repos] = append(only[at.repos], name+".git")
	}
	file, err := moveRecord()
	if err != nil {
		return err
	}
	release, err := fsx.Lock(file+".lock", 5*time.Second)
	if err != nil {
		return err
	}
	defer release()
	w.p.Term = st.Term
	if err := w.beginLeaving(); err != nil {
		return err
	}
	if mail, err := waitingMail(filepath.FromSlash(lay.Mailbox)); mail > 0 || err != nil {
		if err := w.kept(filepath.FromSlash(lay.Mailbox) + w.p.Aside); err != nil {
			return err
		}
	}
	if err := w.demote(ctx, st.You); err != nil {
		return err
	}
	// it is an edge from here on, and finishLeaving does what a cut leaves undone
	_, err = machines.KeepMandate(machines.Mandate{Term: st.Term, Hub: w.p.To})
	w.tell("the mandate", err)
	_ = policy.Audit(w.env.Config.Policy, "hub.stand-down", fmt.Sprintf("%s@%s term %d", w.p.To.Reserve.User, w.p.To.Reserve.Host, st.Term))
	_ = w.endLeaving(ctx, only)
	return nil
}

func waitingMail(root string) (n int, err error) {
	for _, box := range []mailbox.Box{mailbox.Inbox, mailbox.Outbox} {
		items, lerr := (&mailbox.Store{Root: root}).List(box)
		n, err = n+len(items), errors.Join(err, lerr)
	}
	return n, err
}
