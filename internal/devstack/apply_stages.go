package devstack

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/par"
)

// The stages of Apply, one method each so a stage can be read and tested on its own.

// validate checks the resolved selection before anything is built or touched. It loads the private values into Apply's own
// engine (hence the pointer): the rollout starts the services with them, and without them Compose falls back to the defaults of
// its files (a TLS directory that does not exist) and the container starts empty.
func (e *Engine) validate(ctx context.Context, p *Plan, roots []string, old Engine, before State) error {
	if err := e.retainDevelopment(p, before.Applied, old); err != nil {
		return err
	}
	if err := e.LoadPrivate(); err != nil {
		return err
	}
	if len(roots) == 0 {
		return nil
	}
	if err := e.checkSelectionOwnership(ctx, *p, old, before); err != nil {
		return err
	}
	if err := e.ResolveVersions(ctx, p); err != nil {
		return err
	}
	p.worktreeRefs = e.worktreeMirrorRefs(ctx, p.Worktrees)
	return e.preflight(ctx, *p)
}

// prepare runs the setup steps, saves the effective Compose files and initializes the routes.
func (e Engine) prepare(ctx context.Context, p *Plan, roots []string, old Engine, s *State) error {
	if len(roots) == 0 {
		return nil
	}
	if err := e.validateHeldImages(ctx, *p, s.change); err != nil {
		return err
	}
	for _, step := range e.Manifest.Setup {
		if err := e.runStep(ctx, step); err != nil {
			return err
		}
	}
	effective, err := e.saveEffective(ctx, p, s.effective, old)
	if err != nil {
		return err
	}
	if s.change.Effective != "" && s.change.Effective != s.effective {
		e.removeEffective(s.change.Effective) // of the kept attempt this one replaces
	}
	s.change.Effective = effective
	if err := e.save(s); err != nil {
		return err
	}
	if e.Manifest.Routing != nil {
		if _, err := os.Stat(e.routesFile()); os.IsNotExist(err) {
			if err := e.captureRoutes(s); err != nil {
				return err
			}
		}
	}
	return e.initRoutes()
}

// changed compares the selection with what runs and answers which components the rollout has to touch. When it cannot compare,
// and for a first deployment, the continuation of a failed one or Force, that is all of them.
func (e Engine) changed(ctx context.Context, p Plan, s *State) func(string) bool {
	all := func(string) bool { return true }
	if pending, _ := s.legacyPending(); e.Force || s.Applied == nil || s.retry || pending != nil && s.change != nil || s.Applied.Environment != e.Env {
		return all
	}
	changes, err := e.changes(ctx, p, s)
	if err != nil {
		e.report("Redeploying everything: " + firstLine(err))
		return all
	}
	affected := map[string]bool{}
	for _, c := range changes {
		if c.Action != "none" && c.Action != "keep" {
			affected[c.Component] = true
			e.report(fmt.Sprintf("Redeploying %s (%s): %s", c.Component, c.Action, c.Reason))
		}
	}
	e.report(fmt.Sprintf("Redeploying %d of %d components", len(affected), len(changes)))
	return func(name string) bool { return affected[name] }
}

