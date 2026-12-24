package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"
)

type componentError struct {
	name string
	err  error
}

func (e *componentError) Error() string { return e.name + ": " + e.err.Error() }
func (e *componentError) Unwrap() error { return e.err }

func componentFailure(name string, err error) error {
	if err == nil {
		return nil
	}
	return &componentError{name, err}
}

// RunSetup executes a declared project step using the project's runtime environment.
func (e Engine) RunSetup(ctx context.Context, step Step) error {
	if err := e.LoadPrivate(); err != nil {
		return err
	}
	return e.runStep(ctx, step)
}

func (e Engine) runtimeEnv() map[string]string {
	env := maps.Clone(e.Private)
	if env == nil {
		env = map[string]string{}
	}
	env["GITSI_DEVSTACK_WORKSPACE"] = e.Work
	env["GITSI_DEVSTACK_SOURCE"] = e.Source
	env["GITSI_DEVSTACK_ENV"] = e.Env
	env["GITSI_DEVSTACK_ROUTES"] = filepath.Join(e.Work, "routes")
	return env
}

func (e Engine) compose(ctx context.Context, component Component, args ...string) ([]byte, error) {
	return e.Run(ctx, e.Source, e.runtimeEnv(), nil, append(e.composeArgs(component.Group, false), args...)...)
}

// Apply deploys a plan and records both the last applied selection and any failed stage.
func (e Engine) Apply(ctx context.Context, roots []string, exact bool) (s State, err error) {
	e.traceApply()
	release, err := lock(e.Work)
	if err != nil {
		return State{}, err
	}
	defer release()
	s, err = e.Status()
	if err != nil {
		return s, err
	}
	s.retry = s.KeptFor(e.Env)
	if !s.retry {
		if err := e.recover(ctx, &s); err != nil {
			return s, err
		}
	}
	resolveStarted := time.Now()
	e.report("Resolving the devstack selection")
	before := s
	previousPending, previousSource := before.legacyPending()
	old, err := e.forPlan(ctx, s.Applied, s.Source)
	if err != nil {
		return s, err
	}
	if !exact {
		e = e.LeaveOut(s, roots)
		roots = s.Roots(e.Env, roots)
	}
	p, err := e.Resolve(ctx, roots)
	if err != nil {
		resolveErr := err
		err = e.stateStage(&s, "plan", func() error { return resolveErr })
		return s, err
	}
	if len(roots) > 0 && e.resume(ctx, &p, old, &s, resolveStarted) {
		return s, nil
	}
	s.Pending, s.PendingSource, s.Restoration, s.BroughtTried = &p, e.Source, "", s.BroughtPlan != nil
	p.effectiveGroups = map[string]effectiveGroup{}
	if err := e.stateStage(&s, "authorities", e.writeTrust); err != nil {
		return s, err
	}
	if err := e.stateStage(&s, "validate", func() error { return e.validate(ctx, &p, roots, old, before) }); err != nil {
		return s, err
	}
	p.fingerprint = e.deployedFingerprint(ctx, &p)
	changed := e.changed(ctx, p, &s)
	for _, message := range slices.Concat(e.outsideHosts(p), e.unsentMounts(p), e.trustOverridden(p), e.undeclaredReads(ctx, p)) {
		e.report("Warning: " + message)
	}
	e.reportElapsed("Resolve", resolveStarted)
	s.Kept = false // from here on this is an ordinary transaction again: it rolls back unless it is kept once more
	defer e.rollbackOnError(ctx, &s, &err)
	p.buildInputs = map[string]string{}
	if err := e.stateStage(&s, "record previous selection", func() error {
		if s.retry {
			return e.continueKept(ctx, old, &s)
		}
		if s.Applied == nil {
			return e.begin(ctx, old, &s)
		}
		affected := slices.DeleteFunc(slices.Clone(s.Applied.Components), func(item Planned) bool { return !changed(item.Name) })
		return e.begin(ctx, old, &s, affected...)
	}); err != nil {
		return s, err
	}
	if err := e.stateStage(&s, "build", func() error { return e.build(ctx, p, &s) }); err != nil {
		return s, err
	}
	applyStarted := time.Now()
	defer func() { e.reportElapsed("Apply", applyStarted) }()
	if err := e.stateStage(&s, "prepare", func() error { return e.prepare(ctx, &p, roots, old, &s) }); err != nil {
		return s, err
	}
	return s, e.rollout(ctx, &p, old, previousPending, previousSource, &s, changed)
}

