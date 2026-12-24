package devstack

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/par"
	"github.com/ShizukaJiku/gitsi/internal/progress"
)

var hostPattern = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9._-]*$")
var commitPattern = regexp.MustCompile("^[0-9a-f]{40}([0-9a-f]{24})?$")

func validEndpoint(address string) bool {
	host, port, err := net.SplitHostPort(address)
	n, portErr := strconv.Atoi(port)
	return err == nil && portErr == nil && n > 0 && n <= 65535 && (hostPattern.MatchString(host) || net.ParseIP(host) != nil)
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
	// Without are the components left out of every selection although others require them (stop -force).
	Without []string
	// CheckedRoots are the authorities (DER) the edge verified each destination's certificate with.
	CheckedRoots map[string][]byte
	// Transient: Source is a temporary copy of a revision, outside the workspace.
	Transient  bool
	images     map[string]string // image IDs read at once, while nothing is built
	buildSlots chan struct{}     // the turns of what compiles while images are built; nil: no limit
	stopping   *stoppedNames     // what a stop leaves off, recorded only with the selection it leaves
}

// stoppedNames are State's Off and Without after a stop.
type stoppedNames struct{ off, without []string }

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
	Off              []string                   `json:"off,omitempty"`     // only in what another hub deployed: State's Off and Without
	Without          []string                   `json:"without,omitempty"`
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
	From      *EdgeSource      `json:"from,omitempty"`
}

// EdgeSource is where a source sent by an edge comes from: that machine, and the branch and commit it was on. They may exist
// only there; ServiceVersion's own are the mirrored ones the changes were applied to.
type EdgeSource struct {
	Edge   string `json:"edge"`
	Branch string `json:"branch,omitempty"` // empty: a detached HEAD
	Commit string `json:"commit"`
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
	e = e.LeaveOut(state, roots)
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
		p.Warnings = slices.Concat(e.outsideHosts(p), e.unsentMounts(p), e.trustOverridden(p), e.undeclaredReads(ctx, p))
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

// graph loads the Compose models of the environment and builds the dependency graph from them.
func (e Engine) graph(ctx context.Context) (graph, error) {
	if _, err := e.environment(); err != nil {
		return graph{}, err
	}
	models, err := e.composeModels(ctx)
	if err != nil {
		return graph{}, err
	}
	g, err := e.buildGraph(models)
	for name := range g.requires {
		g.requires[name] = slices.DeleteFunc(g.requires[name], func(dep string) bool { return slices.Contains(e.Without, dep) })
	}
	return g, err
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
	if len(input) == 0 {
		input = []string{"default"}
	}
	roots, err := m.Named(input)
	if err != nil {
		return nil, err
	}
	roots = append(roots, m.Always...)
	slices.Sort(roots)
	return slices.Compact(roots), nil
}

// Named are the components input names, by component or saved selection, and nothing else.
func (m Manifest) Named(input []string) ([]string, error) {
	var roots []string
	for _, name := range input {
		if selection, ok := m.Selections[name]; ok {
			roots = append(roots, selection...)
		} else if _, ok := m.Components[name]; ok {
			roots = append(roots, name)
		} else {
			return nil, fmt.Errorf("unknown service or selection %q", name)
		}
	}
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
			if err != nil && !strings.HasSuffix(err.Error(), "(exit status 2)") { // git's code for an origin that answers without the branch
				return fmt.Errorf("%s: could not read branch %s from %s: %w", name, repo.Branch, cmp.Or(repo.Origin, repo.Path), err)
			}
			return fmt.Errorf("%s: %s has no branch %s", name, cmp.Or(repo.Origin, repo.Path), repo.Branch)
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
