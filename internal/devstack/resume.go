package devstack

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// shortHash is a hash of any value, short enough to keep many of them in the state.
func shortHash(value any) string { return fingerprint(value)[:10] }

// changedParts names what differs between two recorded sets of parts: ": a, b" (at most six), or " (nothing recorded to
// compare with)" when the earlier set is unknown, as after an upgrade.
func changedParts(old, now map[string]string) string {
	if len(old) == 0 {
		return " (nothing recorded to compare with)"
	}
	var names []string
	for name, value := range now {
		if old[name] != value {
			names = append(names, name)
		}
	}
	for name := range old {
		if _, ok := now[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	if len(names) > 6 {
		names = append(names[:6], fmt.Sprintf("+%d more", len(names)-6))
	}
	return ": " + strings.Join(names, ", ")
}

// selectionParts identifies everything an applied selection was deployed from: the manifest, the Compose files and build inputs,
// the repositories' commits and the values. It holds no value itself, only a hash of each piece, so a mismatch can say which one
// changed. Nil when an input cannot be read.
func (e Engine) selectionParts(p Plan) map[string]string {
	var files []string
	env := e.Manifest.Environments[e.Env]
	files = append(files, env.Values...) // contents count, not only names: an edited override or values file is a change
	for name, group := range e.Manifest.Compose {
		files = append(files, slices.Concat(group.Files, group.Values, env.Overrides[name])...)
	}
	slices.Sort(files)
	composeHash, err := hashInputs(e.Source, slices.Compact(files))
	if err != nil {
		return nil
	}
	parts := map[string]string{}
	builds := map[string]string{}
	inputHashes := map[string]string{}
	for _, item := range p.Components {
		if c := e.Manifest.Components[item.Name]; c.Build != nil {
			if builds[item.Name], err = e.buildInputHash(c.Build, inputHashes); err != nil {
				return nil
			}
			parts["build "+item.Name] = shortHash(builds[item.Name])
		}
	}
	p.Errors = nil                         // diagnostics are not part of what was deployed
	values := [2]map[string]string{{}, {}} // nil and empty must hash alike
	maps.Copy(values[0], e.Private)
	maps.Copy(values[1], e.EdgeValues)
	parts["manifest"] = shortHash(e.Manifest)
	parts["compose files"] = shortHash(composeHash)
	parts["plan"] = shortHash(p)
	parts["private values"] = shortHash(values[0])
	parts["edge values"] = shortHash(values[1])
	for group, content := range e.generatedAll() {
		parts["generated "+group] = shortHash(content)
	}
	return parts
}

type effectiveGroup struct {
	model  composeModel
	raw    []byte // as it is deployed, with mounts by content
	digest string
}

// readEffectiveGroup reads a rendered Compose model. Its digest covers what containers are created from: what they mount counts
// by content, and how images are built is left to the build fingerprints.
func (e Engine) readEffectiveGroup(out []byte) effectiveGroup {
	var group effectiveGroup
	if json.Unmarshal(out, &group.model) != nil {
		return group
	}
	model, err := e.contentMounts(out, false)
	if err != nil {
		return group
	}
	var doc map[string]json.RawMessage
	var services map[string]map[string]json.RawMessage
	if json.Unmarshal(model, &doc) != nil || len(doc["services"]) > 0 && json.Unmarshal(doc["services"], &services) != nil {
		return group
	}
	for _, service := range services {
		delete(service, "build")
	}
	delete(doc, "services")
	group.raw = model
	group.digest = fingerprint([]any{doc, services})
	return group
}

// deployedFingerprint also covers interpolation from the hub environment and service env files.
func (e Engine) deployedFingerprint(ctx context.Context, p *Plan) string {
	parts := e.selectionParts(*p)
	if parts == nil {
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
	for _, group := range sortedKeys(groups) {
		effective, ok := p.effectiveGroups[group]
		if !ok {
			args := append([]string{"config", "--format", "json"}, groups[group]...)
			out, err := e.compose(ctx, Component{Group: group}, args...)
			if err != nil {
				return ""
			}
			effective = e.readEffectiveGroup(out)
			p.effectiveGroups[group] = effective
		}
		if effective.digest == "" {
			return ""
		}
		parts["effective "+group] = shortHash(effective.digest)
	}
	p.fingerprintParts = parts
	return fingerprint(parts)
}

// resume re-attaches a selection that is already applied and unchanged: it starts what stopped and reattaches the listeners to
// the current edge. A changed or unfinished selection falls through to the rollout.
func (e Engine) resume(ctx context.Context, p *Plan, old Engine, s *State, resolveStarted time.Time) bool {
	if e.Force || s.Applied == nil || s.Fingerprint == "" || s.Pending != nil || s.Stage != "" || s.change != nil || s.Applied.Environment != e.Env {
		return false
	}
	for _, v := range s.Applied.Services {
		if v.Hold {
			return false
		}
	}
	if e.LoadPrivate() != nil || e.ResolveVersions(ctx, p) != nil || e.deployedFingerprint(ctx, p) == "" {
		return false
	}
	if p.fingerprint = fingerprint(p.fingerprintParts); p.fingerprint != s.Fingerprint {
		return false
	}
	resolved := time.Since(resolveStarted)
	changes, err := e.changes(ctx, *p, s)
	if err != nil || slices.ContainsFunc(changes, func(c Change) bool { return c.Action != "none" && c.Action != "start" }) {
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
	if err := e.startWaves(ctx, services, ready, s, true, func(Planned) string { return s.effective }); err != nil {
		e.report("Redeploying, a service did not come back as it was: " + firstLine(err))
		return false
	}
	if e.isProxy(p) && slices.ContainsFunc(changes, func(c Change) bool { return c.Component == e.Manifest.Routing.Proxy && c.Action != "none" }) {
		// one that Compose has just created is only in its own networks
		if err := e.connectRoutes(ctx, *p); err != nil {
			e.report("Redeploying, the routes could not be connected: " + firstLine(err))
			return false
		}
	}
	listeners, err := e.prepareListeners(ctx, old, s.Applied, p, false)
	if err == nil {
		err = e.changeListeners(ctx, old, listeners, "activate")
	}
	if err != nil { // the full rollout takes its own snapshot of the listeners
		e.report("Redeploying, the listeners could not be reattached: " + firstLine(err))
		return false
	}
	if err := e.verifyListeners(ctx, *p); err != nil {
		e.report("Redeploying, the gateway did not answer: " + firstLine(err))
		return false
	}
	if len(s.Orphans) > 0 {
		e.retireOrphans(ctx, s, p)
		if err := e.save(s); err != nil { // they are retired again, which changes nothing
			e.report("Warning: " + firstLine(err))
		}
	}
	return true
}

func firstLine(err error) string {
	line, _, _ := strings.Cut(err.Error(), "\n")
	return line
}
