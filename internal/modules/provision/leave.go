package provision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/machines"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// What a machine does once it is not the hub any more: its folders lose the hub's names, so that a push from an edge that still uses
// it fails instead of landing where nobody looks. There is no way back by then, so move.json holds what is left to do, and any later
// command ends it (docs/DECISIONS.md, D54).

// beginLeaving notes, while this machine is still the hub, all that endLeaving has to do.
func (w *hubMove) beginLeaving() error {
	lay, at, err := ownPlaces(w.env.Config)
	if err != nil {
		return err
	}
	self, err := machines.LocalID()
	if err != nil {
		return err
	}
	// without a date: what this machine holds is no complete copy of the other's until it says so
	if err := machines.Of(w.env.Config).KeepCopy(self, func(c *machines.Copy) { *c = machines.Copy{Kept: c.Kept} }); err != nil {
		return err
	}
	w.p.State, w.p.Aside = moveLeaving, asideSuffix()
	w.p.Left = []string{at.repos, at.devstack, at.gateway, filepath.FromSlash(lay.Mailbox)}
	return w.p.save()
}

// kept has `gitsi status` name a folder with what may be only here.
func (w *hubMove) kept(dir string) error {
	self, err := machines.LocalID()
	if err != nil {
		return err
	}
	return machines.Of(w.env.Config).KeepCopy(self, func(c *machines.Copy) { c.Kept = union(c.Kept, dir) })
}

// endLeaving leaves the folders of the hub as the copy of a reserve, except what only this machine has (names, by folder), which is
// set aside.
func (w *hubMove) endLeaving(ctx context.Context, only map[string][]string) error {
	return w.leave(ctx, func(dir string) error {
		if len(only[dir]) == 0 {
			return errors.Join(setAside(dir+reserveSuffix), fsx.RenameRetry(dir, dir+reserveSuffix))
		}
		aside := dir + w.p.Aside
		if err := errors.Join(w.kept(aside), setAside(dir+reserveSuffix)); err != nil {
			return err
		}
		if err := fsx.RenameRetry(dir, aside); err != nil {
			return err
		}
		all, err := os.ReadDir(aside)
		for _, e := range all { // what fails here stays aside: the next copy brings it again
			if !slices.Contains(only[dir], e.Name()) {
				err = errors.Join(err, moveIfThere(filepath.Join(aside, e.Name()), filepath.Join(dir+reserveSuffix, e.Name())))
			}
		}
		w.tell("what both machines have", err)
		return nil
	})
}

// leave does what w.p says that is left, putting each folder of the hub away with put.
func (w *hubMove) leave(ctx context.Context, put func(dir string) error) error {
	lay, at, err := ownPlaces(w.env.Config)
	if err != nil {
		return err
	}
	if slices.Contains(w.p.Left, at.devstack) {
		w.tell("the devstack containers could not be stopped", w.stopStacks(ctx, at.devstack))
	}
	if slices.Contains(w.p.Left, at.gateway) {
		w.tell("the hub's gateway could not be stopped", stopHubGateway(ctx))
	}
	var errs []error
	for _, dir := range slices.Clone(w.p.Left) {
		if exists(dir) {
			if dir == filepath.FromSlash(lay.Mailbox) {
				err = moveIfThere(dir, dir+w.p.Aside)
			} else {
				err = put(dir)
			}
			if err != nil {
				errs = append(errs, err)
				continue
			}
		}
		w.p.Left = slices.DeleteFunc(w.p.Left, func(d string) bool { return d == dir })
		errs = append(errs, w.p.save())
	}
	for _, dir := range []string{at.devstack, at.gateway} { // what this machine had as an edge
		if !exists(dir) {
			errs = append(errs, moveIfThere(dir+edgeSuffix, dir))
		}
	}
	err = errors.Join(errs...)
	w.tell("some folders of the hub could not be renamed", err)
	if usesAddress(w.env.Config.Hub, w.p.To.Reserve.Host) { // otherwise it follows a later hub already
		w.useHub(ctx, lay)
	}
	if err == nil {
		w.p.State, w.p.Step = "done", "done"
	}
	return errors.Join(err, w.p.save())
}