func (s State) legacyPending() (*Plan, string) {
	if s.Kept || s.Restoration == "" && (s.Stage == "infrastructure and jobs" || s.Stage == "routes" ||
		s.Stage == "services" || s.Stage == "stop retired services" || s.Stage == "stop") {
		return s.Pending, s.PendingSource
	}
	return nil, ""
}

func (e Engine) commitSelection(ctx context.Context, s *State, next *Plan, effective string) error {
	return e.stateStage(s, "record applied selection", func() error {
		return e.recordSelection(ctx, s, next, effective)
	})
}

func (e Engine) recordSelection(ctx context.Context, s *State, next *Plan, effective string) error {
	prior := *s
	history, err := e.recordDeployments(ctx, prior, next, effective)
	if err != nil {
		return err
	}
	s.Stage, s.Failure, s.Component, s.PendingSource, s.Restoration = "", "", "", "", ""
	s.effective, s.change, s.Kept = effective, nil, false
	if e.stopping != nil {
		s.Off, s.Without = e.stopping.off, e.stopping.without
	} else if next == nil || s.offEnvironment() != next.Environment {
		s.Off, s.Without = nil, nil // everything of that environment is stopped: the next up starts from the whole selection
	} else {
		started := func(name string) bool { return slices.Contains(next.Requested, name) }
		s.Off, s.Without = slices.DeleteFunc(slices.Clone(s.Off), started), slices.DeleteFunc(slices.Clone(s.Without), started)
	}
	if e.stopping == nil && next != nil { // the listeners of both selections were just set or retired
		used := remoteComponents(prior.Applied)
		maps.Copy(used, remoteComponents(next))
		s.Orphans = slices.DeleteFunc(slices.Clone(s.Orphans), func(name string) bool { _, ok := used[name]; return ok })
	}
	s.BroughtPlan, s.BroughtTried = nil, false
	s.Applied, s.Pending, s.Source, s.Fingerprint, s.FingerprintParts = next, nil, e.Source, "", nil
	if next != nil {
		s.FingerprintParts = next.fingerprintParts
		s.Fingerprint = next.fingerprint // empty for deployments that are not a plain up (debug, stop): no fast path after them
	}
	s.previous = history
	if next != nil && len(s.stopped) > 0 {
		s.stopped = maps.Clone(s.stopped)
		for _, item := range next.Components {
			delete(s.stopped, e.identity(item))
		}
	}
	s.mirrorSeen, s.MirrorNotices = retainWorktreeRefs(next, s.mirrorSeen), retainWorktreeRefs(next, s.MirrorNotices)
	if prior.Applied != nil && next != nil {
		for _, item := range prior.Applied.Components {
			if item.Repo == "" || prior.Applied.ServiceSource(item).Hold {
				continue
			}
			for _, candidate := range next.Components {
				if candidate.Name == item.Name && candidate.Repo == item.Repo && next.ServiceSource(candidate).Hold {
					old := prior.Applied.ServiceSource(item)
					if old.Branch == e.Manifest.Repositories[item.Repo].Branch {
						s.mirrorSeen[item.Repo] = MirrorRef{Branch: old.Branch, Commit: old.Commit}
					}
				}
			}
		}
	}
	if next != nil {
		for name, ref := range retainWorktreeRefs(next, next.worktreeRefs) {
			if _, seen := s.mirrorSeen[name]; !seen {
				s.mirrorSeen[name] = ref
			}
		}
	}
	if err := e.save(s); err != nil {
		*s = prior
		return err
	}
	e.releaseDeployments(ctx, prior, *s)
	e.releaseTransitionImages(ctx, prior.change, s.previous)
	e.prune(ctx, *s)
	return nil
}

