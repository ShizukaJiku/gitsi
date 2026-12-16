package devstackcmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

type control func(context.Context, gateway.Command) (json.RawMessage, error)

type targetStatus struct {
	Target struct {
		Address  string
		Consumer string
	}
	Revision uint64
}

type edgeGateway struct {
	watch      <-chan error
	call       control
	candidates map[string]*gateway.DevstackListener
}

func edgeSelectionLock(project string) (func(), error) {
	opts, err := gateway.LocalOptions()
	if err != nil {
		return nil, err
	}
	return devstack.LockProject(filepath.Join(opts.Directory, "devstack", project, "selection"))
}

func waitEdgeSelectionLock(ctx context.Context, project string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		release, err := edgeSelectionLock(project)
		if err == nil {
			return release, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(150 * time.Millisecond):
		}
	}
}

type destination struct {
	component string
	name      string
	spec      devstack.Target
	address   string
}

func hasRemote(p *devstack.Plan) bool {
	return p != nil && slices.ContainsFunc(p.Components, func(item devstack.Planned) bool { return item.Kind == "remote" })
}

// servedBy starts the state of a destination an edge serves now; any other state means the stack cannot reach it.
const servedBy = "served by "

// available reports whether a destination state from observeGateway is one an edge serves now.
func available(status string) bool { return strings.HasPrefix(status, servedBy) }

// gatewayListener is what the hub's gateway says of a destination's listener: whether an edge serves it, which, and since or
// until when.
type gatewayListener struct {
	Ready      bool       `json:"edge_ready"`
	Edge       string     `json:"edge"`
	EdgeName   string     `json:"edge_name"`
	Since      *time.Time `json:"since"`
	LastServed *time.Time `json:"last_served"`
}

// state is the line status, doctor and routes show for the destination: the same for all three, from the same answer.
func (l gatewayListener) state(now time.Time) string {
	edge := l.who()
	switch {
	case l.Ready && l.Since != nil:
		return servedBy + edge + " since " + when(*l.Since, now)
	case l.Ready:
		return servedBy + edge
	case l.LastServed != nil:
		return "no edge serves it; " + edge + " served it until " + when(*l.LastServed, now)
	}
	return "no edge serves it (expected from " + edge + ")"
}

// who names the edge for a person: the machine it declared, else its id.
func (l gatewayListener) who() string {
	switch {
	case l.EdgeName != "":
		return l.EdgeName
	case l.Edge != "":
		return l.Edge
	}
	return "an edge"
}

// when is a time of the hub's gateway as the user reads it: the hour today, the date otherwise.
func when(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("2006-01-02 15:04")
}

func observeGateway(ctx context.Context, e devstack.Engine, s devstack.State) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	e.Source = s.Source
	manifest, err := devstack.Read(ctx, e.Run, filepath.Join(e.Source, "devstack.yml"))
	var listeners map[string]gatewayListener
	if err == nil {
		e.Manifest = manifest
		var raw json.RawMessage
		raw, err = hubGateway(ctx, e, gateway.Command{Verb: "listener", Action: "list"})
		if err == nil {
			err = json.Unmarshal(raw, &listeners)
		}
	}
	result := map[string]string{}
	now := time.Now()
	for _, item := range s.Applied.Components {
		if item.Kind != "remote" {
			continue
		}
		if err != nil {
			result[item.Name] = "hub gateway unavailable"
			continue
		}
		result[item.Name] = listeners[gateway.DevstackListenerName(s.Applied.Project, item.Name)].state(now)
	}
	return result
}

// disconnected is the warning for the remote destinations of the applied selection that no edge is answering right now: what
// the stack calls through them fails until an edge holds the gateway again. Empty when they all answer.
func disconnected(environment string, destinations map[string]string) string {
	var down []string
	for name, status := range destinations {
		if !available(status) {
			down = append(down, name)
		}
	}
	if len(down) == 0 {
		return ""
	}
	slices.Sort(down)
	return "the edge gateway is not connected: " + strings.Join(down, ", ") + " cannot be reached from the stack; run `gitsi devstack connect --env " +
		environment + "` on the edge and leave that window open"
}

