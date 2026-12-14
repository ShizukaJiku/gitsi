package devstack

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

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
	inputHashes := map[string]string{}
	for _, item := range p.Components {
		if c := e.Manifest.Components[item.Name]; c.Build != nil {
			if builds[item.Name], err = e.buildInputHash(c.Build, inputHashes); err != nil {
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

type effectiveGroup struct {
	model  composeModel
	digest string
}

func readEffectiveGroup(out []byte) effectiveGroup {
	var group effectiveGroup
	if json.Unmarshal(out, &group.model) == nil {
		group.digest = fingerprint(json.RawMessage(out))
	}
	return group
}

// deployedFingerprint also covers interpolation from the hub environment and service env files.
func (e Engine) deployedFingerprint(ctx context.Context, p *Plan) string {
	base := e.selectionFingerprint(*p)
	if base == "" {
		return ""
	}
	groups := map[string][]string{}
	for _, item := range p.Components {
		if item.Compose != "" {
			c := e.Manifest.Components[item.Name]
			groups[c.Group] = append(groups[c.Group], c.Service)
		}
	}
	if p.effectiveGroups == nil {
		p.effectiveGroups = map[string]effectiveGroup{}
	}
	digests := map[string]string{}
	for _, group := range sortedKeys(groups) {
		effective, ok := p.effectiveGroups[group]
		if !ok {
			args := append([]string{"config", "--format", "json"}, groups[group]...)
			out, err := e.compose(ctx, Component{Group: group}, args...)
			if err != nil {
				return ""
			}
			effective = readEffectiveGroup(out)
			p.effectiveGroups[group] = effective
		}
		if effective.digest == "" {
			return ""
		}
		digests[group] = effective.digest
	}
	return fingerprint([]any{base, digests})
}

// resume re-attaches a selection that is already applied and unchanged: it checks the services with Compose and
// reattaches listeners to the current edge. A changed or unfinished selection falls through to the full rollout.
func (e Engine) resume(ctx context.Context, p *Plan, old Engine, s *State, resolveStarted time.Time) bool {
	if s.Applied == nil || s.Fingerprint == "" || s.Pending != nil || s.Stage != "" || s.change != nil || s.Applied.Environment != e.Env {
		return false
	}
	for _, v := range s.Applied.Services {
		if v.Hold {
			return false
		}
	}
	if e.LoadPrivate() != nil || e.ResolveVersions(ctx, p) != nil || e.deployedFingerprint(ctx, p) != s.Fingerprint {
		return false
	}
	resolved := time.Since(resolveStarted)
	if err := e.buildImages(ctx, *p, s, true); err != nil {
		return false
	}
	e.report(fmt.Sprintf("Resolve completed in %s", resolved.Round(time.Millisecond)))
	applyStarted := time.Now()
	defer e.reportElapsed("Apply", applyStarted)
	e.report("The applied selection is unchanged: checking that it runs")
	var services []Planned
	ready := map[string]bool{}
	for _, item := range p.Components {
		if item.Compose != "" && item.Kind != "job" {
			services = append(services, item)
		} else {
			ready[item.Name] = true
		}
	}
	if e.startWaves(ctx, services, ready, s, true, func(Planned) string { return "" }) != nil {
		return false
	}
	changes, err := e.prepareListeners(ctx, old, s.Applied, p, false)
	if err != nil || e.changeListeners(ctx, old, changes, "activate") != nil {
		return false // the full rollout takes its own snapshot of the listeners
	}
	return e.verifyListeners(ctx, *p) == nil
}