// jobKey identifies what a job runs with: its environment, its definition with the values in it, and its image's build.
func (e Engine) jobKey(service map[string]json.RawMessage, item Planned, s *State) string {
	service = maps.Clone(service)
	delete(service, "build") // it names the project's folder
	return fingerprint([]any{e.Env, service, s.Builds[item.Name]})
}

func (e Engine) start(ctx context.Context, item Planned, s *State, preserve bool, effective string) error {
	c := e.Manifest.Components[item.Name]
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	compose := func(args ...string) ([]byte, error) {
		return e.composeIn(ctx, c, effective, args...)
	}
	if item.Kind == "job" {
		model, err := e.readServiceModel(c, effective)
		if err != nil {
			return componentFailure(item.Name, err)
		}
		service, err := model.service(c.Service)
		if err != nil {
			return componentFailure(item.Name, err)
		}
		key := e.jobKey(service, item, s)
		if s.Jobs[item.Name] == key {
			return nil
		}
		e.report("Running initialization job " + item.Name)
		// ending the client does not end the container: one left by a cancelled up would work beside this one
		name := e.composeProject(c.Group) + "-" + c.Service + "-gitsi-job"
		remove := func() {
			clean, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer done()
			// with time to end well: a migration that is killed leaves its lock in the database
			_, _ = e.Run(clean, e.Source, nil, nil, append(e.docker(), "stop", "-t", "30", name)...)
			_, _ = e.Run(clean, e.Source, nil, nil, append(e.docker(), "rm", "-f", name)...)
		}
		remove()
		if _, err := compose("run", "--rm", "--name", name, "--no-deps", "-T", c.Service); err != nil {
			remove()
			return componentFailure(item.Name, fmt.Errorf("initialization job failed: %w", redactedError{err, redactLog([]byte(err.Error()), e.runtimeEnv())}))
		}
		s.Jobs[item.Name] = key
		return e.save(s)
	}
	group := &startGroup{compose: c.Group, effective: effective, items: []Planned{item}}
	if len(e.unhealthy(ctx, group)) > 0 { // waiting for it as it is would fail, also when what changed is what repairs it
		preserve = false
		if err := e.recreate(ctx, group, false); err != nil {
			return componentFailure(item.Name, err)
		}
	}
	args := []string{"up", "-d", "--no-deps", "--no-build", "--wait", "--wait-timeout", "600"}
	if preserve {
		args = append(args, "--no-recreate")
	}
	e.report("Starting " + item.Name + " and checking health")
	if _, err := compose(append(args, c.Service)...); err != nil {
		return componentFailure(item.Name, fmt.Errorf("service failed to start or become healthy: %w%s", err, e.serviceLogs(compose, item.Name, c.Service)))
	}
	return e.checkDebugPort(ctx, item, s, effective)
}

func (e Engine) stopServices(ctx context.Context, prior Plan, next Engine, keep *Plan, s *State, touched map[string]bool, effective string) error {
	if effective == "" {
		if err := e.LoadPrivate(); err != nil {
			return err
		}
	}
	keepServices := map[string]bool{}
	if keep != nil {
		for _, item := range keep.Components {
			if item.Compose != "" {
				keepServices[next.identity(item)] = true
			}
		}
	}
	for i := len(prior.Components) - 1; i >= 0; i-- {
		item := prior.Components[i]
		if item.Compose == "" || item.Kind == "job" {
			continue
		}
		id := e.identity(item)
		if keepServices[id] || touched != nil && !touched[id] {
			continue
		}
		c, ok := e.Manifest.Components[item.Name]
		if !ok {
			return componentFailure(item.Name, errors.New("required to stop previously applied service"))
		}
		if s != nil && touched == nil {
			if err := e.touch(s, item); err != nil {
				return err
			}
		}
		e.report("Stopping " + item.Name)
		if _, err := e.composeIn(ctx, c, effective, "stop", c.Service); err != nil {
			return componentFailure(item.Name, fmt.Errorf("stop: %w", err))
		}
		if s != nil {
			if err := e.recordStoppedContainers(ctx, id, s); err != nil {
				return componentFailure(item.Name, err)
			}
		}
	}
	return nil
}
