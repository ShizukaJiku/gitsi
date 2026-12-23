package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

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
	if _, moved := movedTo(cause); moved {
		return cause // the hub is another machine, or this one already: following it settles it
	}
	switch {
	case cause == nil:
		return errors.New("the hub answers. Without -force nothing is lost: gitsi move here")
	case !silent(cause):
		return fmt.Errorf("%s answers, although not as a hub should. Turn it off first, so that there are not two hubs: %w", cfg.Hub.Host, cause)
	}
	if hub, err := FollowHub(ctx, cfg, cause); hub != "" || err != nil {
		if hub == "" {
			return err
		}
		return errors.Join(fmt.Errorf("the hub is %s now, and this machine already uses it: nothing else was changed", watch.Printable(hub, 100)), err)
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
	name := before.User + "@" + before.Host
	fmt.Fprintf(out, "The hub (%s) does not answer. This machine can take its place with its last copy, of %s (%s).\n", name, last.At.Local().Format("2006-01-02 15:04"), progress.Ago(time.Now(), last.At))
	fmt.Fprintln(out, "  Not in the copy: what was done on the hub since then, its waiting mailbox items, containers, images and volumes.")
	fmt.Fprintln(out, "  When that machine is back it becomes an edge by itself, and sets aside what only it has.")
	if known.Hub.ID != "" && known.Hub.ID != self && known.Hub.ID != lost.ID {
		lost = machines.Machine{ID: known.Hub.ID, Name: name}
		fmt.Fprintln(out, "  Warning: the copy is from before the last change of hub")
	}
	if before.TunnelHost != "" && cfg.Reserve.TunnelHost == "" {
		fmt.Fprintln(out, "  Warning: this machine has no tunnel, so the edges on other networks will not reach the hub (docs/TUNNEL.md)")
	}
	fmt.Fprintln(out, "  If the hub works and it is this machine that has no network, do not go on: the work done there would be set aside.")
	if dry {
		fmt.Fprintln(out, "\nNothing was changed (-dry-run).")
		return nil
	}
	if !yes && !prompt.Confirm(env.Stdin, out, "Continue?") {
		return errors.New("cancelled: nothing was changed")
	}
	lay, _, err := ownPlaces(cfg)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if _, err := publishHubSelf(exe, filepath.FromSlash(lay.Binary)); err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	if err := setAside(filepath.FromSlash(lay.Mailbox)); err != nil {
		return fmt.Errorf("nothing was changed: %w", err)
	}
	how := hubAsReserve(before, home)
	if err := takeOver(ctx, cfg, known.Term+1); err != nil {
		return err
	}
	_ = policy.Audit(cfg.Policy, "hub.force", fmt.Sprintf("%s, copy of %s", name, last.At.Format(time.RFC3339)))
	fmt.Fprintln(out, "\nDone. This machine is the hub, and the other edges follow it by themselves.")
	if err := machines.Of(cfg).SetReserve(lost, how); err != nil {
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
	release, err := lockCopies(yieldWait)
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
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	lay, at, err := ownPlaces(w.env.Config)
	if err != nil {
		return err
	}
	mail, mailErr := waitingMail(filepath.FromSlash(lay.Mailbox))
	if err := w.demote(st.You); err != nil {
		return err
	}
	// it is an edge from here on
	_, err = machines.KeepMandate(machines.Mandate{Term: st.Term, Hub: w.p.To})
	w.tell("the mandate", err)
	_ = policy.Audit(w.env.Config.Policy, "hub.stand-down", fmt.Sprintf("%s@%s term %d", w.p.To.Reserve.User, w.p.To.Reserve.Host, st.Term))
	w.tell("the devstack containers could not be stopped", w.stopStacks(ctx, at.devstack))
	w.tell("some folders of the hub could not be renamed", at.becomeEdge())

	var kept []string
	keep := func(live, to, name string) {
		from := filepath.Join(live+reserveSuffix, name)
		if !exists(from) {
			return // still in its place, because the folder is in use: no copy arrives there
		}
		if err := moveIfThere(from, filepath.Join(to, name)); err != nil {
			w.tell("what the new hub lacks could not be set aside: "+from, err)
		} else if !slices.Contains(kept, to) {
			kept = append(kept, to)
		}
	}
	repos, stacks := asideOf(at.repos), asideOf(at.devstack)
	for _, name := range todo.repos {
		keep(at.repos, repos, name+".git")
	}
	for _, name := range slices.Sorted(maps.Keys(projects)) {
		keep(at.devstack, stacks, name)
	}
	to := asideOf(filepath.FromSlash(lay.Mailbox))
	if err := moveIfThere(filepath.FromSlash(lay.Mailbox), to); err != nil {
		w.tell("the mailbox could not be set aside", err)
	} else if mail > 0 || mailErr != nil {
		kept = append(kept, to)
	}
	self, err := machines.LocalID()
	if err == nil {
		// without a date: until the new hub copies here, what this machine holds is not its copy
		err = machines.Of(w.env.Config).KeepCopy(self, func(c *machines.Copy) { *c = machines.Copy{Kept: append(c.Kept, kept...)} })
	}
	w.tell("the list of what was set aside: "+strings.Join(kept, ", "), err)
	w.useHub(ctx, home, lay)
	return nil
}

func waitingMail(root string) (n int, err error) {
	for _, box := range []mailbox.Box{mailbox.Inbox, mailbox.Outbox} {
		items, lerr := (&mailbox.Store{Root: root}).List(box)
		n, err = n+len(items), errors.Join(err, lerr)
	}
	return n, err
}
