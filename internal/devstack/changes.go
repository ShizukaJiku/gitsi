package devstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Change is what an up would do with a component, and why.
type Change struct {
	Component string `json:"component"`
	Action    string `json:"action"` // none, build, recreate, start, run (a job), stop, keep (held by debug or undo)
	Reason    string `json:"reason,omitempty"`
}

type container struct {
	Project, Service, Hash, Manifest string
	Image, State, Health             string
	Exit                             string   // how and when it stopped, when it did
	Env                              []string // the values it runs with: only names are ever shown
}

// PlanChanges compares the plan with what Docker runs now, so a container stopped or replaced by hand counts too. What cannot be
// compared counts as changed. Nothing is written.
func (e Engine) PlanChanges(ctx context.Context, p *Plan, s State) error {
	if len(p.Errors) > 0 {
		return nil // the plan cannot be deployed as it is
	}
	resolved := *p
	if len(e.Versions) == 0 && e.Bridge != "" {
		// an edge that does not send commits reads them from the origin itself: these are only for the comparison
		resolved.Revisions, resolved.Components = maps.Clone(p.Revisions), slices.Clone(p.Components)
		if err := e.ResolveVersions(ctx, &resolved); err != nil {
			return err
		}
	}
	var err error
	p.Changes, err = e.changes(ctx, resolved, &s)
	return err
}

func (e Engine) changes(ctx context.Context, p Plan, s *State) ([]Change, error) {
	containers, err := e.containers(ctx)
	if err != nil {
		return nil, err
	}
	if e.images, err = e.localImages(ctx); err != nil {
		return nil, err
	}
	models := map[string]composeSnapshot{}
	applied := map[string]composeSnapshot{}
	hashes := map[string]map[string]string{}
	composeModels := map[string]composeModel{}
	inputHashes := map[string]string{}
	images, rebuilt := map[string]string{}, map[string]bool{} // the image of each component, and which are built again
	result := []Change{}
	for _, item := range p.Components {
		if item.Compose == "" {
			continue
		}
		c := e.Manifest.Components[item.Name]
		if _, seen := models[c.Group]; !seen {
			group := p.effectiveGroups[c.Group]
			model, err := parseSnapshot(group.raw)
			if err != nil {
				return nil, componentFailure(item.Name, errors.New("cannot read its effective Compose configuration"))
			}
			models[c.Group], composeModels[c.Group] = model, group.model
			hashes[c.Group] = e.desiredHashes(ctx, c.Group, group.raw)
			if s.effective != "" {
				applied[c.Group], _ = e.readGroup(c.Group, s.effective) // only used to explain a difference
			}
		}
		change := Change{Component: item.Name, Action: "none"}
		add := func(action, reason string) {
			change.Action, change.Reason = action, reason
		}
		running := containers[e.identity(item)]
		if p.Services[item.Name].Hold {
			if change.Action = "keep"; !allRunning(running) {
				add("start", notRunning(running))
			}
			result = append(result, change)
			continue
		}
		build, err := e.planBuild(ctx, p, s, item, composeModels, inputHashes)
		if err != nil {
			return nil, componentFailure(item.Name, err)
		}
		service, err := models[c.Group].service(c.Service)
		if err != nil || service == nil {
			return nil, componentFailure(item.Name, errors.New("is absent from the effective Compose configuration"))
		}
		images[item.Name] = serviceImage(service, e.identity(item))
		if build != "" {
			rebuilt[images[item.Name]] = true
		}
		before, _ := applied[c.Group].service(c.Service)
		want := hashes[c.Group][c.Service]
		switch {
		case item.Kind == "job":
			switch ran := s.Jobs[item.Name]; {
			case build != "":
				add("run", "its image is built again: "+build)
			case ran == "":
				add("run", "it has not run")
			case ran != e.jobKey(service, item, s):
				add("run", e.differences(before, service, "its definition or its image changed"))
			}
		case build != "":
			add("build", build)
		case len(running) == 0:
			add("start", notRunning(running))
		case want == "":
			add("recreate", "Compose could not compare it")
		case slices.ContainsFunc(running, func(r container) bool { return r.Hash != want }):
			add("recreate", e.differences(before, service, otherConfiguration(running, service, s.Applied, item.Name)))
		case slices.ContainsFunc(running, func(r container) bool { return !e.sameImage(ctx, service, r) }):
			add("recreate", "its image changed")
		case sharedChanged(applied[c.Group], models[c.Group]):
			add("recreate", "a network or volume of its Compose project changed")
		case !allRunning(running):
			add("start", notRunning(running))
		}
		result = append(result, change)
	}
	for i, change := range result {
		// compared before anything is built: who shares an image that is built again gets it too
		if image, ok := images[change.Component]; ok && rebuilt[image] && (change.Action == "none" || change.Action == "start") {
			result[i].Action, result[i].Reason = "recreate", "its image is built again for another component"
			if slices.ContainsFunc(p.Components, func(item Planned) bool { return item.Name == change.Component && item.Kind == "job" }) {
				result[i].Action = "run"
			}
		}
	}
	if s.Applied != nil && s.Applied.Environment == p.Environment {
		for _, item := range s.Applied.Components {
			gone := !slices.ContainsFunc(p.Components, func(next Planned) bool { return next.Compose == item.Compose })
			if item.Compose != "" && item.Kind != "job" && gone && len(containers[e.identity(item)]) > 0 {
				result = append(result, Change{Component: item.Name, Action: "stop", Reason: "no longer part of the selection"})
			}
		}
	}
	return result, nil
}

