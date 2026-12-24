package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"time"
)

// MirrorRef identifies the mirror revision seen while a local build is active.
type MirrorRef struct {
	Branch string `json:"branch"`
	Commit string `json:"commit"`
}

type appliedBuildSources struct {
	Manifest Manifest
	Inputs   map[string]string
}

const buildSourcesFile = ".build-sources.json"

func (e Engine) saveBuildSources(dir string, p Plan) error {
	if len(p.buildInputs) == 0 {
		return nil
	}
	sources := appliedBuildSources{Manifest: e.Manifest, Inputs: p.buildInputs}
	data, err := json.Marshal(sources)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, buildSourcesFile), data, 0o600)
}

func retainWorktreeRefs(p *Plan, refs map[string]MirrorRef) map[string]MirrorRef {
	if p == nil {
		return nil
	}
	kept := make(map[string]MirrorRef)
	for _, item := range p.Components {
		if ref, ok := refs[item.Repo]; ok && p.ServiceSource(item).Hold {
			kept[item.Repo] = ref
		}
	}
	return kept
}

// Record the mirror before a worktree build so the first watcher poll can see advances during or after that build.
func (e Engine) worktreeMirrorRefs(ctx context.Context, worktrees map[string]WorktreeVersion) map[string]MirrorRef {
	if e.Bridge == "" || len(worktrees) == 0 {
		return nil
	}
	e.Worktrees = nil
	refs := make(map[string]MirrorRef)
	for _, name := range sortedKeys(worktrees) {
		// A local build remains available when there is no mirror to follow yet.
		mirror, _ := e.mirrorLocation(name)
		if _, err := os.Stat(filepath.Join(mirror, "HEAD")); err != nil {
			continue
		}
		plan := Plan{Revisions: map[string]string{name: ""}}
		if err := e.ResolveVersions(ctx, &plan); err == nil {
			refs[name] = MirrorRef{Branch: e.Manifest.Repositories[name].Branch, Commit: plan.Revisions[name]}
		}
	}
	return refs
}