// stopHubGateway stops the gateway that serves this machine's devstack as the hub, which goes on after the session that started it.
// The one of a `connect` of this machine as an edge stays.
func stopHubGateway(ctx context.Context) error {
	opts, err := gateway.LocalOptions()
	if err != nil {
		return err
	}
	var status struct{ Role string }
	raw, err := gateway.Call(ctx, opts, gateway.Command{Verb: "status"})
	if err == nil {
		err = json.Unmarshal(raw, &status)
	}
	if err == nil && status.Role == "hub" {
		_, err = gateway.Call(ctx, opts, gateway.Command{Verb: "down"})
	}
	if errors.Is(err, gateway.ErrNotRunning) {
		return nil
	}
	return err
}

// leaving reads what is left to do, when this machine is not the hub any more; the zero value when nothing is.
func leaving(cfg *config.Config) (p moveProgress, running bool, err error) {
	file, err := moveRecord()
	if err != nil || cfg.Role != config.RoleEdge || !exists(file) {
		return moveProgress{}, false, err
	}
	if p, running, err = readMove(); err != nil || p.State != moveLeaving {
		return moveProgress{}, false, err
	}
	return p, running, nil
}

func stillLeft(cfg *config.Config) []string {
	p, running, err := leaving(cfg)
	if err != nil || running {
		return nil
	}
	return slices.DeleteFunc(p.Left, func(dir string) bool { return !exists(dir) })
}

// finishLeaving ends what was left to do. Something may have been pushed meanwhile, and the other machine may have copied here, so
// the folders are set aside whole and `gitsi status` names them.
func finishLeaving(ctx context.Context, env *module.Env) error {
	p, running, err := leaving(env.Config)
	if err != nil || p.State == "" {
		return err
	}
	if running {
		return errors.New("this machine is still ceasing to be the hub: try again in a minute")
	}
	file, err := moveRecord()
	if err != nil {
		return err
	}
	release, err := fsx.Lock(file+".lock", 0)
	if err != nil {
		return err
	}
	defer release()
	if p, err = readMoveFile(file); err != nil || p.State != moveLeaving { // another command just did it
		return err
	}
	if usesAddress(env.Config.Hub, p.To.Reserve.Host) { // otherwise it was paired with another hub since
		if _, err := machines.KeepMandate(machines.Mandate{Term: p.Term, Hub: p.To}); err != nil {
			return err
		}
	}
	w := &hubMove{env: env, p: p}
	err = w.leave(ctx, func(dir string) error {
		return errors.Join(w.kept(dir+p.Aside), fsx.RenameRetry(dir, dir+p.Aside))
	})
	if err != nil {
		return fmt.Errorf("this machine was the hub, and some of its folders are still in use there (gitsi status): %w", err)
	}
	return nil
}

// FinishLeaving is finishLeaving at the start of a command: it says nothing, because `gitsi status` does, and a folder in use is not
// tried again for a minute.
func FinishLeaving(ctx context.Context, cfg *config.Config) {
	if cfg.Role == config.RoleHub {
		_ = stayHub() // the next command tries again
		return
	}
	file, err := moveRecord()
	if err != nil || cfg.Role != config.RoleEdge {
		return
	}
	if info, err := os.Stat(file); err != nil || time.Since(info.ModTime()).Abs() < time.Minute {
		return
	}
	_ = finishLeaving(ctx, &module.Env{Config: cfg, Stdout: io.Discard, Stderr: io.Discard})
}

// stayHub ends what a machine that is still the hub began to cede, when that was cut before it did: it had already written down that
// the hub is the other one, so it would announce no term, and an edge that knows an earlier change would not take it for the hub.
func stayHub() error {
	file, err := moveRecord()
	if err != nil {
		return err
	}
	if p, err := readMoveFile(file); err != nil || p.State != moveLeaving {
		return err
	}
	release, err := fsx.Lock(file+".lock", 0) // whoever is ceding holds it
	if err != nil {
		return err
	}
	defer release()
	p, err := readMoveFile(file)
	if err != nil || p.State != moveLeaving {
		return err
	}
	if cfg, err := config.Load(); err != nil || cfg.Role != config.RoleHub { // it ceded meanwhile
		return err
	}
	known, err := machines.KnownMandate()
	if err != nil {
		return err
	}
	if known.Term == p.Term && known.Hub.ID == p.To.ID {
		self, err := machines.LocalID()
		if err != nil {
			return err
		}
		if _, err := machines.KeepMandate(machines.Mandate{Term: p.Term + 1, Hub: machines.Machine{ID: self}}); err != nil {
			return err
		}
	}
	p.State, p.Error = moveFailed, endedBefore(p.Step)
	return p.save()
}