// gatewayFindings is disconnected for doctor, when the applied selection of this environment has remote destinations.
func gatewayFindings(ctx context.Context, e devstack.Engine) []devstack.Finding {
	s, err := e.Status()
	if err != nil || !hasRemote(s.Applied) || s.Applied.Environment != e.Env {
		return nil
	}
	if message := disconnected(e.Env, observeGateway(ctx, e, s)); message != "" {
		return []devstack.Finding{{Side: "edge", Level: "warning", Subject: "gateway", Message: message}}
	}
	return nil
}

// edgeGatewayID is the id this edge has in the hub's gateway for a project, derived from its paired SSH key, and that key.
func edgeGatewayID(env *module.Env, project string) (string, []byte, error) {
	identity := env.Config.Hub.KeyFile
	if identity == "" {
		return "", nil, errors.New("devstack requires the paired SSH identity file")
	}
	key, err := os.ReadFile(identity + ".pub")
	if err != nil {
		return "", nil, errors.New("the paired SSH public key file is unavailable")
	}
	fields := strings.Fields(string(key))
	if len(fields) < 2 {
		return "", nil, errors.New("invalid paired SSH public key")
	}
	hash := sha256.Sum256([]byte(project + "/" + fields[1]))
	return fmt.Sprintf("ds-%x", hash[:8]), key, nil
}

// servedElsewhere turns the values this edge lacks for a destination that another edge serves, or served, into one line naming
// that edge: its addresses live on that machine (the one that reaches them), and typing them here would not make them reachable
// (#58). me is this edge's gateway id; listeners, what the hub's gateway reports.
func servedElsewhere(findings []devstack.Finding, p devstack.Plan, project, me string, listeners map[string]gatewayListener, now time.Time) []devstack.Finding {
	remotes := map[string]bool{}
	for _, c := range p.Components {
		if c.Kind == "remote" {
			remotes[c.Name] = true
		}
	}
	out := make([]devstack.Finding, 0, len(findings))
	noted := map[string]bool{}
	for _, f := range findings {
		l, ok := listeners[gateway.DevstackListenerName(project, f.Subject)]
		if f.Side != "edge" || f.Level != "blocking" || f.Key == "" || !remotes[f.Subject] || !ok || l.Edge == "" || l.Edge == me {
			out = append(out, f)
			continue
		}
		if !noted[f.Subject] {
			noted[f.Subject] = true
			out = append(out, devstack.Finding{Side: "edge", Level: "blocking", Subject: f.Subject,
				Message: l.state(now) + ": its values are on " + l.who() + ", the edge that reaches it; run gitsi devstack up there instead of setting them here"})
		}
	}
	return out
}

// otherEdges is servedElsewhere with what this edge and the hub's gateway say; when either cannot answer the findings stay.
func otherEdges(ctx context.Context, env *module.Env, p devstack.Plan, req request, project string, findings []devstack.Finding) []devstack.Finding {
	if !slices.ContainsFunc(findings, func(f devstack.Finding) bool { return f.Side == "edge" && f.Level == "blocking" && f.Key != "" }) {
		return findings
	}
	me, _, err := edgeGatewayID(env, project)
	if err != nil {
		return findings
	}
	req.Verb, req.Command = "gateway", gateway.Command{Verb: "listener", Action: "list"}
	var listeners map[string]gatewayListener
	if err := remote(ctx, env, req, &listeners); err != nil {
		return findings
	}
	return servedElsewhere(findings, p, project, me, listeners, time.Now())
}