// Watch applies changes from selected mirror refs to the active profile.
func (e Engine) Watch(ctx context.Context, out io.Writer) error {
	if e.Bridge == "" {
		return errors.New("devstack watch requires the hub's mirror directory")
	}
	release, err := lock(filepath.Join(e.Work, ".watch", e.Env))
	if err != nil {
		return fmt.Errorf("acquire devstack watcher for %s: %w", e.Env, err)
	}
	defer release()
	fmt.Fprintf(out, "Watching applied devstack %s (%s) for new mirror revisions.\n", e.Manifest.Project, e.Env)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	var attempted, lastError string
	for {
		cycle, cancel := context.WithTimeout(ctx, 2*time.Hour)
		next, err := e.refreshMirrors(cycle, attempted, out)
		cancel()
		attempted = next
		if err == nil {
			lastError = ""
		} else if err.Error() != lastError {
			lastError = err.Error()
			fmt.Fprintln(out, "devstack watch:", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func (e Engine) refreshMirrors(ctx context.Context, attempted string, out io.Writer) (_ string, err error) {
	release, err := lock(e.Work)
	if err != nil {
		return attempted, err
	}
	defer release()
	s, err := e.Status()
	if err != nil {
		return attempted, err
	}
	if s.Applied == nil || s.Applied.Environment != e.Env || len(s.Applied.Revisions) == 0 {
		return "", nil
	}
	if s.KeptFor(e.Env) {
		return attempted, nil // up --keep-on-failure left it to be looked at
	}
	if s.change != nil {
		if err := e.recover(ctx, &s); err != nil {
			return attempted, err
		}
	}
	if s.effective == "" {
		return attempted, errors.New("run up once with this build of Gitsi to record the applied build sources")
	}
	data, err := os.ReadFile(filepath.Join(e.Work, s.effective, buildSourcesFile))
	if errors.Is(err, os.ErrNotExist) {
		return attempted, errors.New("run up once with this build of Gitsi to record the applied build sources")
	}
	if err != nil {
		return attempted, err
	}
	var sources appliedBuildSources
	if err := json.Unmarshal(data, &sources); err != nil {
		return attempted, fmt.Errorf("read applied build sources: %w", err)
	}
	e.Manifest, e.Source, e.Worktrees = sources.Manifest, s.Source, nil
	next, changed, err := e.mirrorChanges(ctx, &s, out)
	if len(changed) == 0 {
		return "", err
	}
	probeErr := err
	key := fingerprint([]any{s.Source, s.effective, s.Applied.Revisions, changed})
	if key == attempted {
		return attempted, probeErr
	}
	var affected []Planned
	for _, item := range next.Components {
		ref, updated := changed[item.Repo]
		before := s.Applied.ServiceSource(item)
		if !updated || before.Hold || before.Commit == ref.Commit {
			continue
		}
		item.Branch = ref.Branch
		c := e.Manifest.Components[item.Name]
		hash, err := hashInputs(e.Source, c.Build.projectInputs())
		if err != nil {
			return key, errors.Join(probeErr, componentFailure(item.Name, err))
		}
		if hash != sources.Inputs[item.Name] {
			return key, errors.Join(probeErr, componentFailure(item.Name, errors.New("build inputs changed; apply them explicitly with up")))
		}
		affected = append(affected, item)
	}
	err = e.applyMirrorChanges(ctx, &s, next, affected)
	if err == nil {
		for _, name := range sortedKeys(changed) {
			ref := changed[name]
			fmt.Fprintf(out, "%s/%s updated to %s\n", name, ref.Branch, ref.Commit)
		}
	}
	return key, errors.Join(probeErr, err)
}

func (e Engine) mirrorChanges(ctx context.Context, s *State, out io.Writer) (Plan, map[string]MirrorRef, error) {
	next := *s.Applied
	next.Revisions = maps.Clone(s.Applied.Revisions)
	next.Services = maps.Clone(s.Applied.Services)
	changed, notices := map[string]MirrorRef{}, map[string]MirrorRef{}
	seen := retainWorktreeRefs(s.Applied, s.mirrorSeen)
	var problems []error
	for _, name := range sortedKeys(next.Revisions) {
		read := Plan{Revisions: map[string]string{name: ""}}
		if err := e.ResolveVersions(ctx, &read); err != nil {
			problems = append(problems, err)
			continue
		}
		ref := MirrorRef{Branch: e.Manifest.Repositories[name].Branch, Commit: read.Revisions[name]}
		protected, update := false, false
		for _, item := range s.Applied.Components {
			if item.Repo != name {
				continue
			}
			version := s.Applied.ServiceSource(item)
			if version.Hold {
				protected = true
				continue
			}
			if version.Commit != ref.Commit {
				update = true
			}
			if override, exists := next.Services[item.Name]; exists {
				override.Commit, override.Branch = ref.Commit, ref.Branch
				next.Services[item.Name] = override
			}
		}
		if protected {
			if previous, exists := seen[name]; exists && previous != ref {
				notices[name] = ref
			}
			seen[name] = ref
		}
		if update {
			next.Revisions[name], changed[name] = ref.Commit, ref
		}
	}
	if !maps.Equal(seen, s.mirrorSeen) {
		s.mirrorSeen = seen
		s.MirrorNotices = retainWorktreeRefs(s.Applied, s.MirrorNotices)
		maps.Copy(s.MirrorNotices, notices)
		if err := e.save(s); err != nil {
			return next, nil, errors.Join(errors.Join(problems...), err)
		}
	}
	for _, name := range sortedKeys(notices) {
		ref := notices[name]
		fmt.Fprintf(out, "%s/%s reached %s; the local worktree build is active\n", name, ref.Branch, ref.Commit)
	}
	return next, changed, errors.Join(problems...)
}

func (e Engine) applyMirrorChanges(ctx context.Context, s *State, next Plan, affected []Planned) (err error) {
	if err := e.LoadPrivate(); err != nil {
		return err
	}
	s.Pending, s.PendingSource, s.Restoration = &next, s.Source, ""
	defer e.rollbackOnError(ctx, s, &err)
	if err := e.stateStage(s, "mirror preparation", func() error { return e.begin(ctx, e, s, affected...) }); err != nil {
		return err
	}
	if err := e.stateStage(s, "mirror build", func() error {
		build := next
		build.Components = affected
		return e.build(ctx, build, s)
	}); err != nil {
		return err
	}
	if err := e.stateStage(s, "mirror services", func() error {
		for _, item := range affected {
			if err := e.touch(s, item); err != nil {
				return err
			}
			if err := e.start(ctx, item, s, false, s.effective); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return e.commitSelection(ctx, s, &next, s.effective)
}
