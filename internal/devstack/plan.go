package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/par"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/progress"
	"github.com/ShizukaJiku/gitsi/internal/winps"
)

var hostPattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]*$")
var commitPattern = regexp.MustCompile("^[0-9a-f]{40}([0-9a-f]{24})?$")

func validEndpoint(address string) bool {
	host, port, err := net.SplitHostPort(address)
	n, portErr := strconv.Atoi(port)
	return err == nil && portErr == nil && n > 0 && n <= 65535 && (hostPattern.MatchString(host) || net.ParseIP(host) != nil)
}

type composeService struct {
	DependsOn map[string]struct {
		Condition string
	} `json:"depends_on"`
	Links       []string        `json:"links"`
	VolumesFrom []string        `json:"volumes_from"`
	NetworkMode string          `json:"network_mode"`
	IPC         string          `json:"ipc"`
	PID         string          `json:"pid"`
	Image       string          `json:"image"`
	Platform    string          `json:"platform"`
	Build       json.RawMessage `json:"build"`
	// Raw: without interpolation Compose may write them as lists. outsideHosts reads them from the effective models.
	ContainerName string          `json:"container_name"`
	Environment   json.RawMessage `json:"environment"`
	Networks      json.RawMessage `json:"networks"`
}

type composeModel struct {
	Services map[string]composeService `json:"services"`
}

// Engine owns the manifest, Compose model and machine workspace for one operation.
type Engine struct {
	Manifest      Manifest
	Env           string
	Source        string
	Work          string
	Run           Runner
	Versions      map[string]string
	Worktrees     map[string]string
	Bridge        string
	Private       map[string]string
	EdgeValues    map[string]string
	DockerContext string
	// Provider checks, on the edge, that a command provider exists and can run (nil: not checked, as on the hub).
	Provider   func(name string) error
	Gateway    func(context.Context, Engine, gateway.Command) (json.RawMessage, error)
	Candidates map[string]*gateway.DevstackListener
	Progress   func(string)
	// Stage, when set, is notified when an Apply stage begins; it returns a function to call when the stage ends, which reports
	// its error. It drives the command's grouped, Compose-style progress; nil leaves the plain Progress reports in place.
	Stage func(stage string) func(err *error)
	Proxy string // URL of the build proxy on this machine's loopback, if the edge offers one
	// KeepOnFailure leaves what a failed up already started, instead of rolling back.
	KeepOnFailure bool
	// Force rolls out every component, whatever the comparison with what runs says.
	Force   bool
	Verbose bool // report each process started and finished; processes.log records them either way
	// CheckedTLSNames are the server names the edge verified, per destination: the hub compares them with its containers'.
	CheckedTLSNames map[string]string
	// Transient: Source is a temporary copy of a revision, outside the workspace.
	Transient  bool
	images     map[string]string // image IDs read at once, while nothing is built
	buildSlots chan struct{}     // the turns of what compiles while images are built; nil: no limit
}

func (e Engine) report(message string) {
	if e.Progress != nil {
		e.Progress(message)
	}
}

func (e Engine) reportElapsed(phase string, started time.Time) {
	e.report(fmt.Sprintf("%s completed in %s", phase, time.Since(started).Round(time.Millisecond)))
}

// Plan is the ordered selection, with no addresses, credentials or rendered Compose values.
type Plan struct {
	Project          string                     `json:"project"`
	Environment      string                     `json:"environment"`
	Requested        []string                   `json:"requested"`
	Components       []Planned                  `json:"components"`
	Revisions        map[string]string          `json:"revisions,omitempty"`
	Worktrees        map[string]WorktreeVersion `json:"worktrees,omitempty"`
	Services         map[string]ServiceVersion  `json:"service_versions,omitempty"`
	Errors           []string                   `json:"errors,omitempty"`
	Warnings         []string                   `json:"warnings,omitempty"`
	Changes          []Change                   `json:"changes,omitempty"` // only in a plan: what an up would do
	effectiveGroups  map[string]effectiveGroup
	buildInputs      map[string]string
	worktreeRefs     map[string]MirrorRef
	fingerprint      string
	fingerprintParts map[string]string
}