// planBuild says why the component's image would be built, "" when it would not.
func (e Engine) planBuild(ctx context.Context, p Plan, s *State, item Planned, models map[string]composeModel, hashes map[string]string) (string, error) {
	if !strings.HasPrefix(item.Action, "build image and ") {
		return "", nil
	}
	c := e.Manifest.Components[item.Name]
	if c.Build == nil {
		image, key := e.composeBuildIdentity(ctx, c, models)
		return e.composeReason(ctx, s, item.Name, image, key, true), nil
	}
	job, err := e.newBuildJob(p, item, hashes)
	if err != nil {
		return "", err
	}
	return e.jobReason(ctx, s, job, true), nil
}

// containers reads every Compose service container once, by <project>/<service>.
func (e Engine) containers(ctx context.Context) (map[string][]container, error) {
	found := map[string][]container{}
	ids, err := e.Run(ctx, e.Work, nil, nil, append(e.docker(), "ps", "-aq", "--no-trunc", "--filter", "label=com.docker.compose.project")...)
	if err != nil {
		return nil, errors.New("cannot list the Compose containers")
	}
	if len(bytes.TrimSpace(ids)) == 0 {
		return found, nil
	}
	args := append(e.docker(), "inspect", "--format", "{{json .Config.Labels}} {{json .Image}} {{json .State}} {{json .Config.Env}}")
	out, err := e.Run(ctx, e.Work, nil, nil, append(args, strings.Fields(string(ids))...)...)
	if err != nil {
		return nil, errors.New("cannot inspect the Compose containers")
	}
	decoder := json.NewDecoder(bytes.NewReader(out))
	for decoder.More() {
		var labels map[string]string
		var image string
		var state struct {
			Status     string
			Health     *struct{ Status string }
			ExitCode   int
			OOMKilled  bool
			FinishedAt time.Time
		}
		var env []string
		if err := errors.Join(decoder.Decode(&labels), decoder.Decode(&image), decoder.Decode(&state), decoder.Decode(&env)); err != nil {
			return nil, errors.New("cannot read the state of the Compose containers")
		}
		if strings.EqualFold(labels["com.docker.compose.oneoff"], "true") {
			continue
		}
		c := container{Project: labels["com.docker.compose.project"], Service: labels["com.docker.compose.service"],
			Hash: labels["com.docker.compose.config-hash"], Manifest: labels["com.docker.compose.image"], Image: image, State: state.Status, Env: env}
		if state.Status == "exited" && !state.FinishedAt.IsZero() {
			why := ""
			switch {
			case state.OOMKilled:
				why = ", out of memory"
			case state.ExitCode == 137 || state.ExitCode == 143:
				why = ", stopped by a signal such as docker stop"
			}
			c.Exit = fmt.Sprintf(" (code %d%s, %s)", state.ExitCode, why, state.FinishedAt.Local().Format("2006-01-02 15:04"))
		}
		if state.Health != nil {
			c.Health = state.Health.Status
		}
		found[c.Project+"/"+c.Service] = append(found[c.Project+"/"+c.Service], c)
	}
	return found, nil
}