// rollout starts infrastructure, switches listeners and routes, starts the services and stops what the new selection retires.
// It leaves alone the components that did not change.
func (e Engine) rollout(ctx context.Context, p *Plan, old Engine, previousPending *Plan, previousSource string, s *State, changed func(string) bool) error {
	early := p.early()
	effective := s.change.Effective
	preserve := map[string]bool{}
	if s.Applied != nil {
		for _, item := range s.Applied.Components {
			if item.Compose != "" && item.Kind != "job" {
				preserve[old.identity(item)] = true
			}
		}
	}
	if err := e.stateStage(s, "infrastructure and jobs", func() error {
		var items []Planned
		for _, item := range p.Components {
			if item.Compose != "" && early[item.Name] && (item.Kind == "job" || changed(item.Name)) { // a job knows if it ran
				items = append(items, item)
			}
		}
		return e.startInfra(ctx, items, s, func(item Planned) bool { return preserve[e.identity(item)] }, effective)
	}); err != nil {
		return err
	}
	if err := e.stateStage(s, "listeners", func() error {
		e.retireOrphans(ctx, s, p)
		changes, err := e.prepareListeners(ctx, old, s.Applied, p, false)
		if err != nil {
			return err
		}
		s.change.Listeners = changes
		if err := e.save(s); err != nil {
			return err
		}
		return e.changeListeners(ctx, old, changes, "activate")
	}); err != nil {
		return err
	}
	if err := e.stateStage(s, "update infrastructure", func() error {
		var items []Planned
		for _, item := range p.Components {
			if item.Compose != "" && item.Kind != "job" && early[item.Name] && preserve[e.identity(item)] && changed(item.Name) {
				items = append(items, item)
			}
		}
		return e.startInfra(ctx, items, s, func(Planned) bool { return false }, effective)
	}); err != nil {
		return err
	}
	if err := e.stateStage(s, "routes", func() error { return e.switchRoutes(ctx, *p, s, "") }); err != nil {
		return err
	}
	if err := e.stateStage(s, "services", func() error {
		var services []Planned
		ready := map[string]bool{}
		for _, item := range p.Components {
			if item.Kind == "service" && !early[item.Name] && (changed(item.Name) || item.Compose == "") {
				services = append(services, item)
			} else {
				ready[item.Name] = true
			}
		}
		return e.startWaves(ctx, services, ready, s, false, func(Planned) string { return effective })
	}); err != nil {
		return err
	}
	if err := e.stateStage(s, "gateway healthchecks", func() error { return e.verifyListeners(ctx, *p) }); err != nil {
		return err
	}
	if err := e.stateStage(s, "stop retired services", func() error {
		if previousPending != nil {
			legacy, err := e.forPlan(ctx, previousPending, previousSource)
			if err != nil {
				return err
			}
			if err := legacy.stopServices(ctx, *previousPending, e, p, s, nil, ""); err != nil {
				return err
			}
		}
		if s.Applied != nil {
			return old.stopServices(ctx, *s.Applied, e, p, s, nil, s.effective)
		}
		return nil
	}); err != nil {
		return err
	}
	if err := e.stateStage(s, "retire listeners", func() error {
		return e.changeListeners(ctx, old, s.change.Listeners, "retire")
	}); err != nil {
		return err
	}
	e.reportStopped(ctx, *p)
	return e.commitSelection(ctx, s, p, s.change.Effective)
}

// serializeProgress makes Progress safe to call from the tasks of a parallel stage, without the messages skip accepts (nil: all
// of them pass). Call it on the stage's own copy of the engine.
func (e *Engine) serializeProgress(skip func(message string) bool) {
	progress := e.Progress
	if progress == nil {
		return
	}
	var out sync.Mutex
	e.Progress = func(message string) {
		if skip != nil && skip(message) {
			return
		}
		out.Lock()
		defer out.Unlock()
		progress(message)
	}
}