// Report records each diagnostic separately so the plan can still be inspected.
func (p *Plan) Report(err error) {
	if err == nil {
		return
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			p.Report(cause)
		}
		return
	}
	p.Errors = append(p.Errors, err.Error())
}

// ServiceVersion identifies a scoped deployment and its debugger endpoint.
type ServiceVersion struct {
	Commit    string           `json:"commit"`
	Branch    string           `json:"branch"`
	Worktree  *WorktreeVersion `json:"worktree,omitempty"`
	DebugPort int              `json:"debug_port,omitempty"`
	Hold      bool             `json:"hold,omitempty"`
}

// ServiceSource resolves an individual service's version before falling back to its repository.
func (p Plan) ServiceSource(item Planned) ServiceVersion {
	if version, ok := p.Services[item.Name]; ok {
		return version
	}
	version := ServiceVersion{Commit: p.Revisions[item.Repo], Branch: item.Branch}
	if tree, ok := p.Worktrees[item.Repo]; ok {
		version.Commit, version.Branch = tree.Commit, tree.Branch
		version.Worktree, version.Hold = &tree, true
	}
	return version
}

// Preview resolves an additive deployment and checks readiness on the Docker
// host. The caller can independently validate edge inputs and Git references.
func (e Engine) Preview(ctx context.Context, roots []string, state State) (Plan, error) {
	e.report("Resolving the devstack selection")
	if state.Applied != nil && state.Applied.Environment == e.Env {
		roots = slices.Concat(roots, state.Applied.Requested)
		slices.Sort(roots)
		roots = slices.Compact(roots)
	}
	p, err := e.Resolve(ctx, roots)
	if err != nil {
		return p, err
	}
	old, err := e.forPlan(ctx, state.Applied, state.Source)
	if err != nil {
		return p, err
	}
	if err := e.retainDevelopment(&p, state.Applied, old); err != nil {
		return p, err
	}
	for i, item := range p.Components {
		if p.Services[item.Name].Hold {
			p.Components[i].Action = "keep deployed image"
		}
	}
	e.report("Checking devstack configuration and build tools")
	p.Report(e.checkSelectionOwnership(ctx, p, old, state))
	p.Report(e.validateTools(ctx, p))
	if err := e.LoadPrivate(); err != nil {
		p.Report(err)
	} else {
		p.effectiveGroups = map[string]effectiveGroup{}
		p.Report(e.ValidateValues(ctx, p))
		p.Warnings = e.outsideHosts(p)
	}
	return p, nil
}

func (p Plan) early() map[string]bool {
	start := map[string]bool{}
	for i := len(p.Components) - 1; i >= 0; i-- {
		c := p.Components[i]
		if c.Kind == "infra" || c.Kind == "job" || start[c.Name] {
			start[c.Name] = true
			for _, dep := range c.Requires {
				start[dep] = true
			}
		}
	}
	return start
}

// Planned explains why a component is in the closure and what will be done with it.
type Planned struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Compose   string   `json:"compose,omitempty"`
	Reasons   []string `json:"reasons"`
	Labels    []string `json:"labels,omitempty"`
	Protocol  string   `json:"protocol,omitempty"`
	Target    string   `json:"target_source,omitempty"`
	Port      int      `json:"listener_port,omitempty"`
	Gateway   string   `json:"gateway,omitempty"` // proxy:port the consumers dial for this destination
	Network   string   `json:"listener_network,omitempty"`
	Consumers []string `json:"consumers,omitempty"`
	Repo      string   `json:"repository,omitempty"`
	Branch    string   `json:"branch,omitempty"`
	Image     string   `json:"image,omitempty"`
	Action    string   `json:"action"`
	Values    []string `json:"value_sources,omitempty"`
	Requires  []string `json:"requires,omitempty"`
}

// Inspection exposes both configured relation types in both directions.
type Inspection struct {
	Name       string   `json:"name"`
	Requires   []string `json:"requires"`
	Uses       []string `json:"uses"`
	RequiredBy []string `json:"required_by"`
	UsedBy     []string `json:"used_by"`
	Labels     []string `json:"labels,omitempty"`
}

type graph struct {
	requires map[string][]string
	compose  map[string]composeService
	jobs     map[string]bool
}

