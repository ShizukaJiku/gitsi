package devstackcmd

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/mailbox"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/safe"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

type request struct {
	Verb        string
	Project     string
	Environment string
	Item        string
	Revision    string
	Roots       []string
	Versions    map[string]string
	Command     gateway.Command
	Candidates  map[string]*gateway.DevstackListener
	Observe     bool
	Progress    bool   `json:",omitempty"`
	Proxy       string `json:",omitempty"`
}

var projectName = regexp.MustCompile("^[a-z0-9][a-z0-9_-]{0,62}$")
var mailboxID = regexp.MustCompile("^[a-f0-9]{16}$")

const hubProgressPrefix = "gitsi-devstack-progress "

// hubDiagnostics forwards progress lines while preserving the other stderr text for errors.
type hubDiagnostics struct {
	report func(string)
	line   []byte
	errors bytes.Buffer
}

func (d *hubDiagnostics) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		d.line = append(d.line, line...)
		if complete {
			d.flush()
		}
		p = rest
	}
	return n, nil
}

func (d *hubDiagnostics) flush() {
	line := strings.TrimSuffix(string(d.line), "\r")
	d.line = d.line[:0]
	if message, ok := strings.CutPrefix(line, hubProgressPrefix); ok {
		d.report(message)
	} else if line != "" {
		d.errors.WriteString(line + "\n")
	}
}

func remote(ctx context.Context, env *module.Env, r request, result any) error {
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return err
	}
	if err := safe.Path("Gitsi executable", lay.Binary); err != nil {
		return err
	}
	label := ""
	switch r.Verb {
	case "plan":
		label = "Preparing the devstack plan on the hub"
	case "check":
		label = "Checking deployment prerequisites on the hub"
	case "up":
		label = "Starting the devstack on the hub"
	case "stop":
		label = "Stopping the devstack selection on the hub"
	case "recover":
		label = "Checking the previous devstack deployment on the hub"
	}
	var report func(string)
	if label != "" && !env.Quiet {
		var stop func()
		report, stop = env.Progress().Track(label)
		defer stop()
	}
	executor, streams := env.Transport.(transport.Executor)
	r.Progress = report != nil && streams
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	// The path is validated and the request alphabet cannot introduce PowerShell syntax.
	command := "& '" + lay.Binary + "' __devstack_hub -request '" + base64.RawURLEncoding.EncodeToString(raw) + "'"
	var reply transport.Result
	if r.Progress {
		var stdout bytes.Buffer
		stderr := hubDiagnostics{report: report}
		reply.ExitCode, err = executor.Exec(ctx, command, &stdout, &stderr)
		stderr.flush()
		reply.Stdout, reply.Stderr = stdout.String(), stderr.errors.String()
		if err != nil {
			return fmt.Errorf("could not run ssh: %w", err)
		}
	} else {
		reply, err = env.RunOnHub(ctx, command)
	}
	if err != nil {
		return err
	}
	if reply.ExitCode != 0 {
		detail := strings.TrimSpace(reply.Stderr)
		if detail == "" {
			detail = fmt.Sprintf("exit code %d", reply.ExitCode)
		}
		return fmt.Errorf("hub %s: %s", r.Verb, detail)
	}
	if result != nil {
		reflect.ValueOf(result).Elem().SetZero() // a reply omits empty fields: keep none of an earlier one
		if err := json.Unmarshal([]byte(reply.Stdout), result); err != nil {
			return fmt.Errorf("hub %s returned invalid JSON: %w", r.Verb, err)
		}
	}
	return nil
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

