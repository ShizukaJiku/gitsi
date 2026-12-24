package devstack

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Development selects an operation for a service in an applied stack.
type Development struct {
	Action, Service, Repository, Worktree string
	Port                                  int
	From                                  *EdgeSource // the edge's own branch and commit, when the source came from one
}

// Keep scoped debug and undo deployments on a same-profile apply. A worktree
// provided explicitly for the repository replaces its currently held build.
func (e Engine) retainDevelopment(next *Plan, applied *Plan, old Engine) error {
	if applied == nil || applied.Environment != next.Environment {
		return nil
	}
	for _, item := range next.Components {
		version, held := applied.Services[item.Name]
		if !held || !version.Hold || e.Worktrees[item.Repo] != "" {
			continue
		}
		index := slices.IndexFunc(applied.Components, func(before Planned) bool { return before.Name == item.Name })
		if index < 0 {
			continue
		}
		before := applied.Components[index]
		if item.Kind != before.Kind || item.Repo != before.Repo || item.Image != before.Image ||
			e.identity(item) != old.identity(before) || version.DebugPort != 0 && e.Manifest.Components[item.Name].Debug != "jvm" {
			return componentFailure(item.Name, errors.New("the new manifest changes a held service; run devstack follow before applying it"))
		}
		if next.Services == nil {
			next.Services = map[string]ServiceVersion{}
		}
		next.Services[item.Name] = version
	}
	return nil
}

func (e Engine) validateHeldImages(ctx context.Context, p Plan, change *transition) error {
	for _, item := range p.Components {
		if !p.Services[item.Name].Hold {
			continue
		}
		previous := change.Images[e.identity(item)]
		out, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "inspect", "--format", "{{.Id}}", cmp.Or(previous.Reference, item.Image))...)
		if err != nil || previous.ID == "" || strings.TrimSpace(string(out)) != previous.ID {
			return componentFailure(item.Name, errors.New("the held container image changed or is missing; run devstack follow before applying"))
		}
	}
	return nil
}

func (e Engine) keepHeldConfigs(p *Plan, snapshot, prior string, old Engine) error {
	for _, item := range p.Components {
		version := p.Services[item.Name]
		if !version.Hold || prior == "" && version.DebugPort == 0 {
			continue
		}
		c := e.Manifest.Components[item.Name]
		model, err := e.readServiceModel(c, filepath.Base(snapshot))
		if err != nil {
			return componentFailure(item.Name, err)
		}
		var service map[string]json.RawMessage
		if prior == "" {
			service, err = model.service(c.Service)
			if err == nil {
				err = configureJVM(service, 0, version.DebugPort)
			}
		} else {
			var applied composeSnapshot
			applied, err = old.readServiceModel(old.Manifest.Components[item.Name], prior)
			if err == nil {
				service, err = model.restoreService(applied, c.Service)
			}
		}
		if err != nil {
			return componentFailure(item.Name, err)
		}
		if err := model.write(snapshot, c, service, true); err != nil {
			return componentFailure(item.Name, err)
		}
	}
	return nil
}

// appliedSources reads what the applied selection was built from.
func (e Engine) appliedSources(s State) (baseline appliedBuildSources, err error) {
	data, err := os.ReadFile(filepath.Join(e.Work, s.effective, buildSourcesFile))
	if errors.Is(err, os.ErrNotExist) {
		return baseline, errors.New("run up once with the current Gitsi to record the applied configuration")
	}
	if err != nil {
		return baseline, err
	}
	return baseline, json.Unmarshal(data, &baseline)
}

const heldPrefix = "gitsi-devstack-held:"

// heldImage is the tag of a held service that shares its image's with another component: the build of one is not the other's. service
// is its Compose model now, which keeps the tag it was given.
func (e Engine) heldImage(p *Plan, item Planned, service map[string]json.RawMessage) string {
	var now string
	_ = json.Unmarshal(service["image"], &now)
	if !strings.HasPrefix(now, heldPrefix) && !slices.ContainsFunc(p.Components, func(o Planned) bool { return o.Name != item.Name && o.Image == item.Image }) {
		return ""
	}
	return heldPrefix + fingerprint([]string{p.Project, e.identity(item)})[:32]
}

func (e Engine) tagImage(ctx context.Context, id, tag string) error {
	_, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "tag", id, tag)...)
	return err
}