func (e Engine) environment() (Environment, error) {
	env, ok := e.Manifest.Environments[e.Env]
	if !ok {
		return env, fmt.Errorf("unknown environment %q (available: %s)", e.Env, strings.Join(sortedKeys(e.Manifest.Environments), ", "))
	}
	return env, nil
}

func (e Engine) docker() []string {
	args := []string{"docker"}
	if e.DockerContext != "" {
		args = append(args, "--context", e.DockerContext)
	}
	return args
}

func (e Engine) composeArgs(group string, metadata bool) []string {
	g := e.Manifest.Compose[group]
	env := e.Manifest.Environments[e.Env]
	base := filepath.Join(e.Source, filepath.Dir(g.Files[0]))
	args := append(e.docker(), "compose", "--project-directory", base, "-p", e.composeProject(group))
	for _, f := range slices.Concat(g.Files, env.Overrides[group]) {
		args = append(args, "-f", filepath.Join(e.Source, f))
	}
	if generated := e.generatedFile(group); generated != "" {
		args = append(args, "-f", generated)
	}
	if metadata {
		return append(args, "--profile", "*")
	}
	for _, f := range slices.Concat(env.Values, g.Values) {
		args = append(args, "--env-file", filepath.Join(e.Source, f))
	}
	return args
}

func (e Engine) composeProject(group string) string {
	if name := e.Manifest.Compose[group].Name; name != "" {
		return name
	}
	return e.Manifest.Project + "-" + group
}

// graph loads the Compose models of the environment and builds the dependency graph from them.
func (e Engine) graph(ctx context.Context) (graph, error) {
	if _, err := e.environment(); err != nil {
		return graph{}, err
	}
	models, err := e.composeModels(ctx)
	if err != nil {
		return graph{}, err
	}
	return e.buildGraph(models)
}

// composeModels reads, once per group, the Compose model of every group a component lives in.
func (e Engine) composeModels(ctx context.Context) (map[string]composeModel, error) {
	models := map[string]composeModel{}
	for _, name := range sortedKeys(e.Manifest.Components) {
		c := e.Manifest.Components[name]
		if _, ok := models[c.Group]; ok || c.Kind == "virtual" {
			continue
		}
		args := append(e.composeArgs(c.Group, true), "config", "--no-interpolate", "--no-env-resolution", "--no-consistency", "--format", "json")
		out, err := e.Run(ctx, e.Source, nil, nil, args...)
		if err != nil {
			return nil, fmt.Errorf("compose group %s: %w", c.Group, err)
		}
		var model composeModel
		if err := json.Unmarshal(out, &model); err != nil {
			return nil, fmt.Errorf("compose group %s: %w", c.Group, err)
		}
		models[c.Group] = model
	}
	return models, nil
}

// buildGraph joins the manifest with Compose models already loaded. It does no I/O, so tests drive it in memory.
func (e Engine) buildGraph(models map[string]composeModel) (graph, error) {
	g := graph{requires: map[string][]string{}, compose: map[string]composeService{}, jobs: map[string]bool{}}
	names := map[string]string{}
	for _, name := range sortedKeys(e.Manifest.Components) {
		c := e.Manifest.Components[name]
		g.requires[name] = slices.Clone(c.Requires)
		if c.Kind == "virtual" {
			if c.ServedBy != "" {
				g.requires[name] = append(g.requires[name], c.ServedBy)
			}
			continue
		}
		names[c.Group+"/"+c.Service] = name
		service, ok := models[c.Group].Services[c.Service]
		if !ok {
			return g, fmt.Errorf("%s: Compose service %s/%s is missing", name, c.Group, c.Service)
		}
		if c.Image != "" && service.Image != c.Image {
			return g, fmt.Errorf("%s: manifest image %q disagrees with Compose image %q", name, c.Image, service.Image)
		}
		g.compose[name] = service
	}
	for _, name := range sortedKeys(g.compose) {
		c, service := e.Manifest.Components[name], g.compose[name]
		deps := sortedKeys(service.DependsOn)
		for _, dep := range slices.Concat(service.Links, service.VolumesFrom) {
			base, _, _ := strings.Cut(dep, ":")
			if base != "container" {
				deps = append(deps, base)
			}
		}
		for _, mode := range []string{service.NetworkMode, service.IPC, service.PID} {
			if dep, ok := strings.CutPrefix(mode, "service:"); ok {
				deps = append(deps, dep)
			}
		}
		for _, dep := range deps {
			id := names[c.Group+"/"+dep]
			if id == "" {
				return g, fmt.Errorf("%s: Compose dependency %q must be declared as a component", name, dep)
			}
			if _, remote := e.Manifest.Environments[e.Env].Targets[id]; remote {
				if _, parentRemote := e.Manifest.Environments[e.Env].Targets[name]; !parentRemote {
					return g, fmt.Errorf("%s: Compose requires local service %s, but %s resolves it remotely", name, dep, e.Env)
				}
			}
			if service.DependsOn[dep].Condition == "service_completed_successfully" {
				g.jobs[id] = true
			}
			g.requires[name] = append(g.requires[name], id)
		}
		slices.Sort(g.requires[name])
		g.requires[name] = slices.Compact(g.requires[name])
	}
	return g, nil
}

