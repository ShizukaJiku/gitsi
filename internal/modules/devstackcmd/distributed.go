package devstackcmd

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/layout"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// request is the arguments of the devstack.<verb> hub operations; the verb travels as the operation's name.
type request struct {
	Verb        string                               `json:"-"`
	Project     string                               `json:"project"`
	Environment string                               `json:"environment,omitempty"`
	Item        string                               `json:"item,omitempty"`
	Revision    string                               `json:"revision,omitempty"`
	Roots       []string                             `json:"roots,omitempty"`
	Versions    map[string]string                    `json:"versions,omitempty"`
	Command     gateway.Command                      `json:"command"`
	Candidates  map[string]*gateway.DevstackListener `json:"candidates,omitempty"`
	Observe     bool                                 `json:"observe,omitempty"`
	Proxy       string                               `json:"proxy,omitempty"`
	Values      map[string]string                    `json:"values,omitempty"` // devstack.setvalues only; never logged
	Keep        bool                                 `json:"keep_on_failure,omitempty"`
	Force       bool                                 `json:"force,omitempty"` // up: roll out what did not change too
	Verbose     bool                                 `json:"verbose,omitempty"`
	TLSNames    map[string]string                    `json:"tls_names,omitempty"`   // devstack.doctor: what the edge verified
	Authorities map[string][]byte                    `json:"authorities,omitempty"` // devstack.doctor: the authorities it verified it with
}

var projectName = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,62}$")
var mailboxID = regexp.MustCompile("^[a-f0-9]{16}$")

// hubVerbs are the devstack operations the hub serves, as devstack.<verb>.
var hubVerbs = []string{"registered", "status", "plan", "check", "recover", "up", "stop", "gateway", "config", "doctor", "routes", "setvalues"}

// remote asks the hub's gitsi for devstack.<verb> and shows the operation's progress events as they arrive.
func remote(ctx context.Context, env *module.Env, r request, result any) error {
	var onEvent func(hubop.Event)
	var report func(string)
	started := time.Now()
	switch {
	case env.Quiet:
	case r.Verb == "up":
		// up runs on the hub but its progress is shown here: drive the same Compose-style phase rows as a local up from the
		// hub's stage events, with the per-component reports as live detail.
		fmt.Fprintln(env.Stderr, "Starting the devstack on the hub")
		steps := env.Progress().Steps()
		defer steps.Close()
		onEvent = func(e hubop.Event) {
			switch e.Type {
			case "stage":
				if label, state, shown := phaseOf(e.Message); shown {
					steps.Begin(label, state)
				}
			case "stage-fail":
				steps.Fail()
			case "progress":
				upProgress(steps, e.Message)
			}
		}
	default:
		if label := remoteLabel(r.Verb); label != "" {
			var stop func()
			report, stop = env.Progress().Track(label)
			defer stop()
			onEvent = func(e hubop.Event) {
				if e.Type == "progress" {
					report(e.Message)
				}
			}
		}
	}
	if result != nil {
		reflect.ValueOf(result).Elem().SetZero() // a reply omits empty fields: keep none of an earlier one
	}
	err := env.CallHub(ctx, "devstack."+r.Verb, r, result, onEvent)
	if report != nil {
		label := remoteLabel(r.Verb)
		state := "completed"
		if err != nil {
			state = "failed"
		}
		report(fmt.Sprintf("%s %s in %s", label, state, time.Since(started).Round(time.Millisecond)))
	}
	return err
}

// remoteLabel is the single activity line shown while a hub verb other than up runs.
func remoteLabel(verb string) string {
	switch verb {
	case "plan":
		return "Preparing the devstack plan on the hub"
	case "check":
		return "Checking deployment prerequisites on the hub"
	case "stop":
		return "Stopping the devstack selection on the hub"
	case "recover":
		return "Checking the previous devstack deployment on the hub"
	}
	return ""
}

