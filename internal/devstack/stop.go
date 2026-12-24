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
	e.Without = s.Without
	if e.Force && len(roots) > 0 {
		e.Without = slices.Compact(slices.Sorted(slices.Values(slices.Concat(s.Without, roots))))
		for _, item := range s.Applied.Components {
			if needs := slices.DeleteFunc(slices.Clone(item.Reasons), func(why string) bool { return why == "selected" }); slices.Contains(roots, item.Name) && len(needs) > 0 {
				e.report(fmt.Sprintf("Warning: stopping %s although it is %s", item.Name, strings.Join(needs, ", ")))
			}
		}
	}
	next, err := e.Resolve(ctx, keep)
	if err != nil {
		return s, err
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
			if (e.Force || slices.Contains(s.Applied.Requested, name)) && !slices.Contains(s.Off, name) {
				s.Off = append(s.Off, name)
			}
		}
		s.Without = e.Without
		err = e.commitSelection(ctx, &s, &next, s.effective)
	}
	return s, err
}