// Inspect reads direct and inverse dependencies for one component.
func (e Engine) Inspect(ctx context.Context, name string) (Inspection, error) {
	info := Inspection{Name: name, Requires: []string{}, Uses: []string{}, RequiredBy: []string{}, UsedBy: []string{}}
	if err := e.Manifest.checkComponents([]string{name}); err != nil {
		return info, err
	}
	g, err := e.graph(ctx)
	if err != nil {
		return info, err
	}
	c := e.Manifest.Components[name]
	info.Requires = append(info.Requires, g.requires[name]...)
	info.Uses = append(info.Uses, c.Uses...)
	info.Labels = c.Labels
	for _, other := range sortedKeys(e.Manifest.Components) {
		if slices.Contains(g.requires[other], name) {
			info.RequiredBy = append(info.RequiredBy, other)
		}
		if slices.Contains(e.Manifest.Components[other].Uses, name) {
			info.UsedBy = append(info.UsedBy, other)
		}
	}
	return info, nil
}

// Roots expands explicitly named services and saved selections.
func (m Manifest) Roots(input []string) ([]string, error) {
	var roots []string
	if len(input) == 0 {
		input = []string{"default"}
	}
	for _, name := range input {
		if selection, ok := m.Selections[name]; ok {
			roots = append(roots, selection...)
		} else if _, ok := m.Components[name]; ok {
			roots = append(roots, name)
		} else {
			return nil, fmt.Errorf("unknown service or selection %q", name)
		}
	}
	roots = append(roots, m.Always...)
	slices.Sort(roots)
	return slices.Compact(roots), nil
}

func (e Engine) emptyPlan(roots []string) Plan {
	return Plan{Project: e.Manifest.Project, Environment: e.Env, Requested: roots, Components: []Planned{}, Revisions: map[string]string{}}
}

// Resolve calculates the selection graph in prerequisite order.
func (e Engine) Resolve(ctx context.Context, roots []string) (Plan, error) {
	p := e.emptyPlan(roots)
	if _, err := e.environment(); err != nil {
		return p, err
	}
	if err := e.Manifest.checkComponents(roots); err != nil {
		return p, err
	}
	if len(roots) == 0 {
		return p, nil
	}
	g, err := e.graph(ctx)
	if err != nil {
		return p, err
	}
	return e.order(roots, g)
}

