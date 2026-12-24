package devstack

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Stop removes the requested roots and stops services outside the remaining dependency closure; with Force, also what that closure
// needs of them.
func (e Engine) Stop(ctx context.Context, roots []string) (s State, err error) {
	release, err := lock(e.Work)
	if err != nil {
		return State{}, err
	}
	defer release()
	s, err = e.Status()
	if err != nil {
		return s, err
	}
	if err := e.recover(ctx, &s); err != nil {
		return s, err
	}
	legacy, legacySource := s.legacyPending()
	if s.Applied == nil && s.Pending == nil {
		return s, nil
	}
	if s.Applied != nil && s.Applied.Environment != e.Env {
		return s, fmt.Errorf("active environment is %s; select it to stop its services", s.Applied.Environment)
	}
	var keep []string
	if len(roots) > 0 {
		if s.Applied == nil {
			return s, fmt.Errorf("the selection has not been applied; stop without --service to clear the failed attempt")
		}
		keep = slices.DeleteFunc(slices.Clone(s.Applied.Requested), func(name string) bool {
			return slices.Contains(roots, name)
		})
	}
	e, err = e.forPlan(ctx, s.Applied, s.Source)
	if err != nil {
		return s, err
	}
	if s.Applied != nil {
		e.Versions = s.Applied.Revisions
	}
	var off, without []string // of this environment: what another hub brought may be about another one
	if s.offEnvironment() == e.Env {
		off, without = s.Off, s.Without
	}
	e.Without = without
	var forced []string
	if e.Force && len(roots) > 0 {
		if forced, err = e.neededBy(ctx, keep, roots); err != nil {
			return s, err
		}
		e.Without = slices.Concat(without, forced)
	}
	next, err := e.Resolve(ctx, keep)
	if err != nil {
		return s, err
	}
	if e.Force {
		for _, item := range next.Components {
			if slices.Contains(roots, item.Name) { // only the routing proxy: the routes need it, not a component
				return s, fmt.Errorf("%s cannot be stopped while the destinations it routes stay (%s): stop them too", item.Name, strings.Join(item.Reasons, ", "))
			}
		}
	}
	if s.Applied != nil {
		for i := range next.Components {
			item := &next.Components[i]
			if version, ok := s.Applied.Services[item.Name]; ok {
				if next.Services == nil {
					next.Services = map[string]ServiceVersion{}
				}
				next.Services[item.Name] = version
			}
			if tree, ok := s.Applied.Worktrees[item.Repo]; ok {
				if next.Worktrees == nil {
					next.Worktrees = map[string]WorktreeVersion{}
				}
				next.Worktrees[item.Repo] = tree
				item.Branch = tree.Branch
			}
		}
	}
	if e.isProxy(&next) {
		if err := e.loadRoutingValues(s.effective); err != nil {
			return s, err
		}
	}
	s.Pending, s.PendingSource, s.Restoration = &next, e.Source, ""
	defer e.rollbackOnError(ctx, &s, &err)
	if err := e.stateStage(&s, "stop", func() error {
		if err := e.begin(ctx, e, &s); err != nil {
			return err
		}
		s.change.Listeners, err = e.prepareListeners(ctx, e, s.Applied, &next, true)
		if err != nil {
			return err
		}
		if len(s.change.Listeners) == 0 {
			kept := remoteComponents(&next)
			for name := range remoteComponents(s.Applied) {
				if _, stays := kept[name]; !stays && !slices.Contains(s.Orphans, name) {
					s.Orphans = append(s.Orphans, name)
				}
			}
		}
		if err := e.save(&s); err != nil {
			return err
		}
		if err := e.switchRoutes(ctx, next, &s, s.effective); err != nil {
			return err
		}
		if err := e.changeListeners(ctx, e, s.change.Listeners, "retire"); err != nil {
			return err
		}
		if legacy != nil {
			old, err := e.forPlan(ctx, legacy, legacySource)
			if err != nil {
				return err
			}
			if err := old.stopServices(ctx, *legacy, e, &next, &s, nil, ""); err != nil {
				return err
			}
		}
		if s.Applied != nil {
			if err := e.stopServices(ctx, *s.Applied, e, &next, &s, nil, s.effective); err != nil {
				return err
			}
		}
		if e.Manifest.Routing != nil && !e.isProxy(&next) {
			if err := e.captureRoutes(&s); err != nil {
				return err
			}
			if err := writeOptional(e.routesMarker(), nil); err != nil {
				return err
			}
			return e.resetRoutes()
		}
		return nil
	}); err != nil {
		return s, err
	}
	if len(keep) == 0 {
		err = e.commitSelection(ctx, &s, nil, "")
	} else {
		for _, name := range roots {
			if (slices.Contains(forced, name) || slices.Contains(s.Applied.Requested, name)) && !slices.Contains(off, name) {
				off = append(slices.Clone(off), name)
			}
		}
		e.stopping = &stoppedNames{off, e.Without}
		err = e.commitSelection(ctx, &s, &next, s.effective)
	}
	return s, err
}

// neededBy returns, of names, what a component that keeps running with keep requires, and warns about each: those are the ones to
// leave out. What only another of names requires comes back with it.
func (e Engine) neededBy(ctx context.Context, keep, names []string) ([]string, error) {
	whole, err := e.Resolve(ctx, keep)
	if err != nil {
		return nil, err
	}
	e.Without = slices.Concat(e.Without, names)
	left, err := e.Resolve(ctx, keep)
	if err != nil {
		return nil, err
	}
	var needed []string
	for _, name := range names {
		var by []string
		for _, item := range whole.Components {
			if slices.Contains(item.Requires, name) && slices.ContainsFunc(left.Components, func(c Planned) bool { return c.Name == item.Name }) {
				by = append(by, item.Name)
			}
		}
		if len(by) > 0 {
			needed = append(needed, name)
			e.report(fmt.Sprintf("Warning: stopping %s although it is required by %s", name, strings.Join(by, ", ")))
		}
	}
	return needed, nil
}