func (m mod) distributed(ctx context.Context, env *module.Env, verb, path, revision string, e devstack.Engine, roots []string, jsonOutput bool) error {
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
		return printState(env, state, jsonOutput)
	}
	if verb == "plan" {
		if revision == "" {
			item, err := sendBundle(bound, env, path, e.Manifest, true)
			if err != nil {
				return err
			}
			req.Item = item
		}
		req.Verb = "plan"
		var p devstack.Plan
		if err := remote(bound, env, req, &p); err != nil {
			return err
		}
		p.Report(e.ValidateTargets(p))
		p.Report(e.ResolveVersions(bound, &p))
		return printPlanResult(env, p, jsonOutput)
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
	if err := remote(bound, env, req, &state); err != nil {
		return err
	}
	if state.Applied != nil && state.Applied.Environment == e.Env {
		roots = slices.Concat(roots, state.Applied.Requested)
		slices.Sort(roots)
		roots = slices.Compact(roots)
	}
	p, err := e.Resolve(bound, roots)
	if err != nil {
		return err
	}
	if err := e.ValidateTargets(p); err != nil {
		return err
	}
	req.Roots = p.Requested
	if revision == "" {
		req.Item, err = sendBundle(bound, env, path, e.Manifest, false)
		if err != nil {
			return err
		}
	}
	req.Verb = "check"
	if err := remote(bound, env, req, nil); err != nil {
		return err
	}
	if err := e.ResolveVersions(bound, &p); err != nil {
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
		if err := policy.Check(env.Config.Policy, policy.Gateway); err != nil {
			return err
		}
		finish := env.Progress().Phase("Checking DEV destinations and preparing the edge gateway")
		edge, err = connectGateway(watchCtx, bound, env, e, p, req)
		finish()
		if err != nil {
			return err
		}
	}
	req.Candidates = edge.candidates
	var repos []config.MirrorRepo
	for name := range p.Revisions {
		repo := e.Manifest.Repositories[name]
		repos = append(repos, config.MirrorRepo{Name: name, URL: repo.Origin, Branches: []string{repo.Branch}})
	}
	slices.SortFunc(repos, func(a, b config.MirrorRepo) int { return strings.Compare(a.Name, b.Name) })
	if len(repos) > 0 {
		mirrorEnv := *env
		mirrorEnv.Stdout = env.Stderr
		req.Versions, err = m.sync(bound, &mirrorEnv, repos)
		if err != nil {
			return err
		}
	}
	req.Verb = "up"
	var stopProxy func()
	req.Proxy, stopProxy, err = buildProxy(bound, env)
	if err != nil {
		return err
	}
	_ = policy.Audit(env.Config.Policy, "devstack.up", e.Manifest.Project+" "+e.Env)
	err = remote(bound, env, req, &state)
	stopProxy() // it lasts as long as the builds, not as long as the supervised gateway
	if err != nil {
		return err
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

func hubCommand(ctx context.Context, env *module.Env, args []string) error {
	fs := module.NewFlagSet("__devstack_hub", env.Stderr)
	encoded := fs.String("request", "", "encoded devstack request")
	pos, err := module.ParseInterleaved(fs, args)
	if err != nil {
		return err
	}
	raw, err := base64.RawURLEncoding.DecodeString(*encoded)
	var r request
	if err != nil || len(pos) > 0 || len(raw) > 128<<10 || json.Unmarshal(raw, &r) != nil ||
		!projectName.MatchString(r.Project) || safe.FileName(r.Project) != nil || r.Verb != "registered" && !projectName.MatchString(r.Environment) ||
		r.Proxy != "" && !proxyURL.MatchString(r.Proxy) {
		return errors.New("invalid devstack request")
	}
	if err := useSessionDockerConfig(env); err != nil {
		return fmt.Errorf("prepare Docker's configuration for the SSH session: %w", err)
	}
	work, err := workspace(env, r.Project, true)
	if err != nil {
		return err
	}
	if r.Verb == "registered" {
		info, _, err := devstack.RegisteredProject(work, "")
		if err != nil {
			return fmt.Errorf("registered project %s: %w", r.Project, err)
		}
		return env.PrintJSON(info)
	}
	e := devstack.Engine{Work: work, Env: r.Environment, Run: devstack.Exec, DockerContext: "default", Versions: r.Versions, Candidates: r.Candidates, Gateway: hubGateway, Proxy: r.Proxy}
	if r.Progress {
		e.Progress = func(message string) {
			fmt.Fprintln(env.Stderr, hubProgressPrefix+message)
		}
	}
	if r.Verb == "status" {
		state, err := e.Status()
		if err != nil {
			return err
		}
		if r.Observe && hasRemote(state.Applied) {
			state.Destinations = observeGateway(ctx, e, state)
		}
		return env.PrintJSON(state)
	}
	lay, err := env.HubLayout(ctx)
	if err != nil {
		return err
	}
	e.Bridge = filepath.FromSlash(lay.Repos)
	if r.Verb == "stop" || r.Verb == "recover" {
		state, err := e.Status()
		if err != nil {
			return err
		}
		e.Source = state.Source
		if e.Source == "" {
			e.Source = state.PendingSource
		}
		if e.Source == "" {
			return env.PrintJSON(state)
		}
	} else if r.Revision != "" {
		if r.Item != "" {
			return errors.New("choose a registered project revision or an uploaded bundle")
		}
		_, e.Source, err = devstack.RegisteredProject(work, r.Revision)
		if err != nil {
			return err
		}
	} else {
		if !mailboxID.MatchString(r.Item) {
			return errors.New("invalid project bundle ID")
		}
		store := &mailbox.Store{Root: filepath.FromSlash(lay.Mailbox)}
		if r.Verb == "plan" {
			var release func()
			e.Source, release, err = devstack.PlanBundle(store, r.Item)
			if err != nil {
				return err
			}
			defer release()
		} else {
			e.Source, err = devstack.InstallBundle(work, store, r.Item)
			if err != nil {
				return err
			}
		}
	}
	e.Manifest, err = devstack.Read(ctx, e.Run, filepath.Join(e.Source, "devstack.yml"))
	if err != nil {
		return err
	}
	if e.Manifest.Project != r.Project || e.Manifest.Mode != "hub" {
		return errors.New("received manifest does not match the requested hub project")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Hour)
	defer cancel()
	var state devstack.State
	switch r.Verb {
	case "plan":
		state, err := e.Status()
		if err != nil {
			return err
		}
		p, err := e.Preview(ctx, r.Roots, state)
		p.Report(err)
		return env.PrintJSON(p)
	case "recover":
		if err := e.Recover(ctx); err != nil {
			return err
		}
		state, err = e.Status()
	case "check":
		return e.Check(ctx, r.Roots)
	case "gateway":
		value, err := hubGateway(ctx, e, r.Command)
		if err != nil {
			return err
		}
		return env.PrintJSON(value)
	case "up":
		state, err = e.Apply(ctx, r.Roots, false)
	case "stop":
		state, err = e.Stop(ctx, r.Roots)
	default:
		return errors.New("unknown hub devstack operation")
	}
	if err != nil {
		return err
	}
	return env.PrintJSON(state)
}