// order walks a built graph from the roots into a plan, prerequisites first. It does no I/O.
func (e Engine) order(roots []string, g graph) (Plan, error) {
	p := e.emptyPlan(roots)
	env := e.Manifest.Environments[e.Env]
	status, reasons := map[string]int{}, map[string][]string{}
	var order, stack []string
	var visit func(string, string) error
	visit = func(name, why string) error {
		reasons[name] = append(reasons[name], why)
		switch status[name] {
		case 1:
			return fmt.Errorf("startup dependency cycle: %s", strings.Join(append(stack, name), " -> "))
		case 2:
			return nil
		}
		status[name] = 1
		stack = append(stack, name)
		if _, remote := env.Targets[name]; !remote {
			for _, dep := range g.requires[name] {
				reason := "required by " + name + " (Compose)"
				if c := e.Manifest.Components[name]; slices.Contains(c.Requires, dep) {
					reason = "required by " + name
				} else if c.ServedBy == dep {
					reason = "serves " + name
				}
				if err := visit(dep, reason); err != nil {
					return err
				}
			}
		}
		stack = stack[:len(stack)-1]
		status[name] = 2
		order = append(order, name)
		return nil
	}
	for _, name := range roots {
		if err := visit(name, "selected"); err != nil {
			return p, err
		}
	}
	if routing := e.Manifest.Routing; routing != nil {
		for _, name := range sortedKeys(routing.Routes) {
			remote := routing.Routes[name].Remote
			if remote == "" {
				remote = name
			}
			if status[remote] == 2 && env.Targets[remote].Port != 0 {
				if err := visit(routing.Proxy, "required to route "+remote); err != nil {
					return p, err
				}
			}
		}
	}
	for _, conflict := range e.Manifest.Conflicts {
		if !slices.ContainsFunc(conflict, func(name string) bool { return status[name] != 2 }) {
			return p, fmt.Errorf("incompatible selection: %s", strings.Join(conflict, ", "))
		}
	}
	for _, name := range order {
		c := e.Manifest.Components[name]
		item := Planned{Name: name, Kind: c.Kind, Reasons: reasons[name], Labels: c.Labels, Action: "start"}
		if item.Kind == "" {
			item.Kind = "service"
		}
		if target, remote := env.Targets[name]; remote {
			item.Kind, item.Action = "remote", "validate destination"
			item.Protocol, item.Target, item.Consumers = target.Protocol, "edge:"+target.AddressVar, target.Consumers
			if len(item.Consumers) == 0 { // not declared: whoever in the selection requires it
				for _, other := range order {
					if _, isRemote := env.Targets[other]; !isRemote && slices.Contains(g.requires[other], name) && e.Manifest.Components[other].Group != "" {
						item.Consumers = append(item.Consumers, other)
					}
				}
			}
			item.Port, item.Network = target.Port, target.Network
			if routing := e.Manifest.Routing; routing != nil {
				for _, routeName := range sortedKeys(routing.Routes) {
					route := routing.Routes[routeName]
					if route.Remote == name || route.Remote == "" && routeName == name {
						if item.Gateway == "" || routeName == name {
							item.Gateway = fmt.Sprintf("%s:%d", routing.Proxy, route.Listen)
						}
						if route.TLSNameVar != "" {
							item.Values = append(item.Values, "required:"+route.TLSNameVar)
						}
					}
				}
			}
		} else if c.Kind == "virtual" {
			item.Action = "include dependencies"
			item.Requires = g.requires[name]
		} else {
			item.Requires = g.requires[name]
			if g.jobs[name] {
				item.Kind = "job"
			}
			item.Compose, item.Image = c.Group+"/"+c.Service, g.compose[name].Image
			group := e.Manifest.Compose[c.Group]
			item.Values = slices.Concat(group.Files, env.Values, group.Values, env.Overrides[c.Group])
			if env.Private != "" {
				item.Values = append(item.Values, "hub:"+env.Private)
			}
			for _, key := range slices.Concat(c.Required, env.Required[name]) {
				item.Values = append(item.Values, "required:"+key)
			}
			if item.Kind == "job" {
				item.Action = "run initialization job"
			}
			if c.Build != nil || len(g.compose[name].Build) > 0 {
				item.Action = "build image and " + item.Action
			}
			if c.Repo != "" {
				item.Repo, item.Branch = c.Repo, e.Manifest.Repositories[c.Repo].Branch
				p.Revisions[c.Repo] = e.Versions[c.Repo]
			}
		}
		p.Components = append(p.Components, item)
	}
	return p, nil
}

