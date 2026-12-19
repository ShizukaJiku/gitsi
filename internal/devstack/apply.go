package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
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
	s.Pending, s.PendingSource, s.Restoration = &p, e.Source, ""
	p.effectiveGroups = map[string]effectiveGroup{}
	if err := e.stateStage(&s, "validate", func() error { return e.validate(ctx, &p, roots, old, before) }); err != nil {
		return s, err
	}
	p.fingerprint = e.deployedFingerprint(ctx, &p)
	changed := e.changed(ctx, p, &s)
	for _, message := range e.outsideHosts(p) {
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
	if s.Restoration == "" && (s.Stage == "infrastructure and jobs" || s.Stage == "routes" ||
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
	s.Applied, s.Pending, s.Source, s.Fingerprint, s.FingerprintParts = next, nil, e.Source, "", nil
	if next != nil {
		s.FingerprintParts = next.fingerprintParts
		s.Fingerprint = next.fingerprint // empty for deployments that are not a plain up (debug, stop): no fast path after them
	}
	s.Stage, s.Failure, s.Component, s.PendingSource, s.Restoration = "", "", "", "", ""
	s.effective, s.change, s.Kept = effective, nil, false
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
		if effective != "" {
			return e.composeEffective(ctx, c, effective, args...)
		}
		return e.compose(ctx, c, args...)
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
		if _, err := compose("run", "--rm", "--no-deps", "-T", c.Service); err != nil {
			return componentFailure(item.Name, fmt.Errorf("initialization job failed: %w", err))
		}
		s.Jobs[item.Name] = key
		return e.save(s)
	}
	args := []string{"up", "-d", "--no-deps", "--no-build", "--wait", "--wait-timeout", "600"}
	if preserve {
		args = append(args, "--no-recreate")
	}
	e.report("Starting " + item.Name + " and checking health")
	if _, err := compose(append(args, c.Service)...); err != nil {
		return componentFailure(item.Name, fmt.Errorf("service failed to start or become healthy: %w%s", err, e.serviceLogs(compose, item.Name, c.Service)))
	}
	if s.Pending != nil {
		if port := s.Pending.Services[item.Name].DebugPort; port != 0 {
			address := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
			// Ask Compose for this service's own mapping: the address is announced only if its container publishes it.
			out, err := compose("port", c.Service, strconv.Itoa(jdwpPort))
			if published := strings.Fields(string(out)); err != nil || !slices.Contains(published, address) {
				seen := "nothing"
				if len(published) > 0 {
					seen = fmt.Sprintf("%q", strings.Join(published, " "))
				}
				return componentFailure(item.Name, fmt.Errorf("the JVM debugger was not announced on %s: Compose service %s publishes its port %d on %s; check that service's ports in its Compose files",
					address, c.Service, jdwpPort, seen))
			}
		}
	}
	return nil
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
		var err error
		e.report("Stopping " + item.Name)
		if effective != "" {
			_, err = e.composeEffective(ctx, c, effective, "stop", c.Service)
		} else {
			_, err = e.compose(ctx, c, "stop", c.Service)
		}
		if err != nil {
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