// Develop replaces an individual service using the applied Compose configuration.
func (e Engine) Develop(ctx context.Context, d Development) (s State, err error) {
	release, err := lock(e.Work)
	if err != nil {
		return s, err
	}
	defer release()
	s, err = e.Status()
	if err != nil {
		return s, err
	}
	if s.Applied == nil {
		return s, errors.New("apply the devstack before deploying an individual service")
	}
	baseline, err := e.appliedSources(s)
	if err != nil {
		return s, err
	}
	e.Manifest, e.Env, e.Source = baseline.Manifest, s.Applied.Environment, s.Source
	if err := e.recover(ctx, &s); err != nil {
		return s, err
	}
	i := slices.IndexFunc(s.Applied.Components, func(item Planned) bool {
		return item.Name == d.Service && item.Repo == d.Repository && item.Kind == "service"
	})
	if i < 0 {
		return s, errors.New("service is no longer in the applied selection")
	}
	item := s.Applied.Components[i]
	c := e.Manifest.Components[item.Name]
	if c.Build == nil {
		return s, errors.New("selected service has no repository build")
	}
	version := s.Applied.ServiceSource(item)
	previous := s.previous[item.Name]
	model, err := e.readServiceModel(c, s.effective)
	if err != nil {
		return s, err
	}
	service, err := model.service(c.Service)
	if err != nil {
		return s, err
	}
	build := Plan{Components: []Planned{item}, Revisions: map[string]string{item.Repo: ""}}
	switch d.Action {
	case "debug", "deploy": // deploy is debug without the debugger: any technology, no port
		if d.Action == "debug" && c.Debug != "jvm" {
			return s, fmt.Errorf("%s does not declare JVM debugging in the applied manifest", item.Name)
		}
		e.Worktrees = map[string]string{item.Repo: d.Worktree}
		if err := e.ResolveVersions(ctx, &build); err != nil {
			return s, err
		}
		port := 0
		if d.Action == "debug" {
			port = version.DebugPort
		}
		if d.Action == "debug" && (d.Port != 0 || port == 0) {
			port, err = availableDebugPort(d.Port, version.DebugPort)
			if err != nil {
				return s, err
			}
		}
		if err := configureJVM(service, version.DebugPort, port); err != nil {
			return s, err
		}
		tree := build.Worktrees[item.Repo]
		version = ServiceVersion{Commit: tree.Commit, Branch: tree.Branch, Worktree: &tree, DebugPort: port, Hold: true, From: d.From}
	case "follow":
		if e.Bridge == "" {
			return s, errors.New("following a branch requires the hub's mirror directory")
		}
		e.Worktrees = nil
		if err := e.ResolveVersions(ctx, &build); err != nil {
			return s, err
		}
		if raw := model.Declared[c.Service]; len(raw) != 0 {
			service = nil
			err = json.Unmarshal(raw, &service)
		} else {
			err = configureJVM(service, version.DebugPort, 0)
		}
		if err != nil {
			return s, err
		}
		version = ServiceVersion{Commit: build.Revisions[item.Repo], Branch: e.Manifest.Repositories[item.Repo].Branch}
		build.Components[0].Branch = version.Branch
	case "undo":
		if previous.Image.ID == "" {
			return s, fmt.Errorf("%s has no previous deployment in this profile", item.Name)
		}
		old, err := e.readServiceModel(c, previous.Effective)
		if err != nil {
			return s, err
		}
		service, err = model.restoreService(old, c.Service)
		if err != nil {
			return s, err
		}
		version, version.Hold = previous.Version, true
	default:
		return s, fmt.Errorf("unknown development action %q", d.Action)
	}
	if d.Action != "undo" {
		hash, err := hashInputs(e.Source, c.Build.projectInputs())
		if err != nil {
			return s, err
		}
		if hash != baseline.Inputs[item.Name] {
			return s, errors.New("project build inputs changed; apply those changes with up first")
		}
		if err := e.LoadPrivate(); err != nil {
			return s, err
		}
	} else {
		_ = e.LoadPrivate() // only to hide them in the log of a service that fails
	}
	own := "" // the tag this service gets for itself
	if version.Hold {
		if own = e.heldImage(s.Applied, item, service); own != "" {
			if service["image"], err = json.Marshal(own); err != nil {
				return s, err
			}
		}
	}
	next := *s.Applied
	next.Services = maps.Clone(next.Services)
	if next.Services == nil {
		next.Services = map[string]ServiceVersion{}
	}
	next.Services[item.Name] = version
	s.Pending, s.PendingSource, s.Restoration = &next, s.Source, ""
	defer e.rollbackOnError(ctx, &s, &err)
	if err := e.stateStage(&s, d.Action+" preparation", func() error {
		if err := e.begin(ctx, e, &s, item); err != nil {
			return err
		}
		if s.change.Images[e.identity(item)].ID == "" {
			return errors.New("cannot record the deployed image for this service")
		}
		if d.Action == "undo" {
			s.change.Undo = item.Name
		}
		snapshot, err := os.MkdirTemp(e.Work, "effective-")
		if err != nil {
			return err
		}
		s.change.Effective = filepath.Base(snapshot)
		if err := e.save(&s); err != nil {
			return err
		}
		if err := os.CopyFS(snapshot, os.DirFS(filepath.Join(e.Work, s.effective))); err != nil {
			return err
		}
		return model.write(snapshot, c, service, version.Hold)
	}); err != nil {
		return s, err
	}
	if d.Action != "undo" {
		if err := e.stateStage(&s, d.Action+" build", func() error {
			if own == "" {
				return e.build(ctx, build, &s)
			}
			return e.buildOwn(ctx, build, &s, item, own)
		}); err != nil {
			return s, err
		}
	}
	if err := e.stateStage(&s, d.Action+" service", func() error {
		if err := e.touch(&s, item); err != nil {
			return err
		}
		if d.Action == "undo" {
			out, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "inspect", "--format", "{{.Id}}", previous.Image.ID)...)
			if err != nil || strings.TrimSpace(string(out)) != previous.Image.ID {
				return errors.New("the exact previous image is unavailable")
			}
			if err := e.tagImage(ctx, previous.Image.ID, cmp.Or(own, previous.Image.Reference)); err != nil {
				return err
			}
			delete(s.Builds, item.Name)
		}
		return e.start(ctx, item, &s, false, s.change.Effective)
	}); err != nil {
		return s, err
	}
	running := s.change.Images[e.identity(item)].Reference
	err = e.commitSelection(ctx, &s, &next, s.change.Effective)
	if err == nil && own == "" && strings.HasPrefix(running, heldPrefix) { // undo keeps the image by its own tag
		_, _ = e.Run(ctx, e.Source, nil, nil, append(e.docker(), "image", "rm", running)...)
	}
	return s, err
}