// ResolveVersions reads the selected branch refs and any explicitly selected working copies.
func (e Engine) ResolveVersions(ctx context.Context, p *Plan) error {
	for _, name := range sortedKeys(e.Worktrees) {
		if _, selected := p.Revisions[name]; !selected {
			return fmt.Errorf("%s: worktree override needs a repository in the selected plan", name)
		}
	}
	var names []string
	for _, name := range sortedKeys(p.Revisions) {
		if dir, local := e.Worktrees[name]; local {
			version, err := e.readWorktree(ctx, dir, "")
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if p.Worktrees == nil {
				p.Worktrees = map[string]WorktreeVersion{}
			}
			p.Worktrees[name], p.Revisions[name] = version, version.Commit
			for i := range p.Components {
				if p.Components[i].Repo == name {
					p.Components[i].Branch = version.Branch
				}
			}
			continue
		}
		if rev := p.Revisions[name]; rev != "" {
			if !commitPattern.MatchString(rev) {
				return fmt.Errorf("%s: invalid commit", name)
			}
			if e.Bridge == "" {
				continue
			}
		}
		names = append(names, name)
	}
	tips := make([]string, len(names))
	if err := par.Each(ctx, 8, len(names), func(ctx context.Context, i int) error {
		name := names[i]
		repo := e.Manifest.Repositories[name]
		ref := "refs/heads/" + repo.Branch
		args := []string{"ls-remote", "--exit-code", "--", repo.Origin, ref}
		if e.Manifest.Mode == "hub" {
			args = append([]string{"-c", "protocol.allow=never", "-c", "protocol.https.allow=always", "-c", "protocol.ssh.allow=always"}, args...)
		}
		if e.Bridge != "" {
			mirror, ref := e.mirrorLocation(name)
			if pinned := p.Revisions[name]; pinned != "" { // the branch may be ahead of it, or have left it behind
				ref = pinned
			}
			args = []string{"--git-dir", mirror, "rev-parse", "--verify", ref + "^{commit}"}
		} else if e.Manifest.Mode == "local" && repo.Path != "" {
			args = []string{"-C", filepath.Join(e.Source, repo.Path), "rev-parse", "--verify", ref + "^{commit}"}
		}
		if repo.Origin == "" && e.Bridge == "" && repo.Path == "" {
			return fmt.Errorf("%s: repository needs an origin or local clone", name)
		}
		gitCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		out, err := e.Run(gitCtx, e.Source, map[string]string{"GIT_TERMINAL_PROMPT": "0", "GCM_INTERACTIVE": "never"}, nil, gitCommand(args...)...)
		cancel()
		fields := strings.Fields(string(out))
		if err != nil || len(fields) == 0 || !commitPattern.MatchString(fields[0]) {
			if pinned := p.Revisions[name]; pinned != "" {
				return fmt.Errorf("%s: commit %s is no longer in its mirror on the hub; bring the branch again with gitsi devstack up -update", name, progress.ShortCommit(pinned))
			}
			if e.Bridge != "" {
				return fmt.Errorf("%s: mirrored branch %s is unavailable on the hub", name, repo.Branch)
			}
			return fmt.Errorf("%s: branch %s is missing or its origin is unavailable", name, repo.Branch)
		}
		if e.Bridge == "" && !(e.Manifest.Mode == "local" && repo.Path != "") &&
			(len(fields) != 2 || fields[1] != ref) {
			return fmt.Errorf("%s: origin did not return the selected branch %s", name, repo.Branch)
		}
		tips[i] = fields[0]
		return nil
	}); err != nil {
		return err
	}
	for i, name := range names {
		p.Revisions[name] = tips[i]
	}
	return nil
}

// ReportNewer says which repositories have commits in their mirror that the deployment does not use. It asks no origin.
func (e Engine) ReportNewer(ctx context.Context, s State) {
	if e.Bridge == "" || s.Applied == nil {
		return
	}
	var newer []string
	for _, name := range sortedKeys(s.Applied.Revisions) {
		if _, local := s.Applied.Worktrees[name]; local {
			continue
		}
		tip := Plan{Revisions: map[string]string{name: ""}}
		if e.ResolveVersions(ctx, &tip) == nil && tip.Revisions[name] != s.Applied.Revisions[name] {
			newer = append(newer, name)
		}
	}
	if len(newer) > 0 {
		e.report("Warning: the hub has other commits of " + strings.Join(newer, ", ") + "; gitsi devstack up -update deploys them")
	}
}

// ValidateTargets checks that every selected edge destination is configured.
func (e Engine) ValidateTargets(p Plan) error {
	env := e.Manifest.Environments[e.Env]
	var problems []error
	for _, item := range p.Components {
		if item.Kind == "remote" {
			target := env.Targets[item.Name]
			if _, err := e.targetOptions(target); err != nil {
				problems = append(problems, componentFailure(item.Name, err))
			}
		}
	}
	return errors.Join(problems...)
}