// startInfra starts items in their order; those that do not require each other start together, as many as the manifest's parallel
// allows. A job runs alone: it can use anything that comes before it.
func (e Engine) startInfra(ctx context.Context, items []Planned, s *State, preserve func(Planned) bool, effective string) error {
	e.serializeProgress(nil)
	for len(items) > 0 {
		n := 1
		for items[0].Kind != "job" && n < len(items) && items[n].Kind != "job" &&
			!slices.ContainsFunc(items[:n], func(before Planned) bool {
				return slices.Contains(items[n].Requires, before.Name) || slices.Contains(e.behind(items[n].Requires), before.Name)
			}) {
			n++
		}
		batch := items[:n]
		items = items[n:]
		for _, item := range batch {
			if err := e.touch(s, item); err != nil {
				return err
			}
		}
		if err := par.Each(ctx, max(e.Manifest.Parallel, 1), n, func(ctx context.Context, i int) error {
			item := batch[i]
			e.report("Now: " + item.Name)
			begin := time.Now()
			if err := e.start(ctx, item, s, preserve(item), effective); err != nil {
				return err
			}
			if took := time.Since(begin); took >= 3*time.Second { // only what made the row wait
				e.report(fmt.Sprintf("Infra %-30s ready %4.0f s", item.Name, took.Seconds()))
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// reportStopped warns about what the rollout left alone and stopped in the meantime. It does not undo a good deployment for it.
func (e Engine) reportStopped(ctx context.Context, p Plan) {
	containers, err := e.containers(ctx)
	if err != nil {
		return
	}
	for _, item := range p.Components {
		if found := containers[e.identity(item)]; item.Compose != "" && item.Kind != "job" && len(found) > 0 && !allRunning(found) {
			e.report(fmt.Sprintf("Warning: %s: %s; run up again to start it", item.Name, notRunning(found)))
		}
	}
}

// rollbackOnError restores the previous state when a stage failed. With KeepOnFailure, what already runs stays: the
// transaction and its rollback data are kept, and the next up continues it.
func (e Engine) rollbackOnError(ctx context.Context, s *State, err *error) {
	if *err == nil {
		return
	}
	if e.KeepOnFailure && s.change != nil && len(s.change.Touched) > 0 {
		s.Kept = true
		e.report("Keeping what was deployed: run up again to retry what failed, or devstack stop to go back")
		*err = errors.Join(*err, e.save(s))
		return
	}
	*err = errors.Join(*err, e.recover(ctx, s))
}

// KeptFor reports whether a failed up left its deployment running in this environment, for the next up to continue.
func (s State) KeptFor(environment string) bool {
	return s.Kept && s.change != nil && s.Pending != nil && s.Pending.Environment == environment
}

// Roots adds to a requested selection what is already deployed, or kept from a failed up, in this environment.
func (s State) Roots(environment string, roots []string) []string {
	if s.Applied != nil && s.Applied.Environment == environment {
		roots = slices.Concat(roots, s.Applied.Requested)
	}
	if s.Kept && s.Pending != nil && s.Pending.Environment == environment {
		roots = slices.Concat(roots, s.Pending.Requested)
	}
	roots = slices.Clone(roots)
	slices.Sort(roots)
	return slices.Compact(roots)
}

// LeaveOff splits a selection in what starts and what stays off because it was stopped by name, unless it is named again. A
// selection with nothing else in it than what every one includes starts whole, and so does one of another environment, where nothing was stopped.
func (e Engine) LeaveOff(s State, roots, named []string) (on, off []string) {
	if s.offEnvironment() != e.Env {
		return roots, nil
	}
	for _, name := range roots {
		if slices.Contains(s.Off, name) && !slices.Contains(named, name) {
			off = append(off, name)
		} else {
			on = append(on, name)
		}
	}
	if !slices.ContainsFunc(on, func(name string) bool { return !slices.Contains(e.Manifest.Always, name) }) {
		return roots, nil
	}
	return on, off
}

// offEnvironment is the environment Off and Without are about: of what another hub deployed, when they came with it.
func (s State) offEnvironment() string {
	if s.BroughtPlan != nil {
		return s.BroughtPlan.Environment
	}
	if s.Applied != nil {
		return s.Applied.Environment
	}
	return ""
}

// LeaveOut is e without what was stopped in its environment although something needs it, except what an up of named starts again.
func (e Engine) LeaveOut(s State, named []string) Engine {
	e.Without = nil
	if s.offEnvironment() != e.Env {
		return e
	}
	named = s.Roots(e.Env, named) // a kept attempt goes on with what it was asked for
	e.Without = slices.DeleteFunc(slices.Clone(s.Without), func(name string) bool { return slices.Contains(named, name) })
	return e
}

// continueKept puts the listeners back as they were before the kept attempt, so this one records that same starting point.
func (e Engine) continueKept(ctx context.Context, old Engine, s *State) error {
	if err := e.changeListeners(ctx, old, s.change.Listeners, "restore"); err != nil {
		return err
	}
	s.change.Listeners = nil
	return e.save(s)
}
