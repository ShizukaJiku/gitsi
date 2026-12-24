// Package devstackcmd exposes the devstack planner and executor through Gitsi.
package devstackcmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
)

type mod struct {
	sync func(context.Context, *module.Env, []config.MirrorRepo) (map[string]string, error)
}

// New registers the devstack workflow and its shared mirror operation.
func New(sync func(context.Context, *module.Env, []config.MirrorRepo) (map[string]string, error)) module.Module {
	return mod{sync: sync}
}

func (mod) Name() string { return "devstack" }

func (m mod) Commands() []module.Command {
	result := []module.Command{{
		Name: "__devstack_gateway", Summary: "Access the hub container's private devstack control", Hidden: true,
		Roles: module.Hub, Run: gatewayControl,
	}}
	result = append(result, developmentCommands()...)
	result = append(result,
		module.Command{Group: "devstack", Name: "proxy", Summary: "Keep this edge's build proxy open for the hub's builds", Roles: module.Edge,
			Feature: policy.Gateway, NeedsHub: true, Run: proxy},
		module.Command{Group: "devstack", Name: "proxies", JSON: true, Summary: "List the edges that keep a build proxy open", Roles: module.Hub,
			Run: proxies})
	result = append(result, module.Command{Group: "devstack", Name: "register", JSON: true, Summary: "Register a public project snapshot on the hub",
		Roles: module.Hub, Flags: []string{"-manifest"}, Run: registerProject})
	result = append(result, module.Command{Group: "devstack", Name: "checkout", JSON: true, Summary: "Create an editable Git checkout from the hub mirror",
		Roles: module.Hub, Flags: []string{"-manifest", "-project", "-service", "-path"}, Run: checkout})
	result = append(result, module.Command{Group: "devstack", Name: "config", JSON: true, Summary: "List, prepare or import private devstack values on this machine",
		Roles: module.Both, Flags: []string{"-manifest", "-project", "-env", "-service", "-file", "-out", "-format"}, Run: configValues})
	for _, def := range []struct {
		name, summary  string
		services, json bool
	}{
		{"inspect", "Show direct and inverse component dependencies", false, true},
		{"plan", "Resolve the changes for a selection without applying them", true, true},
		{"routes", "Show what each consumer of a remote destination resolves, live, after up", false, true},
		{"doctor", "Report every problem that would stop up, with the command that fixes each", true, true},
		{"up", "Prepare the workspace and start a selection", true, false},
		{"connect", "Keep open, apart from up, the destinations of what is applied on the hub", false, false},
		{"status", "Show the last applied plan and any failed stage", false, true},
		{"watch", "Apply new mirror revisions to the selected stack on the hub", false, false},
		{"stop", "Stop selected roots and preserve shared dependencies and volumes", true, false},
	} {
		flags := []string{"-manifest", "-project", "-env"}
		if def.services {
			flags = append(flags, "-service")
		}
		if def.json {
			flags = append(flags, "-json")
		}
		if def.name == "plan" || def.name == "up" {
			flags = append(flags, "-worktree")
		}
		if def.name == "plan" {
			flags = append(flags, "-all", "-update", "-only")
		}
		if def.name == "doctor" || def.name == "up" {
			flags = append(flags, "-fix", "-values-file")
		}
		if def.name == "stop" {
			flags = append(flags, "-force")
		}
		if def.name == "doctor" {
			flags = append(flags, "-ca-out")
		}
		if def.name == "up" {
			flags = append(flags, "-update", "-only", "-force", "-keep-on-failure")
		}
		roles := module.Both
		if def.name == "watch" {
			roles = module.Hub
		}
		if def.name == "connect" {
			roles = module.Edge
			flags = append(flags, "-stop")
		}
		result = append(result, module.Command{Group: "devstack", Name: def.name, Summary: def.summary, JSON: def.name != "watch" && def.name != "connect", Roles: roles, Flags: flags,
			Run: func(ctx context.Context, env *module.Env, args []string) error {
				return m.run(ctx, env, def.name, def.services, def.json, args)
			}})
	}
	return result
}

