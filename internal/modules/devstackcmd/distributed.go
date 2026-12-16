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
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/fault"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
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
	TLSNames    map[string]string                    `json:"tls_names,omitempty"` // devstack.doctor: what the edge verified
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

func (m mod) distributed(ctx context.Context, env *module.Env, verb, path, revision string, e devstack.Engine, roots []string, jsonOutput bool, fix fixMode, update updateMode, force, keep, all bool) error {
	bound, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	req := request{Verb: "status", Project: e.Manifest.Project, Environment: e.Env, Roots: roots, Observe: verb == "status", Revision: revision}
	var state devstack.State
	if verb == "stop" {
		release, err := waitEdgeSelectionLock(bound, req.Project)
		if err != nil {
			return err
		}
		defer release()
		req.Verb = "stop"
		_ = policy.Audit(env.Config.Policy, "devstack.stop", e.Manifest.Project)
		if err := remote(bound, env, req, &state); err != nil {
			return err
		}
		if err := printState(env, state, jsonOutput); err != nil {
			return err
		}
		printStillRunning(env, state, req.Project, e.Env, jsonOutput)
		return nil
	}
	if verb == "routes" {
		req.Verb = "routes"
		var reply routesReply
		if err := remote(bound, env, req, &reply); err != nil {
			return err
		}
		return printRoutes(env, reply, jsonOutput)
	}
	if verb == "doctor" {
		p, err := e.Resolve(bound, roots)
		if err != nil {
			return err
		}
		req.Roots = roots
		findings, err := checkEdge(bound, env, &e, p, req, revision, fix)
		if err != nil {
			return err
		}
		return doctor(env, e, findings, req.Project, jsonOutput)
	}
	if verb == "plan" {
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
		if err := remote(bound, env, status, &state); err == nil {
			if selected, err := e.Resolve(bound, state.Roots(e.Env, roots)); err == nil {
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
		return printPlanResult(env, p, jsonOutput, all)
	}
	if verb == "status" {
		if err := remote(bound, env, req, &state); err != nil {
			return err
		}
		return printState(env, state, jsonOutput)
	}
	release, err := waitEdgeSelectionLock(bound, req.Project)
	if err != nil {
		return err
	}
	defer func() {
		if release != nil {
			release()
		}
	}()
	req.Verb = "recover"
	if verb == "connect" {
		req.Verb = "status" // it changes nothing on the hub
	}
	if err := remote(bound, env, req, &state); err != nil {
		return err
	}
	if verb == "connect" {
		if state.Applied == nil || state.Applied.Environment != e.Env {
			return fmt.Errorf("nothing runs with --env %s: start it with gitsi devstack up", e.Env)
		}
		if !hasRemote(state.Applied) {
			return errors.New("nothing that runs uses a destination of this edge")
		}
	}
	roots = state.Roots(e.Env, roots)
	p, err := e.Resolve(bound, roots)
	if err != nil {
		return err
	}
	req.Roots = p.Requested
	findings, err := checkEdge(bound, env, &e, p, req, revision, fix)
	if err != nil {
		return err
	}
	if devstack.Blocks(findings) {
		printDoctor(env.Stderr, req.Project, e.Env, doctorReport(findings, req.Project, e.Env), e.Manifest.KeyHelp(e.Env))
		return &module.ExitError{Code: 1}
	}
	if err := e.ValidateTargets(p); err != nil {
		return err
	}
	if revision == "" {
		req.Item, err = sendBundle(bound, env, path, e.Manifest, false)
		if err != nil {
			return err
		}
	}
	if verb != "connect" {
		req.Verb = "check"
		if err := remote(bound, env, req, nil); err != nil {
			return err
		}
	}
	// What keeps its commit skips the mirror/origin sync below, the slow part over the VPN.
	pins := map[string]string{}
	if state.KeepsCommits { // an older hub only deploys the tip of each branch
		if pins, err = pinnedVersions(p, state, update); err != nil {
			return err
		}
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
		if err := policy.Check(env.Config.Policy, policy.Gateway); err != nil {
			return err
		}
		updateGateway, finish := env.Progress().Track("Checking DEV destinations and preparing the edge gateway")
		gatewayStarted := time.Now()
		edge, err = connectGateway(watchCtx, bound, env, e, p, req)
		gatewayState := "ready"
		if err != nil {
			gatewayState = "failed"
		}
		updateGateway(fmt.Sprintf("DEV destination and edge gateway checks %s in %s", gatewayState, time.Since(gatewayStarted).Round(time.Millisecond)))
		finish()
		if err != nil {
			return err
		}
	}
	if verb == "connect" {
		release()
		release = nil
		return connected(ctx, env, req, edge)
	}
	req.Candidates = edge.candidates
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
	err = remote(bound, env, req, &state)
	stopProxy() // it lasts as long as the builds, not as long as the supervised gateway
	if err != nil {
		return unansweredUp(ctx, env, req, err, jsonOutput)
	}
	if err := printState(env, state, jsonOutput); err != nil {
		return err
	}
	release()
	release = nil
	if edge.watch != nil {
		return supervise(ctx, env, req.Project, edge)
	}
	return nil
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
			return nil, fmt.Errorf("registered project %s: %w", r.Project, err)
		}
		info.Source = devstack.SourceState(work)
		return info, nil
	}
	e := devstack.Engine{Work: work, Env: r.Environment, Run: devstack.ExecOn("hub"), DockerContext: "default", Versions: r.Versions, Candidates: r.Candidates, Gateway: hubGateway, Proxy: r.Proxy, Verbose: r.Verbose, CheckedTLSNames: r.TLSNames,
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
		state, err := e.Status()
		if err != nil {
			return nil, err
		}
		if r.Observe && hasRemote(state.Applied) {
			state.Destinations = observeGateway(ctx, e, state)
		}
		state.KeepsCommits = true
		return state, nil
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return nil, err
	}
	e.Bridge = filepath.FromSlash(lay.Repos)
	if r.Verb == "stop" || r.Verb == "recover" || r.Verb == "routes" {
		state, err := e.Status()
		if err != nil {
			return nil, err
		}
		e.Source = state.Source
		if e.Source == "" {
			e.Source = state.PendingSource
		}
		if e.Source == "" {
			if r.Verb == "routes" {
				return nil, errors.New("nothing is applied for this project: run devstack up first")
			}
			state.KeepsCommits = true
			return state, nil
		}
	} else if r.Verb == "config" || r.Verb == "doctor" || r.Verb == "setvalues" {
		_, e.Source, err = devstack.RegisteredProject(work, "")
		if err != nil {
			return nil, fmt.Errorf("registered project %s: %w", r.Project, err)
		}
	} else if r.Revision != "" {
		if r.Item != "" {
			return nil, invalidRequest("choose a registered project revision or an uploaded bundle")
		}
		_, e.Source, err = devstack.RegisteredProject(work, r.Revision)
		if err != nil {
			return nil, err
		}
	} else {
		if !mailboxID.MatchString(r.Item) {
			return nil, invalidRequest("invalid project bundle ID")
		}
		store := &mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)}
		if r.Verb == "plan" {
			var release func()
			e.Source, release, err = devstack.PlanBundle(store, r.Item)
			if err != nil {
				return nil, err
			}
			defer release()
			e.Transient = true
		} else {
			e.Source, err = devstack.InstallBundle(work, store, r.Item)
			if err != nil {
				return nil, err
			}
		}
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
		state, err := e.Status()
		if err != nil {
			return nil, err
		}
		p, err := e.Preview(ctx, r.Roots, state)
		p.Report(err)
		planChanges(ctx, e, &p, state)
		return p, nil
	case "config":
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
	case "setvalues":
		// Values sent by an edge are the hub's own: it refuses the ones only the edge reads, and writes all or nothing.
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
	case "routes":
		return liveRoutes(ctx, e)
	case "doctor":
		findings := append(e.DiagnoseHub(ctx, r.Roots), gatewayFindings(ctx, e)...)
		if devstack.SourceState(work) == "stale" {
			findings = append([]devstack.Finding{{Side: "hub", Level: "warning", Subject: "registration", Message: "the hub folder this revision was registered from changed afterwards; the registered revision is the one that runs",
				Fix: "gitsi devstack register"}}, findings...)
		}
		return struct {
			Findings []devstack.Finding `json:"findings"`
		}{findings}, nil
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
		return e.Stop(ctx, r.Roots)
	}
	return nil, errors.New("unknown hub devstack operation")
}