// unansweredUp tells what an up whose call failed reports. An error the hub answered is the outcome. Without an answer (ssh
// broke, the hub's gitsi stopped, the edge was cancelled) the edge cannot know whether the change ran: it shows the hub's state
// instead of guessing success or failure, and never applies again on its own.
func unansweredUp(ctx context.Context, env *module.Env, r request, err error, jsonOutput bool) error {
	if !hubop.Unanswered(err) {
		return err // the hub answered, or nothing reached it: that is the outcome
	}
	kind := fault.Other
	if fe, ok := fault.As(err); ok {
		kind = fe.Kind
	}
	lost := func(msg, hint string) error { return &fault.Error{Kind: kind, Msg: msg, Hint: hint, Err: err} }
	const finish = "the next devstack up or stop finishes an interrupted change first"
	if ctx.Err() != nil {
		return lost("devstack up stopped before the hub answered: its change may be unfinished",
			"gitsi devstack status shows the hub's state; "+finish)
	}
	ask, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	r.Verb, r.Observe = "status", false
	var state devstack.State
	if serr := remote(ask, env, r, &state); serr != nil {
		return lost("devstack up got no answer from the hub, and asking for its state failed too ("+serr.Error()+")",
			"when the hub answers, gitsi devstack status shows its state; "+finish)
	}
	if perr := printState(env, state, jsonOutput); perr != nil {
		return perr
	}
	if state.InProgress {
		return lost(fmt.Sprintf("devstack up got no answer from the hub, whose change is unfinished (stage %s): it may still be running", state.Stage),
			"gitsi devstack status shows when it ends; "+finish)
	}
	return lost("devstack up got no answer from the hub; the state above is the hub's current one",
		"if it lacks what you asked for, run devstack up again")
}

func sendBundle(ctx context.Context, env *module.Env, file string, m devstack.Manifest, forPlan bool) (string, error) {
	f, err := os.CreateTemp("", "gitsi-devstack-*.tar.gz")
	if err != nil {
		return "", err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := devstack.Bundle(file, m, f); err != nil {
		return "", err
	}
	n, err := f.Seek(0, 2)
	if err != nil {
		return "", err
	}
	name := "devstack-project"
	if forPlan {
		var nonce [12]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return "", err
		}
		name = fmt.Sprintf("devstack-plan-%x", nonce[:])
	}
	item, err := mailbox.NewItem(mailbox.Dir, name, f, n)
	if err != nil {
		return "", err
	}
	item.Enc = mailbox.EncGzip
	conn, err := hubclient.Dial(ctx, env.Transport, mailbox.CapDrop)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	client := mailbox.NewClient(conn.RW)
	client.Abort = func() { conn.Close() }
	stored, err := client.Put(ctx, item, f, env.Progress().Transfer("Project files", n, "verifying on the hub"))
	if err != nil {
		return "", err
	}
	_ = policy.Audit(env.Config.Policy, "devstack.send", m.Project+" "+stored.ID)
	return stored.ID, nil
}

// edgeRun is one devstack command an edge drives on its hub.
type edgeRun struct {
	env            *module.Env
	e              devstack.Engine
	req            request
	path, revision string
	json           bool
}