type selection []string

func (s *selection) String() string { return strings.Join(*s, ",") }
func (s *selection) Set(v string) error {
	if strings.TrimSpace(v) == "" {
		return errors.New("service must be a component or selection name")
	}
	*s = append(*s, v)
	return nil
}

type worktreeFlags map[string]string

func (w worktreeFlags) String() string { return "" }

func (w worktreeFlags) Set(value string) error {
	repo, path, ok := strings.Cut(value, "=")
	if !ok || strings.TrimSpace(repo) == "" || strings.TrimSpace(path) == "" {
		return errors.New("worktree must be repository=path")
	}
	if _, exists := w[repo]; exists {
		return fmt.Errorf("worktree for %s was supplied more than once", repo)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	w[repo] = abs
	return nil
}

func workspace(env *module.Env, project string, hub bool) (string, error) {
	dir := os.Getenv("GITSI_DEVSTACK_HOME")
	if dir == "" {
		if hub {
			lay, err := env.HubLayout(context.Background())
			if err != nil {
				return "", err
			}
			dir = devstack.Root(lay.Home)
		} else {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			dir = filepath.Join(home, ".gitsi", "devstack")
		}
	}
	return filepath.Abs(filepath.Join(dir, project))
}

// runOptions are the flags of the devstack verbs that read a manifest.
type runOptions struct {
	filename, project, environment string
	services                       selection
	worktrees                      worktreeFlags
	fix                            fixMode
	update                         updateMode
	force, keep, all, json         bool
	stopGateway                    bool // connect -stop
}

func parseRun(env *module.Env, verb string, serviceFlag, jsonFlag bool, args []string) (runOptions, []string, error) {
	o := runOptions{worktrees: worktreeFlags{}, json: env.JSON}
	fs := module.NewFlagSet("devstack "+verb, env.Stderr)
	fs.StringVar(&o.filename, "manifest", "", "path to the versioned devstack YAML (default devstack.yml)")
	fs.StringVar(&o.project, "project", "", "registered hub project name")
	fs.StringVar(&o.environment, "env", "local", "manifest environment")
	if verb == "plan" || verb == "up" {
		fs.Var(o.worktrees, "worktree", "build a selected repository from repository=path on this machine (repeatable)")
	}
	if verb == "doctor" || verb == "up" {
		fs.BoolVar(&o.fix.on, "fix", false, "fix each missing or invalid value (from -values-file, then by asking) and check again")
		fs.StringVar(&o.fix.file, "values-file", "", "file (.env or JSON) to take the missing values from; implies -fix")
		o.fix.ask = verb == "up"
	}
	if verb == "doctor" {
		fs.StringVar(&o.fix.authorities, "ca-out", "", "on the edge, write to this file (PEM) the certificate authorities of the destinations, for trust.file")
	}
	if verb == "up" || verb == "plan" {
		fs.BoolVar(&o.update.all, "update", false, "bring new commits; without it what is deployed keeps its commit")
		fs.Var((*selection)(&o.update.only), "only", "with -update, bring new commits only for this service (repeatable); the rest keeps its commits, but what differs from the plan is still deployed")
	}
	if verb == "plan" {
		fs.BoolVar(&o.all, "all", false, "show every selected component, not only the ones that change")
	}
	if verb == "up" {
		fs.BoolVar(&o.keep, "keep-on-failure", false, "if the up fails, leave what already runs; the next up retries what failed")
		fs.BoolVar(&o.force, "force", false, "resolve branches from origin and roll out every component, changed or not")
	}
	if verb == "stop" {
		fs.BoolVar(&o.force, "force", false, "stop what -service names even if what keeps running needs it; it stays off until an up names it")
	}
	if verb == "connect" {
		fs.BoolVar(&o.stopGateway, "stop", false, "close the destinations another terminal of this machine keeps open; the stack keeps running")
	}
	if serviceFlag {
		fs.Var(&o.services, "service", "component or saved selection (repeatable)")
	}
	if jsonFlag {
		fs.BoolVar(&o.json, "json", env.JSON, "write JSON")
	}
	pos, err := module.ParseInterleaved(fs, args)
	return o, pos, err
}

func (m mod) run(ctx context.Context, env *module.Env, verb string, serviceFlag, jsonFlag bool, args []string) error {
	o, pos, err := parseRun(env, verb, serviceFlag, jsonFlag, args)
	if err != nil {
		if !serviceFlag && strings.HasSuffix(err.Error(), "not defined: -service") {
			return fmt.Errorf("devstack %s is about everything that is applied and takes no -service; `gitsi devstack up` and `stop` choose services", verb)
		}
		return err
	}
	if verb == "inspect" && len(pos) != 1 {
		return errors.New("usage: gitsi devstack inspect <component>")
	}
	if verb != "inspect" && len(pos) != 0 {
		if hint := projectHint(ctx, env, pos, verb, true); hint != nil {
			return hint
		}
		return fmt.Errorf("unexpected operand %q; use --service for a component or saved selection", pos[0])
	}
	e, path, revision, err := loadEngine(ctx, env, verb, o)
	if err != nil {
		return err
	}
	manifest := e.Manifest
	if err := o.update.validate(manifest); err != nil {
		return err
	}
	o.update.all = o.update.all || o.force // force deploys everything again, from the branches
	if verb == "inspect" {
		return inspectVerb(ctx, env, e, pos[0], o.json)
	}
	var roots []string
	if len(o.services) > 0 {
		if o.update.named, err = manifest.Named(o.services); err != nil {
			return err
		}
	}
	if verb == "stop" {
		roots = o.update.named // not the ones every selection includes: they stop when they are named too
	} else if verb == "up" || verb == "plan" || verb == "doctor" || len(o.services) > 0 {
		roots, err = manifest.Roots(o.services)
		if err != nil {
			return err
		}
	}
	if manifest.Mode == "hub" && env.Config.Role == config.RoleEdge {
		if o.stopGateway {
			return stopEdgeGateway(ctx, env, manifest.Project)
		}
		if err := prepareEdge(env, &e, verb, revision, o); err != nil {
			return err
		}
		return m.distributed(ctx, env, verb, path, revision, e, roots, o.json, o.fix, o.update, o.force, o.keep, o.all)
	}
	if verb == "connect" {
		return errors.New("connect keeps an edge's destinations open for a hub: this devstack runs on this machine")
	}
	e.Work, err = workspace(env, manifest.Project, manifest.Mode == "hub")
	if err != nil {
		return err
	}
	if manifest.Mode == "hub" {
		lay, err := env.HubLayout(ctx)
		if err != nil {
			return err
		}
		e.Bridge = filepath.FromSlash(lay.Repos)
	}
	switch verb {
	case "routes":
		reply, err := liveRoutes(ctx, e)
		if err != nil {
			return err
		}
		return printRoutes(env, reply, o.json)
	case "doctor":
		return doctorVerb(ctx, env, e, roots, o)
	case "watch":
		return e.Watch(ctx, env.Stdout)
	case "status":
		return statusVerb(ctx, env, e, o.json)
	case "plan":
		return planVerb(ctx, env, e, roots, o)
	case "up":
		return upVerb(ctx, env, e, roots, o)
	case "stop":
		return stopVerb(ctx, env, e, roots, o)
	}
	return errors.New("unknown devstack command")
}

// loadEngine finds the manifest, reads it with the Docker this machine has and builds the engine for it.
func loadEngine(ctx context.Context, env *module.Env, verb string, o runOptions) (e devstack.Engine, path, revision string, err error) {
	finishLoading := func() {}
	if verb == "up" || verb == "plan" || verb == "stop" {
		started := time.Now()
		report, stop := env.Progress().Track("Loading devstack project and Compose configuration")
		reported := false
		finishLoading = func() { // the explicit call after Read times the load; the deferred one only cleans up on an early error
			if reported {
				return
			}
			reported = true
			report(fmt.Sprintf("Loaded project and Compose configuration in %s", time.Since(started).Round(time.Millisecond)))
			stop()
		}
		defer finishLoading()
	}
	path, revision, err = selectManifest(ctx, env, o.filename, o.project)
	if err != nil {
		return e, "", "", err
	}
	if _, err := os.Stat(path); err != nil {
		return e, "", "", err
	}
	run, dockerContext := devstack.ExecOn(string(env.Config.Role)), "default"
	if (verb == "up" || verb == "plan" || verb == "connect" || revision != "") && env.Config.Role == config.RoleEdge && env.Transport != nil {
		if _, err := run(ctx, filepath.Dir(path), nil, nil, "docker", "compose", "version"); err != nil {
			run, dockerContext, err = prepareDocker(ctx, env)
			if err != nil {
				return e, "", "", err
			}
		}
	}
	manifest, err := devstack.Read(ctx, run, path)
	finishLoading()
	if err != nil {
		return e, "", "", err
	}
	if revision != "" && (manifest.Project != o.project || manifest.Mode != "hub") {
		return e, "", "", errors.New("registered manifest does not match the selected hub project")
	}
	if _, ok := manifest.Environments[o.environment]; !ok {
		return e, "", "", fmt.Errorf("unknown environment %q", o.environment)
	}
	e = devstack.Engine{Manifest: manifest, Env: o.environment, Source: filepath.Dir(path), Run: run, DockerContext: dockerContext, Gateway: hubGateway, Worktrees: o.worktrees,
		Provider: func(name string) error { _, err := providerHandler(env, name); return err }, KeepOnFailure: o.keep, Force: o.force, Verbose: env.Verbose}
	return e, path, revision, nil
}

// prepareEdge checks what an edge needs before it drives a hub's devstack, and reads the values only the edge has.
func prepareEdge(env *module.Env, e *devstack.Engine, verb, revision string, o runOptions) error {
	if len(o.worktrees) > 0 {
		return errors.New("run devstack with --worktree on the hub where the working copy lives")
	}
	if env.Transport == nil {
		return errors.New("this manifest requires a paired Gitsi hub")
	}
	if err := policy.Check(env.Config.Policy, policy.Exec); err != nil {
		return err
	}
	if verb != "up" && verb != "plan" && verb != "doctor" && verb != "connect" {
		return nil
	}
	var err error
	e.Work, err = workspace(env, e.Manifest.Project, false)
	if err != nil {
		return err
	}
	if err := e.LoadEdgeValues(); err != nil {
		return err
	}
	if verb == "up" || (verb == "plan" || verb == "connect") && revision == "" {
		return policy.Check(env.Config.Policy, policy.Send)
	}
	return nil
}

func inspectVerb(ctx context.Context, env *module.Env, e devstack.Engine, component string, jsonOutput bool) error {
	info, err := e.Inspect(ctx, component)
	if err != nil {
		return err
	}
	if jsonOutput {
		return env.PrintJSON(info)
	}
	fmt.Fprintf(env.Stdout, "%s\nRequires: %s\nRequired by: %s\nUses: %s\nUsed by: %s\n", info.Name, strings.Join(info.Requires, ", "), strings.Join(info.RequiredBy, ", "), strings.Join(info.Uses, ", "), strings.Join(info.UsedBy, ", "))
	return nil
}

func doctorVerb(ctx context.Context, env *module.Env, e devstack.Engine, roots []string, o runOptions) error {
	if o.fix.authorities != "" {
		return errors.New("-ca-out runs on the edge that reaches the destinations")
	}
	if s, err := e.Status(); err == nil {
		roots, _ = e.LeaveOff(s, roots, o.update.named)
	}
	findings := append(e.DiagnoseHub(ctx, roots), gatewayFindings(ctx, e)...)
	if (o.fix.on || o.fix.file != "") && devstack.Blocks(findings) {
		n, err := fixValues(ctx, env, e, false, o.project, o.fix.file, findings)
		if err != nil {
			return err
		}
		if n > 0 {
			findings = append(e.DiagnoseHub(ctx, roots), gatewayFindings(ctx, e)...)
		}
	}
	return doctor(env, e, findings, o.project, o.json)
}

func statusVerb(ctx context.Context, env *module.Env, e devstack.Engine, jsonOutput bool) error {
	s, err := e.Status()
	if err != nil {
		return err
	}
	if e.Manifest.Mode == "hub" && hasRemote(s.Applied) {
		s.Destinations, s.OldGateway = observeGateway(ctx, e, s)
	}
	s.Usage = measureUsage(ctx, e, s)
	return printState(env, s, jsonOutput)
}

// measureUsage is what the applied selection uses, nil when nothing runs or Docker does not say: status is still an answer without it.
func measureUsage(ctx context.Context, e devstack.Engine, s devstack.State) *devstack.StackUsage {
	if s.Applied == nil {
		return nil
	}
	var err error
	if s.Source != "" && s.Source != e.Source { // of what is deployed; the hub's status comes without a manifest
		e.Source = s.Source
		if e.Manifest, err = devstack.Read(ctx, e.Run, filepath.Join(e.Source, "devstack.yml")); err != nil {
			return nil
		}
	}
	usage, err := e.MeasureUsage(ctx, *s.Applied)
	if err != nil {
		return nil
	}
	return usage
}

func planVerb(ctx context.Context, env *module.Env, e devstack.Engine, roots []string, o runOptions) error {
	report, stop := env.Progress().Track("Preparing the devstack plan")
	defer stop()
	e.Progress = report
	s, err := e.Status()
	if err != nil {
		return err
	}
	roots, off := e.LeaveOff(s, roots, o.update.named)
	if err := keepCommits(ctx, &e, roots, s, o.update); err != nil {
		return err
	}
	p, err := e.Preview(ctx, roots, s)
	p.Warnings = append(p.Warnings, offNotice(p, append(off, e.LeaveOut(s, roots).Without...))...)
	p.Report(err)
	if err == nil {
		e.Progress("Resolving repository revisions")
		p.Report(e.ResolveVersions(ctx, &p))
		planChanges(ctx, e, &p, s)
	}
	stop()
	return printPlanResult(env, p, o.json, o.all)
}

func upVerb(ctx context.Context, env *module.Env, e devstack.Engine, roots []string, o runOptions) error {
	steps := env.Progress().Steps()
	e.Progress = func(message string) { upProgress(steps, message) }
	e.Stage = stageProgress(steps)
	defer steps.Close()
	bound, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	if e.Manifest.Mode == "hub" && len(e.Manifest.Environments[e.Env].Targets) > 0 {
		prior, err := e.Status()
		if err != nil {
			return err
		}
		roots, _ = e.LeaveOff(prior, roots, o.update.named)
		p, err := e.LeaveOut(prior, roots).Resolve(bound, prior.Roots(e.Env, roots))
		if err != nil {
			return err
		}
		if hasRemote(&p) {
			return errors.New("start this remote selection from the paired edge")
		}
	}
	prior, err := e.Status()
	if err != nil {
		return err
	}
	roots, _ = e.LeaveOff(prior, roots, o.update.named) // printState says what stays off
	if err := keepCommits(bound, &e, roots, prior, o.update); err != nil {
		return err
	}
	s, err := e.Apply(bound, roots, false)
	if err != nil {
		return err
	}
	e.ReportNewer(bound, s)
	steps.Close()
	return printState(env, s, o.json)
}

func stopVerb(ctx context.Context, env *module.Env, e devstack.Engine, roots []string, o runOptions) error {
	report, stop := env.Progress().Track("Stopping the devstack selection")
	e.Progress = report
	defer stop()
	bound, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	s, err := e.Stop(bound, roots)
	if err != nil {
		return err
	}
	stop()
	if err := printState(env, s, o.json); err != nil {
		return err
	}
	printStillRunning(env, s, roots, o.project, e.Env, o.json)
	return nil
}

// keepCommits fixes, on the hub, the commits that stay deployed. In local mode every up builds what the clones have now.
func keepCommits(ctx context.Context, e *devstack.Engine, roots []string, s devstack.State, update updateMode) error {
	if e.Manifest.Mode != "hub" {
		return nil
	}
	p, err := e.LeaveOut(s, roots).Resolve(ctx, s.Roots(e.Env, roots))
	if err != nil {
		return nil // reported by what follows
	}
	if e.Versions, err = pinnedVersions(p, s, update); err != nil {
		return err
	}
	for repo := range e.Worktrees {
		delete(e.Versions, repo)
	}
	return nil
}

// planChanges adds to the plan what an up would do. Without it the plan still shows the whole selection.
func planChanges(ctx context.Context, e devstack.Engine, p *devstack.Plan, s devstack.State) {
	e.Progress("Comparing the plan with what runs")
	if err := e.PlanChanges(ctx, p, s); err != nil {
		p.Warnings = append(p.Warnings, "the changes are not shown, the whole selection is: "+err.Error())
	}
}

func printPlanResult(env *module.Env, p devstack.Plan, jsonOutput, all bool) error {
	if err := printPlan(env, p, jsonOutput, all); err != nil {
		return err
	}
	if len(p.Errors) > 0 {
		return &module.ExitError{Code: 1}
	}
	return nil
}

// printPlan writes what an up would change, or with all (or when the changes are unknown) the whole selection, where each remote
// destination shows the way a consumer's connection takes to reach it.
func printPlan(env *module.Env, p devstack.Plan, jsonOutput, all bool) error {
	if jsonOutput {
		return env.PrintJSON(p)
	}
	printChanges(env.Stdout, p)
	for _, item := range p.Components {
		if len(p.Changes) > 0 && !all {
			break
		}
		fmt.Fprintf(env.Stdout, "  %s: %s (%s)\n", item.Name, item.Action, shortReasons(item.Reasons))
		if item.Target != "" {
			if item.Gateway != "" {
				fmt.Fprintf(env.Stdout, "    %s: %s -> %s -> listener %s:%d -> %s\n", item.Protocol, shortReasons(item.Consumers), item.Gateway, item.Network, item.Port, item.Target)
			} else {
				fmt.Fprintf(env.Stdout, "    %s via %s (listener %s:%d)\n", item.Protocol, item.Target, item.Network, item.Port)
			}
		}
		if item.Repo != "" {
			version := p.ServiceSource(item)
			fmt.Fprintf(env.Stdout, "    %s/%s @ %s\n", item.Repo, version.Branch, version.Commit)
			if tree := version.Worktree; tree != nil {
				fmt.Fprintf(env.Stdout, "    local worktree %s (uncommitted changes: %t)\n", tree.Digest, tree.Dirty)
				if version.From != nil {
					fmt.Fprintf(env.Stdout, "    sent from %s\n", sourceLabel(*version.From))
				}
			}
			if version.DebugPort != 0 {
				fmt.Fprintf(env.Stdout, "    JVM debugger at 127.0.0.1:%d\n", version.DebugPort)
			}
		}
		// the files a value may come from are in --json; here only the values the component insists on
		if keys := requiredKeys(item.Values); len(keys) > 0 {
			fmt.Fprintf(env.Stdout, "    needs: %s\n", strings.Join(keys, ", "))
		}
	}
	for _, warning := range p.Warnings {
		fmt.Fprintf(env.Stdout, "Warning: %s\n", warning)
	}
	if len(p.Errors) > 0 {
		findings := make([]devstack.Finding, 0, len(p.Errors))
		for _, problem := range p.Errors {
			side := "hub"
			if strings.Contains(problem, ": edge variable ") {
				side = "edge"
			}
			findings = append(findings, devstack.BlockingFinding(side, errors.New(problem)))
		}
		printDoctor(env.Stderr, p.Project, p.Environment, doctorReport(findings, p.Project, p.Environment), nil)
	}
	return nil
}

// shortReasons keeps the first three reasons of a long list ("required by" can name twenty components).
func shortReasons(reasons []string) string {
	return andMore(reasons, 3)
}

func requiredKeys(values []string) []string {
	var keys []string
	for _, v := range values {
		if key, ok := strings.CutPrefix(v, "required:"); ok {
			keys = append(keys, key)
		}
	}
	return keys
}

// printStillRunning says, after a stop of roots, which of them others keep running, what else runs and why, and how to stop it all.
func printStillRunning(env *module.Env, s devstack.State, roots []string, project, profile string, jsonOutput bool) {
	if jsonOutput || s.Applied == nil {
		return
	}
	for _, item := range s.Applied.Components {
		if slices.Contains(roots, item.Name) {
			fmt.Fprintf(env.Stdout, "Not stopped: %s, because what keeps running needs it (%s). It stops with the last of them, or now, whatever they lose, with -force.\n", item.Name, strings.Join(item.Reasons, ", "))
		}
	}
	left := false
	for _, item := range s.Applied.Components {
		if item.Kind == "remote" || item.Kind == "virtual" {
			continue
		}
		left = true
		fmt.Fprintf(env.Stdout, "Still running: %s (%s)\n", item.Name, strings.Join(item.Reasons, ", "))
	}
	if left {
		cmd := "gitsi devstack stop"
		if project != "" {
			cmd += " --project " + project
		}
		fmt.Fprintf(env.Stdout, "To stop everything in this environment, run `%s --env %s` without --service.\n", cmd, profile)
	}
}

// offNotice says what was stopped by name and up leaves off; not what runs anyway because something needs it.
func offNotice(p devstack.Plan, off []string) []string {
	off = slices.DeleteFunc(slices.Compact(slices.Sorted(slices.Values(off))), func(name string) bool {
		return slices.ContainsFunc(p.Components, func(c devstack.Planned) bool { return c.Name == name })
	})
	if len(off) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("Left off, as it was stopped: %s. To start it again: gitsi devstack up --env %s --service %s",
		strings.Join(off, ", "), p.Environment, strings.Join(off, " --service "))}
}