// connectGateway offers the selected destinations to the hub through this edge. Whether each one answers was checked just before
// (checkEdge).
func connectGateway(ctx, setup context.Context, env *module.Env, e devstack.Engine, p devstack.Plan, r request) (session edgeGateway, err error) {
	var targets []destination
	var serve string
	var serveHandler http.Handler
	for _, entry := range p.Components {
		if entry.Kind != "remote" {
			continue
		}
		t := e.Manifest.Environments[e.Env].Targets[entry.Name]
		if t.Provider != "" {
			handler, err := providerHandler(env, t.Provider)
			if err != nil {
				return session, fmt.Errorf("%s: %w", entry.Name, err)
			}
			serve, serveHandler = e.EdgeValue(t.AddressVar), handler
		}
		targets = append(targets, destination{entry.Name, gateway.DevstackListenerName(e.Manifest.Project, entry.Name), t, e.EdgeValue(t.AddressVar)})
	}
	id, key, err := edgeGatewayID(env, e.Manifest.Project)
	if err != nil {
		return session, err
	}
	identity := env.Config.Hub.KeyFile
	hub := func(ctx context.Context, cmd gateway.Command) (json.RawMessage, error) {
		req := r
		req.Verb, req.Command = "gateway", cmd
		var result json.RawMessage
		err := remote(ctx, env, req, &result)
		return result, err
	}
	if _, err := hub(setup, gateway.Command{Verb: "up"}); err != nil {
		return session, err
	}
	if _, err := hub(setup, gateway.Command{Verb: "edge", Action: "show", Name: id}); err != nil {
		if _, err := hub(setup, gateway.Command{Verb: "edge", Action: "trust", Name: id, PublicKey: string(key)}); err != nil {
			return session, err
		}
	}
	opts, err := gateway.LocalOptions()
	if err != nil {
		return session, err
	}
	opts.Edge, opts.ID, opts.IdentityFile, opts.Who = true, id, identity, mailview.Me()
	opts.Directory = filepath.Join(opts.Directory, "devstack", e.Manifest.Project)
	prefix, _ := hex.DecodeString(id[3:7]) // the id's first two bytes, as the port was always derived
	port := 20000 + (int(prefix[0])*256+int(prefix[1]))%20000
	opts.Control = "127.0.0.1:" + strconv.Itoa(port)
	if serve != "" {
		opts.ProviderListen, opts.ProviderHandler = serve, serveHandler
	}
	opts.Allowed = func() bool {
		current, err := config.Load()
		return err == nil && current.Role == config.RoleEdge && current.Policy.AllowGateway
	}
	edge := func(ctx context.Context, cmd gateway.Command) (json.RawMessage, error) {
		return gateway.Call(ctx, opts, cmd)
	}
	var watch chan error
	if _, err := edge(setup, gateway.Command{Verb: "status"}); err != nil {
		watch = make(chan error, 1)
		session.watch = watch
		go func() {
			defer close(watch)
			watch <- gateway.Run(ctx, opts, func(ctx context.Context) (*hubclient.Conn, error) {
				return hubclient.Dial(ctx, env.Transport, gateway.Capability)
			})
		}()
		if err := waitGateway(setup, watch, func(ctx context.Context) error {
			_, err := edge(ctx, gateway.Command{Verb: "status"})
			return err
		}); err != nil {
			return session, fmt.Errorf("start supervised edge gateway: %w", err)
		}
	}
	session.call = edge
	session.candidates, err = prepareGatewayTargets(setup, edge, hub, watch, id, targets)
	return session, err
}

func prepareGatewayTargets(setup context.Context, edge, hub control, watch <-chan error, id string, targets []destination) (map[string]*gateway.DevstackListener, error) {
	addresses := make(map[string]string, len(targets))
	for _, t := range targets {
		addresses[t.name] = t.address
	}
	if _, err := edge(setup, gateway.Command{Verb: "devstack-targets", Targets: addresses}); err != nil {
		return nil, err
	}
	candidates := make(map[string]*gateway.DevstackListener, len(targets))
	for _, t := range targets {
		raw, err := edge(setup, gateway.Command{Verb: "target", Action: "show", Name: t.name})
		if err != nil {
			return candidates, err
		}
		var status targetStatus
		if err := json.Unmarshal(raw, &status); err != nil || status.Revision == 0 ||
			status.Target.Consumer != t.name || status.Target.Address != t.address {
			return candidates, fmt.Errorf("%s: candidate changed while preparing it", t.component)
		}
		candidates[t.name] = &gateway.DevstackListener{Port: t.spec.Port, Network: t.spec.Network, Edge: id, Revision: status.Revision}
	}
	if err := waitGateway(setup, watch, func(ctx context.Context) error {
		raw, err := hub(ctx, gateway.Command{Verb: "edge", Action: "show", Name: id})
		var status struct {
			Connected bool
			Targets   map[string]struct{ Revisions []uint64 }
		}
		if err != nil || json.Unmarshal(raw, &status) != nil || !status.Connected {
			return errors.New("paired SSH gateway identity has not connected")
		}
		for _, t := range targets {
			if !slices.Contains(status.Targets[t.name].Revisions, candidates[t.name].Revision) {
				return fmt.Errorf("%s: private target revision is not offered", t.component)
			}
		}
		return nil
	}); err != nil {
		return candidates, err
	}
	for _, t := range targets {
		binding := candidates[t.name]
		if _, err := hub(setup, gateway.Command{Verb: "devstack-probe", Name: t.name, Edge: binding.Edge, Revision: binding.Revision}); err != nil {
			return candidates, fmt.Errorf("%s: private %s gateway check failed: %w", t.component, t.spec.Protocol, err)
		}
	}
	return candidates, nil
}