func (m mod) distributed(ctx context.Context, env *module.Env, verb, path, revision string, e devstack.Engine, roots []string, jsonOutput bool, fix fixMode, update updateMode, force, keep, all bool) error {
	bound, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	r := &edgeRun{env: env, e: e, path: path, revision: revision, json: jsonOutput,
		req: request{Verb: "status", Project: e.Manifest.Project, Environment: e.Env, Roots: roots, Observe: verb == "status", Revision: revision}}
	switch verb {
	case "stop":
		r.req.Force = force
		return r.stop(bound)
	case "routes":
		r.req.Verb = "routes"
		var reply routesReply
		if err := remote(bound, env, r.req, &reply); err != nil {
			return err
		}
		return printRoutes(env, reply, jsonOutput)
	case "doctor":
		return r.doctor(bound, roots, fix, update)
	case "plan":
		return r.plan(bound, roots, update, all)
	case "status":
		var state devstack.State
		if err := remote(bound, env, r.req, &state); err != nil {
			return err
		}
		if err := printState(env, state, jsonOutput); err != nil || jsonOutput {
			return err
		}
		printEdgeGateway(bound, env, r.req)
		return nil
	}
	release, err := waitEdgeSelectionLock(bound, r.env.Stderr, r.req.Project)
	if err != nil {
		return err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	state, err := r.recover(bound, verb)
	if err != nil {
		return err
	}
	p, pins, err := r.prepare(bound, verb, state, roots, fix, update)
	if err != nil {
		return err
	}
	var edge edgeGateway
	watchCtx, stopWatch := context.WithCancel(ctx)
	defer func() {
		stopWatch()
		if edge.watch != nil {
			select {
			case <-edge.watch:
			case <-time.After(12 * time.Second):
			}
		}
	}()
	if hasRemote(&p) {
		if edge, err = r.openGateway(watchCtx, bound, p); err != nil {
			return err
		}
	}
	if verb == "connect" {
		release()
		release = nil
		return connected(ctx, env, r.req, edge)
	}
	r.req.Candidates = edge.candidates
	if err := m.rollOut(ctx, bound, r, p, pins, keep, force); err != nil {
		return err
	}
	release()
	release = nil
	if edge.watch != nil {
		if !env.Quiet {
			fmt.Fprintf(env.Stderr, "The stack runs on the hub. This window keeps its remote destinations open: Ctrl+C here, or `%s` in another terminal, closes only them.\n", stopGatewayCommand(r.req))
		}
		return supervise(ctx, env, r.req, edge)
	}
	if hasRemote(&p) && !env.Quiet {
		fmt.Fprintf(env.Stderr, "Another terminal of this machine keeps the remote destinations open: when it closes, the stack loses them, until `%s`.\n", connectCommand(r.req))
	}
	return nil
}

func (r *edgeRun) stop(bound context.Context) error {
	release, err := waitEdgeSelectionLock(bound, r.env.Stderr, r.req.Project)
	if err != nil {
		return err
	}
	defer release()
	r.req.Verb = "stop"
	_ = policy.Audit(r.env.Config.Policy, "devstack.stop", r.e.Manifest.Project)
	var state devstack.State
	if err := remote(bound, r.env, r.req, &state); err != nil {
		return err
	}
	if err := printState(r.env, state, r.json); err != nil {
		return err
	}
	printStillRunning(r.env, state, r.req.Roots, r.req.Project, r.e.Env, r.json)
	return nil
}

func (r *edgeRun) doctor(bound context.Context, roots []string, fix fixMode, update updateMode) error {
	p, err := r.e.Resolve(bound, roots)
	if err != nil {
		return err
	}
	if r.revision != "" || r.path != "" {
		status := r.req
		status.Verb = "status"
		var state devstack.State
		if err := remote(bound, r.env, status, &state); err == nil { // a hub that does not answer is one of the findings below
			roots, _ = r.e.LeaveOff(state, roots, update.named)
			r.e = r.e.LeaveOut(state, roots)
			if p, err = r.e.Resolve(bound, roots); err != nil {
				return err
			}
		}
	}
	r.req.Roots = roots
	findings, err := checkEdge(bound, r.env, &r.e, p, r.req, r.revision, r.path, fix)
	if err != nil {
		return err
	}
	if fix.authorities != "" {
		if err := writeAuthorities(fix.authorities, r.e.CheckedRoots); err != nil {
			return err
		}
		fmt.Fprintf(r.env.Stderr, "Wrote the authorities of the destinations to %s: declare it in trust.file of the manifest.\n", fix.authorities)
	}
	return doctor(r.env, r.e, findings, r.req.Project, r.json)
}

func (r *edgeRun) plan(bound context.Context, roots []string, update updateMode, all bool) error {
	env, e, req, path, revision, jsonOutput := r.env, r.e, r.req, r.path, r.revision, r.json
	var state devstack.State
	if revision == "" {
		item, err := sendBundle(bound, env, path, e.Manifest, true)
		if err != nil {
			return err
		}
		req.Item = item
	}
	// The hub compares with the commits an up would bring, which only the edge can ask the origin for. What fails here is
	// reported below, with the rest of the plan.
	status := req
	status.Verb = "status"
	var off []string
	if err := remote(bound, env, status, &state); err == nil {
		roots, off = e.LeaveOff(state, roots, update.named)
		req.Roots, off = roots, append(off, e.LeaveOut(state, roots).Without...)
		if selected, err := e.LeaveOut(state, roots).Resolve(bound, state.Roots(e.Env, roots)); err == nil {
			if state.KeepsCommits {
				pins, err := pinnedVersions(selected, state, update)
				if err != nil {
					return err
				}
				maps.Copy(selected.Revisions, pins)
			}
			if e.ResolveVersions(bound, &selected) == nil {
				req.Versions = selected.Revisions
			}
		}
	}
	req.Verb = "plan"
	var p devstack.Plan
	if err := remote(bound, env, req, &p); err != nil {
		return err
	}
	for repo, commit := range req.Versions { // a hub without changes does not return them
		if _, selected := p.Revisions[repo]; selected {
			p.Revisions[repo] = commit
		}
	}
	p.Report(e.ValidateTargets(p))
	p.Report(e.ResolveVersions(bound, &p))
	p.Warnings = append(p.Warnings, offNotice(p, off)...)
	return printPlanResult(env, p, jsonOutput, all)
}

// recover asks the hub what runs, finishing what an interrupted up left. connect changes nothing on the hub.
func (r *edgeRun) recover(bound context.Context, verb string) (devstack.State, error) {
	var state devstack.State
	r.req.Verb = "recover"
	if verb == "connect" {
		r.req.Verb = "status"
	}
	if err := remote(bound, r.env, r.req, &state); err != nil {
		return state, err
	}
	if verb == "connect" {
		if state.Applied == nil || state.Applied.Environment != r.e.Env {
			return state, fmt.Errorf("nothing runs with --env %s: start it with gitsi devstack up", r.e.Env)
		}
		if !hasRemote(state.Applied) {
			return state, errors.New("nothing that runs uses a destination of this edge")
		}
	}
	return state, nil
}

// prepare resolves the selection, checks both sides, sends the project and returns the commits that are kept.
func (r *edgeRun) prepare(bound context.Context, verb string, state devstack.State, roots []string, fix fixMode, update updateMode) (devstack.Plan, map[string]string, error) {
	var none devstack.Plan
	roots, _ = r.e.LeaveOff(state, roots, update.named)
	r.e = r.e.LeaveOut(state, roots)
	roots = state.Roots(r.e.Env, roots)
	p, err := r.e.Resolve(bound, roots)
	if err != nil {
		return none, nil, err
	}
	r.req.Roots = p.Requested
	findings, err := checkEdge(bound, r.env, &r.e, p, r.req, r.revision, "", fix) // the hub checks a project given with --manifest below
	if err != nil {
		return none, nil, err
	}
	if devstack.Blocks(findings) {
		printDoctor(r.env.Stderr, r.req.Project, r.e.Env, doctorReport(findings, r.req.Project, r.e.Env), r.e.Manifest.KeyHelp(r.e.Env))
		return none, nil, &module.ExitError{Code: 1}
	}
	for _, f := range findings { // those about one component; the hub says the rest while it applies
		if f.Level == "warning" && f.Subject != "" && f.Subject != hubUnchecked {
			fmt.Fprintln(r.env.Stderr, "Warning: "+strings.TrimSuffix(line(f)+" -> "+f.Fix, " -> "))
		}
	}
	if err := r.e.ValidateTargets(p); err != nil {
		return none, nil, err
	}
	if r.revision == "" {
		r.req.Item, err = sendBundle(bound, r.env, r.path, r.e.Manifest, false)
		if err != nil {
			return none, nil, err
		}
	}
	if verb != "connect" {
		r.req.Verb = "check"
		if err := remote(bound, r.env, r.req, nil); err != nil {
			return none, nil, err
		}
	}
	// What keeps its commit skips the mirror/origin sync, the slow part over the VPN.
	pins := map[string]string{}
	if state.KeepsCommits { // an older hub only deploys the tip of each branch
		if pins, err = pinnedVersions(p, state, update); err != nil {
			return none, nil, err
		}
	}
	return p, pins, nil
}

// openGateway checks the destinations and supervises the edge's side of them until watchCtx ends.
func (r *edgeRun) openGateway(watchCtx, bound context.Context, p devstack.Plan) (edgeGateway, error) {
	if err := policy.Check(r.env.Config.Policy, policy.Gateway); err != nil {
		return edgeGateway{}, err
	}
	updateGateway, finish := r.env.Progress().Track("Checking DEV destinations and preparing the edge gateway")
	started := time.Now()
	edge, err := connectGateway(watchCtx, bound, r.env, r.e, p, r.req)
	state := "ready"
	if err != nil {
		state = "failed"
	}
	updateGateway(fmt.Sprintf("DEV destination and edge gateway checks %s in %s", state, time.Since(started).Round(time.Millisecond)))
	finish()
	return edge, err // on failure too: what it started is waited for
}

// rollOut brings the mirrors of what changes up to date and has the hub apply the selection.
func (m mod) rollOut(ctx, bound context.Context, r *edgeRun, p devstack.Plan, pins map[string]string, keep, force bool) error {
	env, e, req, jsonOutput := r.env, r.e, &r.req, r.json
	var state devstack.State
	var err error
	if len(pins) > 0 {
		_, stop := env.Progress().Track(describePins(pins, len(p.Revisions)))
		stop()
	}
	var repos []config.MirrorRepo
	for _, name := range missing(p, pins) {
		repo := e.Manifest.Repositories[name]
		repos = append(repos, config.MirrorRepo{Name: name, URL: repo.Origin, Branches: []string{repo.Branch}})
	}
	if len(repos) > 0 {
		mirrorEnv := *env
		mirrorEnv.Stdout = env.Stderr
		tips, err := m.sync(bound, &mirrorEnv, repos)
		if err != nil {
			return err
		}
		maps.Copy(pins, tips)
	}
	req.Versions = pins
	req.Verb, req.Keep, req.Force, req.Verbose = "up", keep, force, env.Verbose
	var stopProxy func()
	req.Proxy, stopProxy, err = buildProxy(bound, env, false, nil)
	if err != nil {
		return err
	}
	_ = policy.Audit(env.Config.Policy, "devstack.up", e.Manifest.Project+" "+e.Env)
	err = remote(bound, env, *req, &state)
	stopProxy() // it lasts as long as the builds, not as long as the supervised gateway
	if err != nil {
		return unansweredUp(ctx, env, *req, err, jsonOutput)
	}
	return printState(env, state, jsonOutput)
}

// HubOps are the devstack operations the hub serves (docs/HUB-OPS.md). Each needs exec, as every devstack command that
// reaches the hub does.
func (mod) HubOps() []module.HubOp {
	var ops []module.HubOp
	for _, verb := range hubVerbs {
		ops = append(ops, module.HubOp{Name: "devstack." + verb, Feature: policy.Exec, Quick: verb == "status" || verb == "registered",
			Run: func(ctx context.Context, env *module.Env, raw json.RawMessage, emit func(hubop.Event)) (any, error) {
				return hubRun(ctx, env, verb, raw, emit)
			}})
	}
	return append(ops, module.HubOp{Name: "devstack.develop", Feature: policy.Exec, Run: developOp})
}

func invalidRequest(message string) error {
	return &hubop.Error{Code: hubop.CodeInvalid, Message: message}
}

// hubRun runs one devstack verb on the hub. Every path comes from the hub's own layout and workspace, never from the request.
func hubRun(ctx context.Context, env *module.Env, verb string, raw json.RawMessage, emit func(hubop.Event)) (any, error) {
	var r request
	if err := hubop.Args(raw, &r); err != nil {
		return nil, err
	}
	r.Verb = verb
	if len(raw) > 128<<10 || !projectName.MatchString(r.Project) || safe.FileName(r.Project) != nil ||
		r.Verb != "registered" && !projectName.MatchString(r.Environment) || r.Proxy != "" && !proxyURL.MatchString(r.Proxy) {
		return nil, invalidRequest("invalid devstack request")
	}
	if err := useSessionDockerConfig(env); err != nil {
		return nil, fmt.Errorf("prepare Docker's configuration for the SSH session: %w", err)
	}
	work, err := workspace(env, r.Project, true)
	if err != nil {
		return nil, err
	}
	if r.Verb == "registered" {
		info, _, err := devstack.RegisteredProject(work, "")
		if err != nil {
			return nil, notRegistered(work, r.Project, err)
		}
		info.Source = devstack.SourceState(work)
		return info, nil
	}
	e := devstack.Engine{Work: work, Env: r.Environment, Run: devstack.ExecOn("hub"), DockerContext: "default", Versions: r.Versions, Candidates: r.Candidates, Gateway: hubGateway, Proxy: r.Proxy, Verbose: r.Verbose, CheckedTLSNames: r.TLSNames, CheckedRoots: r.Authorities,
		Progress: func(message string) { emit(hubop.Event{Type: "progress", Message: message}) }}
	if r.Verb == "up" {
		e.KeepOnFailure, e.Force = r.Keep, r.Force
		// Forward the Apply stage lifecycle so the edge can render Compose-style phase rows, like a local up.
		e.Stage = func(stage string) func(*error) {
			emit(hubop.Event{Type: "stage", Message: stage})
			return func(err *error) {
				if err != nil && *err != nil {
					emit(hubop.Event{Type: "stage-fail", Message: stage})
				}
			}
		}
	}
	if r.Verb == "status" {
		return hubStatus(ctx, e, r)
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	e.Bridge = filepath.FromSlash(lay.Repos)
	early, release, err := hubSource(&e, r, lay, work)
	if release != nil {
		defer release()
	}
	if err != nil || early != nil {
		return early, err
	}
	e.Manifest, err = devstack.Read(ctx, e.Run, filepath.Join(e.Source, "devstack.yml"))
	if err != nil {
		return nil, err
	}
	if e.Manifest.Project != r.Project || e.Manifest.Mode != "hub" {
		return nil, errors.New("received manifest does not match the requested hub project")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	switch r.Verb {
	case "plan":
		return hubPlan(ctx, e, r)
	case "config":
		return hubConfig(ctx, e, r)
	case "setvalues":
		return hubSetValues(e, r)
	case "routes":
		return liveRoutes(ctx, e)
	case "doctor":
		return hubDoctor(ctx, e, r, work), nil
	case "recover":
		if err := e.Recover(ctx); err != nil {
			return nil, err
		}
		state, err := e.Status()
		state.KeepsCommits = true
		return state, err
	case "check":
		return nil, e.Check(ctx, r.Roots)
	case "gateway":
		return hubGateway(ctx, e, r.Command)
	case "up":
		s, err := e.Apply(ctx, r.Roots, false)
		if err == nil {
			e.ReportNewer(ctx, s)
		}
		return s, err
	case "stop":
		e.Force = r.Force
		return e.Stop(ctx, r.Roots)
	}
	return nil, errors.New("unknown hub devstack operation")
}

func hubStatus(ctx context.Context, e devstack.Engine, r request) (any, error) {
	state, err := e.Status()
	if err != nil {
		return nil, err
	}
	if r.Observe {
		var usage *devstack.StackUsage
		var measuring sync.WaitGroup
		read := state                                               // its own copy: state changes below
		measuring.Go(func() { usage = measureUsage(ctx, e, read) }) // it samples for seconds: meanwhile, the gateway
		if hasRemote(state.Applied) {
			state.Destinations, state.OldGateway = observeGateway(ctx, e, state)
		}
		measuring.Wait()
		state.Usage = usage
	}
	state.KeepsCommits = true
	return state, nil
}

// hubSource points the engine at the project files of the request. early is the answer of a stop, recover or routes of a project
// with nothing applied; release, when not nil, drops the files of a plan.
func hubSource(e *devstack.Engine, r request, lay layout.Layout, work string) (early any, release func(), err error) {
	if r.Verb == "stop" || r.Verb == "recover" || r.Verb == "routes" {
		state, err := e.Status()
		if err != nil {
			return nil, nil, err
		}
		e.Source = state.Source
		if e.Source == "" {
			e.Source = state.PendingSource
		}
		if e.Source == "" {
			if r.Verb == "routes" {
				return nil, nil, errors.New("nothing is applied for this project: run devstack up first")
			}
			state.KeepsCommits = true
			return state, nil, nil
		}
	} else if r.Verb == "config" || r.Verb == "doctor" && r.Item == "" || r.Verb == "setvalues" {
		_, e.Source, err = devstack.RegisteredProject(work, "")
		if err != nil {
			return nil, nil, notRegistered(work, r.Project, err)
		}
	} else if r.Revision != "" {
		if r.Item != "" {
			return nil, nil, invalidRequest("choose a registered project revision or an uploaded bundle")
		}
		_, e.Source, err = devstack.RegisteredProject(work, r.Revision)
		if err != nil {
			return nil, nil, err
		}
	} else {
		if !mailboxID.MatchString(r.Item) {
			return nil, nil, invalidRequest("invalid project bundle ID")
		}
		store := &mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)}
		if r.Verb == "plan" || r.Verb == "doctor" {
			e.Source, release, err = devstack.PlanBundle(store, r.Item)
			if err != nil {
				return nil, nil, err
			}
			e.Transient = true
		} else {
			e.Source, err = devstack.InstallBundle(work, store, r.Item)
			if err != nil {
				return nil, nil, err
			}
		}
	}
	return nil, release, nil
}

func hubPlan(ctx context.Context, e devstack.Engine, r request) (any, error) {
	state, err := e.Status()
	if err != nil {
		return nil, err
	}
	p, err := e.Preview(ctx, r.Roots, state)
	p.Report(err)
	planChanges(ctx, e, &p, state)
	return p, nil
}

func hubConfig(ctx context.Context, e devstack.Engine, r request) (any, error) {
	if err := e.LoadPrivate(); err != nil {
		return nil, err
	}
	p, err := e.Resolve(ctx, r.Roots)
	if err != nil {
		return nil, err
	}
	return struct {
		Keys map[string]bool `json:"keys"`
	}{e.HubKeys(p)}, nil
}

// hubSetValues stores values sent by an edge as the hub's own: it refuses the ones only the edge reads, and writes all or nothing.
func hubSetValues(e devstack.Engine, r request) (any, error) {
	if len(r.Values) == 0 || len(r.Values) > 200 {
		return nil, invalidRequest("send between 1 and 200 values")
	}
	if err := checkScope(e.Manifest, e.Env, false, r.Values); err != nil {
		return nil, invalidRequest(err.Error())
	}
	if err := e.UpdateValues(false, r.Values); err != nil {
		return nil, err
	}
	return struct {
		Stored int `json:"stored"`
	}{len(r.Values)}, nil
}

type doctorReply struct {
	Findings []devstack.Finding `json:"findings"`
	Bundle   bool               `json:"bundle,omitempty"` // it checked the project the edge sent, not the registered one
}

func hubDoctor(ctx context.Context, e devstack.Engine, r request, work string) any {
	findings := append(e.DiagnoseHub(ctx, r.Roots), gatewayFindings(ctx, e)...)
	if r.Item == "" && devstack.SourceState(work) == "stale" {
		findings = append([]devstack.Finding{{Side: "hub", Level: "warning", Subject: "registration", Message: "the hub folder this revision was registered from changed afterwards; the registered revision is the one that runs",
			Fix: "gitsi devstack register"}}, findings...)
	}
	return doctorReply{findings, r.Item != ""}
}