var errCommand = errors.New("command failed")

// ExecOn labels tool requirements for a command running on the edge or hub.
func ExecOn(role string) Runner {
	return func(ctx context.Context, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error) {
		return execOn(ctx, role, dir, env, stdin, args...)
	}
}

// Exec runs a tool without forwarding its output, which can contain private values. A failure carries the end of the
// tool's error output, with the values passed to it hidden.
func Exec(ctx context.Context, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error) {
	return execOn(ctx, "local machine", dir, env, stdin, args...)
}

func execOn(ctx context.Context, role, dir string, env map[string]string, stdin io.Reader, args ...string) ([]byte, error) {
	if len(args) == 0 || args[0] == "" {
		return nil, errors.New("missing executable")
	}
	cmd := procx.Background(exec.CommandContext(ctx, args[0], args[1:]...))
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(args[0])), ".exe")
	compose := name == "docker" && (len(args) > 1 && args[1] == "compose" || len(args) > 3 && args[1] == "--context" && args[3] == "compose")
	if cmd.Err != nil {
		switch {
		case compose:
			return nil, fmt.Errorf("docker compose is required on the %s (check docker compose version): %w", role, cmd.Err)
		case name == "git":
			return nil, fmt.Errorf("git is required on the %s (check git --version): %w", role, cmd.Err)
		}
	}
	cmd.Dir, cmd.Stdin = dir, stdin
	cmd.Env = os.Environ()
	if strings.EqualFold(filepath.Base(args[0]), "powershell.exe") {
		cmd.Env = winps.Env(cmd.Env)
	}
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	if logPath := env["GITSI_DEVSTACK_BUILD_LOG"]; logPath != "" {
		log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return nil, err
		}
		defer log.Close()
		var from int64 // the log is shared by the commands of a build: this one's cause starts where it began writing
		if info, err := log.Stat(); err == nil {
			from = info.Size()
		}
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("%s: %w (%v): %s", filepath.Base(args[0]), errCommand, err, failureCause(logTail(logPath, from), env))
		}
		return nil, nil
	}
	output, err := cmd.Output()
	if err != nil {
		failure := fmt.Errorf("%s: %w (%v)", filepath.Base(args[0]), errCommand, err)
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			if compose {
				message := strings.ToLower(string(exit.Stderr))
				if strings.Contains(message, "'compose' is not a docker command") || strings.Contains(message, "unknown command: docker compose") {
					return nil, fmt.Errorf("docker compose is required on the %s (check docker compose version): %w", role, errCommand)
				}
			}
			if cause := failureCause(exit.Stderr, env); cause != "" {
				failure = fmt.Errorf("%w: %s", failure, cause)
			}
		}
		return nil, failure
	}
	return output, nil
}

// failureCause keeps the last lines of a tool's error output, safe to show on either machine.
func failureCause(stderr []byte, env map[string]string) string { return failureTail(stderr, env, 8) }

// failureTail is failureCause with the number of lines to keep.
func failureTail(stderr []byte, env map[string]string, keep int) string {
	lines := strings.Split(redactLog(stderr, env), "\n")
	text := strings.Join(lines[max(0, len(lines)-keep):], "\n")
	return strings.ToValidUTF8(text[max(0, len(text)-2000):], "")
}

// redactLog is output from outside, with the private values hidden and no control characters.
func redactLog(out []byte, env map[string]string) string {
	text := string(out)
	for key, value := range env {
		if len(value) >= 4 && !strings.HasPrefix(key, "GITSI_") {
			text = strings.ReplaceAll(text, value, "***")
		}
	}
	text = strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' {
			return r
		}
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return -1
		}
		return r
	}, text)
	return strings.TrimSpace(text)
}

// logTail is the end of a build log from offset from on, where the failure is: what an earlier command wrote is not this one's
// cause, and the file is not read whole.
func logTail(path string, from int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || info.Size() <= from {
		return nil
	}
	start := max(from, info.Size()-8<<10)
	buf := make([]byte, info.Size()-start)
	n, _ := f.ReadAt(buf, start)
	return buf[:n]
}
