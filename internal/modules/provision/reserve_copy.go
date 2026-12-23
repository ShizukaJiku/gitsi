package provision

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/watch"
)

// The hub keeps on each reserve a copy of what it holds, so that `gitsi move here` has little left to copy and a hub that is lost
// does not take everything with it (docs/DECISIONS.md, D55). The hub has no process of its own: the session of an edge that runs
// `gitsi watch` starts this one (watchcmd.HubHandler).

// copyLimit ends a copy that hangs, a periodic one or the first of a move. The next one goes on from what it left. A variable for tests.
var copyLimit = 2 * time.Hour

// copyToReserves is `gitsi __copy-reserves`: it brings up to date the copies that are due.
func copyToReserves(ctx context.Context, env *module.Env, args []string) error {
	if len(args) != 0 {
		return errors.New("gitsi __copy-reserves takes no arguments")
	}
	release, err := machines.LockCopies(0)
	if errors.Is(err, fsx.ErrLocked) {
		return nil // one is being made
	}
	if err != nil {
		return err
	}
	defer release()
	now, err := config.Load() // it may have handed over since this process started
	if err != nil || now.Role != config.RoleHub {
		return err
	}
	*env.Config = *now
	reg := machines.Of(env.Config)
	due, err := reg.CopiesDue(time.Now())
	if err != nil {
		return err
	}
	var errs []error
	for _, m := range due {
		if err := reg.KeepCopy(m.ID, func(c *machines.Copy) { c.Tried = time.Now() }); err != nil {
			return err
		}
		err := copyTo(ctx, env, m)
		if env.Config.Role != config.RoleHub { // that one took its place
			return err
		}
		errs = append(errs, err, reg.KeepCopy(m.ID, func(c *machines.Copy) {
			if c.Error = ""; err != nil {
				c.Error = watch.Printable(err.Error(), 500)
			} else {
				c.At = time.Now()
			}
		}))
	}
	return errors.Join(errs...)
}

func copyTo(ctx context.Context, env *module.Env, m machines.Machine) error {
	ctx, cancel := context.WithTimeout(ctx, copyLimit)
	defer cancel()
	w := &hubMove{env: env, p: moveProgress{To: m}}
	if err := w.dial(ctx); err != nil {
		return err
	}
	if done, err := w.settle(ctx); done || err != nil {
		return err
	}
	return w.copy(ctx, false)
}

// Copied is the line of `gitsi status` about those copies: every reserve's on the hub, and its own on a reserve.
func Copied(_ context.Context, env *module.Env) (string, any, error) {
	reg := machines.Of(env.Config)
	all, err := reg.Copies()
	if err != nil {
		return "", nil, err
	}
	age := func(c machines.Copy) string {
		if c.At.IsZero() {
			return "never copied (it is done while an edge runs gitsi watch)"
		}
		return "copied " + progress.Ago(time.Now(), c.At)
	}
	self, err := machines.LocalID()
	if err != nil {
		return "", nil, err
	}
	kept := slices.DeleteFunc(slices.Clone(all[self].Kept), func(dir string) bool { return !exists(dir) }) // until the user deletes them
	if env.Config.Role != config.RoleHub {
		var parts []string
		if env.Config.Reserve.Host != "" {
			parts = append(parts, "what the hub holds: "+age(all[self]))
		}
		if len(kept) > 0 { // also once it is not a reserve
			parts = append(parts, "it was the hub, and only here are: "+strings.Join(kept, ", "))
		}
		if left := stillLeft(env.Config); len(left) > 0 {
			parts = append(parts, "it was the hub, and these folders are in use, so they could not be set aside: "+strings.Join(left, ", ")+". Close what uses them, and any gitsi command ends it")
		}
		if len(parts) == 0 {
			return "", nil, nil
		}
		return strings.Join(parts, "; "), all[self], nil
	}
	list, err := reg.Reserves("")
	if err != nil || len(list)+len(kept) == 0 {
		return "", nil, err
	}
	var lines []string
	data := map[string]machines.Copy{}
	for _, m := range list {
		c := all[m.ID]
		line := fmt.Sprintf("%s %s", watch.Printable(m.Label(), 80), age(c))
		if c.Error != "" {
			line += "; the last attempt failed: " + watch.Printable(c.Error, 200)
		}
		lines, data[m.Label()] = append(lines, line), c
	}
	if len(kept) > 0 {
		lines = append(lines, "set aside, and only here: "+strings.Join(kept, ", "))
	}
	return strings.Join(lines, "; "), data, nil
}