func allRunning(containers []container) bool {
	return len(containers) > 0 && !slices.ContainsFunc(containers, func(c container) bool {
		return c.State != "running" || c.Health != "" && c.Health != "healthy"
	})
}

// otherConfiguration explains a container that another configuration created although the applied one and the new one are equal: it
// is from before, by gitsi or by hand. It names the variables that differ in the container itself, never their values.
func otherConfiguration(running []container, service map[string]json.RawMessage, applied *Plan, name string) string {
	reason := "its container was not created from the applied configuration"
	if applied != nil && !slices.ContainsFunc(applied.Components, func(item Planned) bool { return item.Name == name }) {
		reason = "its container is from an earlier deployment, and is not part of the applied selection"
	}
	var want map[string]*string
	_ = json.Unmarshal(service["environment"], &want)
	var names []string
	for _, key := range sortedKeys(want) {
		if want[key] == nil {
			continue
		}
		value := key + "=" + strings.ReplaceAll(*want[key], "$$", "$") // Compose escapes it in its output
		if slices.ContainsFunc(running, func(c container) bool { return !slices.Contains(c.Env, value) }) {
			names = append(names, key)
		}
	}
	if len(names) > 0 {
		reason += "; variables " + strings.Join(names, ", ")
	}
	return reason
}

func notRunning(containers []container) string {
	for _, c := range containers {
		if c.State != "running" {
			return "its container is " + c.State + c.Exit
		}
		if c.Health != "" && c.Health != "healthy" {
			return "its container is " + c.Health
		}
	}
	return "it has no container"
}

// localImages reads the ID of every tagged image at once.
func (e Engine) localImages(ctx context.Context) (map[string]string, error) {
	out, err := e.Run(ctx, e.Work, nil, nil, append(e.docker(), "image", "ls", "--no-trunc", "--format", "{{.Repository}}:{{.Tag}} {{.ID}}")...)
	if err != nil {
		return nil, errors.New("cannot list the Docker images")
	}
	images := map[string]string{}
	for line := range strings.SplitSeq(string(out), "\n") {
		if name, id, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			images[name] = id
		}
	}
	return images, nil
}

// serviceImage is the image a service runs; Compose names the ones it builds itself <project>-<service>.
func serviceImage(service map[string]json.RawMessage, identity string) string {
	var image string
	_ = json.Unmarshal(service["image"], &image)
	if image == "" {
		return strings.Replace(identity, "/", "-", 1)
	}
	return image
}

// sameImage reports whether the container runs what its image name means now. An image built again with the same content gets
// another ID; what Compose records in the container, and compares, is the manifest of its platform.
func (e Engine) sameImage(ctx context.Context, service map[string]json.RawMessage, c container) bool {
	var platform string
	_ = json.Unmarshal(service["platform"], &platform)
	image := serviceImage(service, c.Project+"/"+c.Service)
	id := e.imageID(ctx, image)
	if id == "" || id == c.Image || id == c.Manifest {
		return id != ""
	}
	if platform == "" {
		out, err := e.Run(ctx, e.Work, nil, nil, append(e.docker(), "version", "--format", "{{.Server.Os}}/{{.Server.Arch}}")...)
		if err != nil {
			return false
		}
		platform = strings.TrimSpace(string(out))
	}
	out, err := e.Run(ctx, e.Work, nil, nil, append(e.docker(), "image", "inspect", "--platform", platform, "--format", "{{.Id}}", image)...)
	return err == nil && c.Manifest != "" && strings.TrimSpace(string(out)) == c.Manifest
}