// buildOwn builds item and leaves its image in the tag own. The one it shares names the image of the others again, also when the build
// fails or is cancelled.
func (e Engine) buildOwn(ctx context.Context, p Plan, s *State, item Planned, own string) (err error) {
	if others := e.imageID(ctx, item.Image); others != "" {
		defer func() {
			after, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
			defer cancel()
			err = errors.Join(err, e.tagImage(after, others, item.Image))
		}()
	}
	// what it already built is in its own tag: the build looks for it in the shared one
	if _, recorded, _ := strings.Cut(s.Builds[item.Name], ":"); recorded != "" && e.imageID(ctx, own) == recorded {
		if err := e.tagImage(ctx, recorded, item.Image); err != nil {
			return err
		}
	}
	before := maps.Clone(s.Builds)
	defer func() {
		for name, record := range before { // recordBuild gives the new image to whoever shares the tag
			if name != item.Name {
				s.Builds[name] = record
			}
		}
	}()
	if err := e.build(ctx, p, s); err != nil {
		return err
	}
	return e.tagImage(ctx, item.Image, own)
}

const jdwpPort = 5005
const jdwpOption = "-agentlib:jdwp=transport=dt_socket,server=y,suspend=n,address=*:5005"

func availableDebugPort(requested, current int) (int, error) {
	if requested < 0 || requested > 65535 {
		return 0, errors.New("debug port must be between 1 and 65535 (0 for any free port)")
	}
	if requested != 0 && requested == current {
		return current, nil
	}
	l, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(requested)))
	if err != nil {
		return 0, fmt.Errorf("allocate debugger loopback port: %w", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func configureJVM(service map[string]json.RawMessage, from, to int) error {
	if from == to {
		return nil
	}
	env := map[string]json.RawMessage{}
	var ports []json.RawMessage
	if raw := service["environment"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &env); err != nil {
			return err
		}
	}
	if raw := service["ports"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &ports); err != nil {
			return err
		}
	}
	var opts string
	if raw := env["JAVA_OPTS"]; len(raw) != 0 {
		if err := json.Unmarshal(raw, &opts); err != nil {
			return err
		}
	}
	if from != 0 {
		trimmed := strings.TrimSpace(opts)
		if trimmed != jdwpOption && !strings.HasSuffix(trimmed, " "+jdwpOption) {
			return errors.New("the managed JVM debug option is missing from the applied service")
		}
		opts = strings.TrimSpace(strings.TrimSuffix(trimmed, jdwpOption))
		ports = slices.DeleteFunc(ports, func(raw json.RawMessage) bool {
			var p struct {
				HostIP    string `json:"host_ip"`
				Published string `json:"published"`
				Target    int    `json:"target"`
			}
			return json.Unmarshal(raw, &p) == nil && p.HostIP == "127.0.0.1" && p.Target == jdwpPort && p.Published == strconv.Itoa(from)
		})
	}
	if to != 0 {
		if strings.Contains(opts, ":jdwp") || strings.Contains(string(env["JAVA_TOOL_OPTIONS"]), ":jdwp") ||
			strings.Contains(string(env["JDK_JAVA_OPTIONS"]), ":jdwp") {
			return errors.New("the service already has a user-configured JVM debugger")
		}
		opts = strings.TrimSpace(opts + " " + jdwpOption)
		port, err := json.Marshal(map[string]any{
			"host_ip": "127.0.0.1", "published": strconv.Itoa(to), "target": jdwpPort, "protocol": "tcp",
		})
		if err != nil {
			return err
		}
		ports = append(ports, port)
	}
	if env == nil {
		env = map[string]json.RawMessage{}
	}
	env["JAVA_OPTS"], _ = json.Marshal(opts)
	service["environment"], _ = json.Marshal(env)
	if len(ports) == 0 {
		delete(service, "ports")
	} else {
		service["ports"], _ = json.Marshal(ports)
	}
	return nil
}