func waitGateway(ctx context.Context, done <-chan error, check func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	for {
		err := check(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return err
		case stop := <-done:
			return errors.Join(err, stop)
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// connected keeps the destinations of the applied selection open until Ctrl+C or until nothing uses them. An up that finds
// them open uses them and ends when it is done.
func connected(ctx context.Context, env *module.Env, r request, edge edgeGateway) error {
	var state devstack.State
	r.Verb, r.Observe = "status", true
	if err := remote(ctx, env, r, &state); err != nil {
		return err
	}
	var changed []string
	for name, status := range state.Destinations {
		if !available(status) {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	if len(changed) > 0 {
		fmt.Fprintf(env.Stderr, "Open, but what runs does not use them yet because they changed: %s. Apply them from another terminal: gitsi devstack up --env %s\n", strings.Join(changed, ", "), r.Environment)
	}
	if edge.watch == nil {
		fmt.Fprintln(env.Stdout, "The destinations are already open in another terminal.")
		return nil
	}
	fmt.Fprintf(env.Stdout, "%d destinations open for %s (%s). Ctrl+C closes them.\n", len(edge.candidates), r.Project, r.Environment)
	return supervise(ctx, env, r.Project, edge)
}

func supervise(ctx context.Context, env *module.Env, project string, edge edgeGateway) error {
	if !env.Quiet {
		fmt.Fprintln(env.Stderr, "The edge gateway runs in this session while remote destinations are selected.")
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-edge.watch:
			return err
		case <-ticker.C:
			if done := reconcileCatalog(ctx, project, edge.call); done {
				return nil
			}
		}
	}
}

// reconcileCatalog retires the edge targets the hub stopped using, which the gateway learns over its own session, and
// reports whether none is left.
func reconcileCatalog(ctx context.Context, project string, edge control) bool {
	release, err := edgeSelectionLock(project)
	if err != nil {
		return false
	}
	defer release()
	probe, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := edge(probe, gateway.Command{Verb: "target", Action: "list"})
	if err != nil {
		return false
	}
	var result struct {
		Offered map[string]struct {
			Consumer  string
			Revisions []uint64
		}
		Idle []string
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return false
	}
	managed := func(name string) bool {
		offer := result.Offered[name]
		return offer.Consumer == name && strings.HasPrefix(name, "ds-") && len(offer.Revisions) > 0
	}
	retired := map[string]uint64{}
	for _, name := range result.Idle {
		if managed(name) {
			revisions := result.Offered[name].Revisions
			retired[name] = revisions[len(revisions)-1]
		}
	}
	if len(retired) > 0 {
		if _, err := edge(probe, gateway.Command{Verb: "devstack-targets", Retired: retired}); err != nil {
			return false
		}
	}
	for name := range result.Offered {
		if _, gone := retired[name]; !gone && managed(name) {
			return false
		}
	}
	return true
}

type gatewayResult struct {
	Data    json.RawMessage
	Failure string
}

func gatewayControl(ctx context.Context, env *module.Env, args []string) error {
	raw, err := io.ReadAll(io.LimitReader(env.Stdin, 128<<10))
	var cmd gateway.Command
	if err != nil || len(args) != 0 || json.Unmarshal(raw, &cmd) != nil ||
		(cmd.Verb != "devstack-listeners" && cmd.Verb != "devstack-probe") {
		return errors.New("invalid devstack gateway command")
	}
	opts, err := gateway.LocalOptions()
	var result gatewayResult
	if err == nil {
		result.Data, err = gateway.Call(ctx, opts, cmd)
	}
	if err != nil {
		result.Failure = err.Error()
	}
	return env.PrintJSON(result)
}

func hubGateway(ctx context.Context, e devstack.Engine, cmd gateway.Command) (json.RawMessage, error) {
	routing := e.Manifest.Routing
	opts, err := gateway.LocalOptions()
	if err != nil {
		return nil, err
	}
	call := func(ctx context.Context, cmd gateway.Command) (json.RawMessage, error) {
		if routing != nil && routing.Gateway != "" {
			return containerGateway(ctx, e, routing.Gateway, cmd)
		}
		return gateway.Call(ctx, opts, cmd)
	}
	if cmd.Verb != "up" {
		return call(ctx, cmd)
	}
	status := gateway.Command{Verb: "status"}
	if raw, err := call(ctx, status); err == nil {
		return raw, nil
	}
	if routing != nil && routing.Gateway != "" {
		if err := e.EnsureGateway(ctx); err != nil {
			return nil, fmt.Errorf("start project gateway: %w", err)
		}
	} else if err := startHub(ctx); err != nil {
		return nil, err
	}
	err = waitGateway(ctx, nil, func(ctx context.Context) error { _, err := call(ctx, status); return err })
	if err != nil {
		return nil, err
	}
	return call(ctx, status)
}

func startHub(ctx context.Context) error {
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		script := "Start-Process -WindowStyle Hidden -FilePath '" + strings.ReplaceAll(binary, "'", "''") + "' -ArgumentList 'gateway','up'"
		_, err := devstack.Exec(ctx, filepath.Dir(binary), nil, nil, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
		return err
	}
	process := exec.Command(binary, "gateway", "up")
	if err := process.Start(); err != nil {
		return err
	}
	return process.Process.Release()
}

func containerGateway(ctx context.Context, e devstack.Engine, container string, cmd gateway.Command) (json.RawMessage, error) {
	base := []string{"docker", "--context", e.DockerContext, "exec", "-i", container}
	if cmd.Verb == "devstack-listeners" || cmd.Verb == "devstack-probe" {
		command, err := json.Marshal(cmd)
		if err != nil {
			return nil, err
		}
		out, err := e.Run(ctx, e.Source, nil, bytes.NewReader(command), append(base, "gitsi", "__devstack_gateway")...)
		if err != nil {
			return nil, err
		}
		var result gatewayResult
		if err := json.Unmarshal(out, &result); err != nil {
			return nil, err
		}
		if result.Failure != "" {
			return nil, errors.New(result.Failure)
		}
		return result.Data, nil
	}
	if cmd.Verb == "edge" && cmd.Action == "trust" {
		const script = "set -eu; f=$(mktemp); trap 'rm -f \"$f\"' EXIT; cat >\"$f\"; gitsi --json gateway edge trust \"$1\" --public-key-file \"$f\""
		return e.Run(ctx, e.Source, nil, strings.NewReader(cmd.PublicKey), append(base, "sh", "-c", script, "trust", cmd.Name)...)
	}
	args := append(base, "gitsi", "--json", "gateway", cmd.Verb)
	for _, part := range []string{cmd.Action, cmd.Name, cmd.Profile} {
		if part != "" && !(cmd.Verb == "check" && part == cmd.Profile) {
			args = append(args, part)
		}
	}
	for _, option := range [][2]string{{"network", cmd.Network}, {"consumer", cmd.Consumer}, {"edge", cmd.Edge}, {"target", cmd.Target}} {
		if option[1] != "" {
			args = append(args, "--"+option[0], option[1])
		}
	}
	if cmd.Port != 0 {
		args = append(args, "--port", strconv.Itoa(cmd.Port))
	}
	if cmd.Revision != 0 {
		args = append(args, "--revision", strconv.FormatUint(cmd.Revision, 10))
	}
	if cmd.EdgeOnly {
		args = append(args, "--edge-only")
	}
	if cmd.Verb == "check" && cmd.Profile != "" {
		args = append(args, "--profile", cmd.Profile)
	}
	return e.Run(ctx, e.Source, nil, nil, args...)
}

// providerHandler answers for a target the edge serves itself: azd-token is built in, any other name must be a command the
// edge owner defined here. The hub never supplies the command, only the name.
func providerHandler(env *module.Env, name string) (http.Handler, error) {
	if name == "azd-token" {
		return gateway.TokenHandler(gateway.AzdToken), nil
	}
	argv, ok := env.Config.Providers[name]
	if !ok || len(argv) == 0 {
		return nil, fmt.Errorf("this edge has no provider %q: add it with `gitsi provider add %s -- <command> [args...]`", name, name)
	}
	if _, err := exec.LookPath(argv[0]); err != nil {
		return nil, fmt.Errorf("the command of provider %q is not available on this edge: %w", name, err)
	}
	return gateway.CommandHandler(argv), nil
}