func printState(env *module.Env, s devstack.State, jsonOutput bool) error {
	if jsonOutput {
		return env.PrintJSON(s)
	}
	if s.Applied == nil {
		fmt.Fprintln(env.Stdout, "No selection applied.")
	} else {
		printApplied(env.Stdout, *s.Applied, s.Destinations, s.Usage)
	}
	if s.Applied != nil {
		for _, notice := range offNotice(*s.Applied, s.Off) {
			fmt.Fprintln(env.Stdout, notice)
		}
	}
	if s.Stage != "" {
		fmt.Fprintf(env.Stdout, "Stage: %s\n", s.Stage)
		if s.Failure != "" {
			fmt.Fprintln(env.Stdout, s.Failure)
		}
	}
	if s.Applied != nil {
		if message := disconnected(s.Applied.Environment, s.Destinations); message != "" {
			fmt.Fprintln(env.Stdout, "Warning: "+message)
		}
		if message := blocked(s.Destinations); message != "" {
			fmt.Fprintln(env.Stdout, "Warning: "+message)
		}
	}
	if s.OldGateway != "" {
		fmt.Fprintln(env.Stdout, "Warning: "+s.OldGateway)
	}
	if s.Kept {
		fmt.Fprintln(env.Stdout, "Kept after a failed up: what started keeps running; run up again to retry, or devstack stop to go back")
	}
	if s.Restoration != "" {
		fmt.Fprintf(env.Stdout, "Restoration: %s\n", s.Restoration)
	}
	for _, name := range slices.Sorted(maps.Keys(s.MirrorNotices)) {
		ref := s.MirrorNotices[name]
		fmt.Fprintf(env.Stdout, "Mirror %s/%s reached %s; selected service build held\n", name, ref.Branch, ref.Commit)
	}
	return nil
}
