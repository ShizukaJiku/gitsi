package devstack

import (
	"context"
	"maps"
	"slices"

	"github.com/ShizukaJiku/gitsi/internal/version"
)

// selectionFingerprint identifies everything an applied selection was deployed from: the manifest, the Compose files and build
// inputs, the repositories' commits, the values and this build of Gitsi. It holds no value itself, only a hash. Any input it
// cannot read makes it empty, and an empty one never matches.
func (e Engine) selectionFingerprint(p Plan) string {
	var files []string
	env := e.Manifest.Environments[e.Env]
	files = append(files, env.Values...) // contents count, not only names: an edited override or values file is a change
	for name, group := range e.Manifest.Compose {
		files = append(files, slices.Concat(group.Files, group.Values, env.Overrides[name])...)
	}
	slices.Sort(files)
	composeHash, err := hashInputs(e.Source, slices.Compact(files))
	if err != nil {
		return ""
	}
	builds := map[string]string{}
	for _, item := range p.Components {
		if c := e.Manifest.Components[item.Name]; c.Build != nil {
			if builds[item.Name], err = hashInputs(e.Source, c.Build.projectInputs()); err != nil {
				return ""
			}
		}
	}
	p.Errors = nil                         // diagnostics are not part of what was deployed
	values := [2]map[string]string{{}, {}} // nil and empty must hash alike
	maps.Copy(values[0], e.Private)
	maps.Copy(values[1], e.EdgeValues)
	return fingerprint([]any{version.Version, e.Manifest, composeHash, builds, p, values, e.generatedAll()})
}

// resume re-attaches a selection that is already applied and unchanged: it starts whatever is not running, without building or
// recreating anything, and points the listeners at this session's edge. It reports false, having changed nothing that matters,
// when the selection differs, was not finished or holds a debug deployment, so Apply goes on with the full rollout.
func (e Engine) resume(ctx context.Context, p *Plan, old Engine, s *State) bool {
	if s.Applied == nil || s.Fingerprint == "" || s.Pending != nil || s.Stage != "" || s.change != nil || s.Applied.Environment != e.Env {
		return false
	}
	for _, v := range s.Applied.Services {
		if v.Hold {
			return false
		}
	}
	if e.LoadPrivate() != nil || e.ResolveVersions(ctx, p) != nil || len(p.Worktrees) != 0 || e.selectionFingerprint(*p) != s.Fingerprint {
		return false
	}
	e.report("The applied selection is unchanged: checking that it runs")
	for _, item := range p.Components {
		if item.Compose != "" && item.Kind != "job" {
			if e.start(ctx, item, s, true, "") != nil {
				return false
			}
		}
	}
	changes, err := e.prepareListeners(ctx, old, s.Applied, p, false)
	if err != nil || e.changeListeners(ctx, old, changes, "activate") != nil {
		return false // the full rollout takes its own snapshot of the listeners
	}
	return e.verifyListeners(ctx, *p) == nil
}