// desiredHashes asks Compose for the configuration hash it would record in each container of a group. The model goes through
// standard input: it holds values. A service Compose does not answer for has none, and counts as changed.
func (e Engine) desiredHashes(ctx context.Context, group string, model []byte) map[string]string {
	hashes := map[string]string{}
	// without the profiles Compose answers nothing for the services in one, and reports no error
	args := append(e.effectiveArgs(group, "-"), "--profile", "*", "config", "--hash", "*")
	out, err := e.Run(ctx, e.Source, nil, bytes.NewReader(model), args...)
	if err != nil {
		return hashes
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if fields := strings.Fields(line); len(fields) == 2 {
			hashes[fields[0]] = fields[1]
		}
	}
	return hashes
}

// sharedChanged reports whether a network or volume that both models declare is declared differently.
func sharedChanged(before, now composeSnapshot) bool {
	for _, kind := range []string{"networks", "volumes"} {
		var a, b map[string]json.RawMessage
		_, _ = json.Unmarshal(before.Fields[kind], &a), json.Unmarshal(now.Fields[kind], &b)
		for name, raw := range b {
			if old, ok := a[name]; ok && !sameJSON(old, raw) {
				return true
			}
		}
	}
	return false
}

// differences names what changed between two definitions of a service: the names of the variables and where things are mounted,
// never a value. fallback is for definitions that are equal or unknown.
func (e Engine) differences(before, now map[string]json.RawMessage, fallback string) string {
	if before == nil {
		return fallback
	}
	var parts []string
	for _, key := range sortedKeys(union(before, now)) {
		if key == "build" || sameJSON(before[key], now[key]) {
			continue
		}
		switch key {
		case "environment":
			var a, b map[string]json.RawMessage
			if json.Unmarshal(before[key], &a) == nil && json.Unmarshal(now[key], &b) == nil || len(before[key]) == 0 || len(now[key]) == 0 {
				parts = append(parts, "variables "+changedNames(a, b))
				continue
			}
		case "volumes":
			parts = append(parts, "mounts "+e.changedMounts(mountsByTarget(before[key]), mountsByTarget(now[key])))
			continue
		}
		parts = append(parts, key)
	}
	if len(parts) == 0 {
		return fallback
	}
	return strings.Join(parts, "; ")
}

// changedMounts names the targets whose mount changed and, for a copy of the project's files, which files changed in it: mounting a
// whole folder recreates the container on any edit inside it, and the names say which edit it was.
func (e Engine) changedMounts(a, b map[string]json.RawMessage) string {
	names := strings.Split(changedNames(a, b), ", ")
	for i, target := range names {
		if files := e.mountedChanges(a[target]); files != "" {
			names[i] += " (changed: " + files + ")"
		}
	}
	return strings.Join(names, ", ")
}

func union(a, b map[string]json.RawMessage) map[string]json.RawMessage {
	all := maps.Clone(a)
	if all == nil {
		all = map[string]json.RawMessage{}
	}
	maps.Copy(all, b)
	return all
}

func changedNames(a, b map[string]json.RawMessage) string {
	names := sortedKeys(union(a, b))
	names = slices.DeleteFunc(names, func(name string) bool {
		_, inA := a[name]
		_, inB := b[name]
		return inA == inB && sameJSON(a[name], b[name])
	})
	if len(names) > 6 {
		names = append(names[:6], fmt.Sprintf("+%d more", len(names)-6))
	}
	return strings.Join(names, ", ")
}

func mountsByTarget(raw json.RawMessage) map[string]json.RawMessage {
	var mounts []json.RawMessage
	_ = json.Unmarshal(raw, &mounts)
	found := map[string]json.RawMessage{}
	for _, mount := range mounts {
		var entry struct{ Target string }
		_ = json.Unmarshal(mount, &entry)
		found[entry.Target] = mount
	}
	return found
}

// sameJSON compares two pieces of JSON whatever the order of their keys or their spacing.
func sameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return fingerprint(x) == fingerprint(y)
}
