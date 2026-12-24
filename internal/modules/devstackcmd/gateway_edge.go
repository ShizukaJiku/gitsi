package devstackcmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/gateway"
	"github.com/ShizukaJiku/gitsi/internal/hubclient"
	"github.com/ShizukaJiku/gitsi/internal/install"
	"github.com/ShizukaJiku/gitsi/internal/mailview"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

func edgeSelectionLock(project string) (func(), error) {
	opts, err := gateway.LocalOptions()
	if err != nil {
		return nil, err
	}
	return devstack.LockProject(filepath.Join(opts.Directory, "devstack", project, "selection"))
}

// waitEdgeSelectionLock waits for another command of this machine on the project, such as a connect that is still opening the
// destinations, which takes about a minute over a VPN.
func waitEdgeSelectionLock(ctx context.Context, w io.Writer, project string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	start := time.Now()
	for said := false; ; {
		release, err := edgeSelectionLock(project)
		if err == nil {
			return release, nil
		}
		if !errors.Is(err, devstack.ErrBusy) {
			return nil, err
		}
		if !said && time.Since(start) > time.Second { // the window that keeps the destinations open holds it for an instant
			who, _, _ := strings.Cut(err.Error(), "; ")
			fmt.Fprintf(w, "Waiting up to 90 s: %s\n", who)
			said = true
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(150 * time.Millisecond):
		}
	}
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

// edgeGatewayOptions is where this edge's gateway for the project runs, which any terminal of the machine works out, and its key.
func edgeGatewayOptions(env *module.Env, project string) (gateway.Options, []byte, error) {
	id, key, err := edgeGatewayID(env, project)
	if err != nil {
		return gateway.Options{}, nil, err
	}
	opts, err := gateway.LocalOptions()
	if err != nil {
		return opts, nil, err
	}
	opts.Edge, opts.ID, opts.IdentityFile, opts.Who = true, id, env.Config.Hub.KeyFile, mailview.Me()
	opts.Directory = filepath.Join(opts.Directory, "devstack", project)
	prefix, _ := hex.DecodeString(id[3:7]) // the id's first two bytes, as the port was always derived
	port := 20000 + (int(prefix[0])*256+int(prefix[1]))%20000
	opts.Control, opts.OwnPort = "127.0.0.1:"+strconv.Itoa(port), true
	return opts, key, nil
}

func stopGatewayCommand(r request) string {
	return connectCommand(r) + " -stop"
}

// stopEdgeGateway closes what an up or a connect of this machine keeps open for the project; that command then ends.
func stopEdgeGateway(ctx context.Context, env *module.Env, project string) error {
	opts, _, err := edgeGatewayOptions(env, project)
	if err != nil {
		return err
	}
	_, err = gateway.Call(ctx, opts, gateway.Command{Verb: "down"})
	if errors.Is(err, gateway.ErrNotRunning) {
		fmt.Fprintf(env.Stdout, "No terminal of this machine keeps the destinations of %s open.\n", project)
		return nil
	}
	if err != nil {
		return gateway.Blocked(opts, err)
	}
	fmt.Fprintf(env.Stdout, "The remote destinations of %s are closed; the stack keeps running on the hub.\n", project)
	return nil
}

// printEdgeGateway says that a process of this machine keeps the project's destinations open, and how to end it.
func printEdgeGateway(ctx context.Context, env *module.Env, r request) {
	opts, _, err := edgeGatewayOptions(env, r.Project)
	if err != nil {
		return
	}
	raw, err := gateway.Call(ctx, opts, gateway.Command{Verb: "status"})
	var status struct{ PID int }
	if err != nil || json.Unmarshal(raw, &status) != nil {
		return
	}
	fmt.Fprintf(env.Stdout, "Edge gateway: open on this machine (PID %d); `%s` closes it and leaves the stack running\n", status.PID, stopGatewayCommand(r))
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

// edgeProviders are the destinations of the plan that this edge answers itself, by the address each one declares.
func edgeProviders(env *module.Env, e devstack.Engine, p devstack.Plan) (map[string]http.Handler, error) {
	served, names := map[string]http.Handler{}, map[string]string{}
	for _, entry := range p.Components {
		t := e.Manifest.Environments[e.Env].Targets[entry.Name]
		if entry.Kind != "remote" || t.Provider == "" {
			continue
		}
		handler, err := providerHandler(env, t.Provider)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name, err)
		}
		address := e.EdgeValue(t.AddressVar)
		if other := names[address]; other != "" && other != t.Provider {
			return nil, fmt.Errorf("%s: providers %q and %q share the address %s: give each its own port", entry.Name, other, t.Provider, address)
		}
		served[address], names[address] = handler, t.Provider
	}
	return served, nil
}

// connectGateway offers the selected destinations to the hub through this edge. Whether each one answers was checked just before
// (checkEdge).
func connectGateway(ctx, setup context.Context, env *module.Env, e devstack.Engine, p devstack.Plan, r request) (session edgeGateway, err error) {
	var targets []destination
	providers, err := edgeProviders(env, e, p)
	if err != nil {
		return session, err
	}
	for _, entry := range p.Components {
		if entry.Kind != "remote" {
			continue
		}
		t := e.Manifest.Environments[e.Env].Targets[entry.Name]
		targets = append(targets, destination{entry.Name, gateway.DevstackListenerName(e.Manifest.Project, entry.Name), t, e.EdgeValue(t.AddressVar)})
	}
	opts, key, err := edgeGatewayOptions(env, e.Manifest.Project)
	if err != nil {
		return session, err
	}
	id := opts.ID
	hub := func(ctx context.Context, cmd gateway.Command) (json.RawMessage, error) {
		req := r
		req.Verb, req.Command = "gateway", cmd
		var result json.RawMessage
		err := remote(ctx, env, req, &result)
		return result, err
	}
	status, err := hub(setup, gateway.Command{Verb: "up"})
	if err != nil {
		return session, err
	}
	if old := oldGateway(e.Manifest.Routing, status); old != "" {
		fmt.Fprintln(env.Stderr, "Warning: "+old)
	}
	if _, err := hub(setup, gateway.Command{Verb: "edge", Action: "show", Name: id}); err != nil {
		if _, err := hub(setup, gateway.Command{Verb: "edge", Action: "trust", Name: id, PublicKey: string(key)}); err != nil {
			return session, err
		}
	}
	opts.Providers = providers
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
		if err != nil {
			return fmt.Errorf("ask the project's gateway for this edge: %w", err)
		}
		if err := json.Unmarshal(raw, &status); err != nil {
			return fmt.Errorf("the project's gateway answered something else about this edge: %w", err)
		}
		if !status.Connected {
			return notConnected(ctx, edge, id)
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

// notConnected says why the project's gateway does not see this edge, from what the edge's own side knows.
func notConnected(ctx context.Context, edge control, id string) error {
	var own struct {
		Connected bool
		Status    string `json:"connection_status"`
	}
	raw, err := edge(ctx, gateway.Command{Verb: "status"})
	if err == nil {
		err = json.Unmarshal(raw, &own)
	}
	switch {
	case err != nil || !own.Connected && own.Status == "":
		return fmt.Errorf("this edge (%s) has not connected to the project's gateway", id)
	case own.Connected:
		return fmt.Errorf("this edge (%s) is connected to another gateway of the hub, not to the project's: the edges reach the one at GITSI_GATEWAY_CONTROL of the hub's user (127.0.0.1:9182 without it), which must be the address the project's gateway publishes", id)
	}
	return fmt.Errorf("this edge (%s) has not connected to the project's gateway: %s", id, own.Status)
}

func waitGateway(ctx context.Context, done <-chan error, check func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	var why error
	for {
		err := check(ctx)
		if err == nil {
			return nil
		}
		if why == nil || ctx.Err() == nil { // a check cut by the deadline says only that: the one before says why
			why = err
		}
		select {
		case <-ctx.Done():
			return why
		case stop := <-done:
			return errors.Join(why, stop)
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
		if !available(status) && !strings.HasPrefix(status, portTaken) {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	if len(changed) > 0 {
		fmt.Fprintf(env.Stderr, "Open, but what runs does not use them yet because they changed: %s. Apply them from another terminal: gitsi devstack up --env %s\n", strings.Join(changed, ", "), r.Environment)
	}
	if message := blocked(state.Destinations); message != "" {
		fmt.Fprintln(env.Stderr, "Warning: "+message)
	}
	if state.Applied != nil {
		fmt.Fprintf(env.Stdout, "For what runs on the hub, %s (%s): %s\n", r.Project, r.Environment, strings.Join(state.Applied.Requested, ", "))
	}
	names := strings.Join(slices.Sorted(maps.Keys(state.Destinations)), ", ")
	if edge.watch == nil {
		fmt.Fprintf(env.Stdout, "The destinations are already open in another terminal: %s.\n", names)
		return nil
	}
	fmt.Fprintf(env.Stdout, "%d destinations open: %s. Ctrl+C closes them.\n", len(edge.candidates), names)
	return supervise(ctx, env, r, edge)
}

// connectCommand is what opens the destinations again, on their own.
func connectCommand(r request) string {
	return "gitsi devstack connect --project " + r.Project + " --env " + r.Environment
}

// replaced says when gitsi's executable changed on disk (a variable for tests).
var replaced = install.Replaced

// supervise does not change version by itself after an update: opening the destinations again takes up to a minute, and what runs
// on the hub would lose them meanwhile. It says so once, and the person picks the moment.
func supervise(ctx context.Context, env *module.Env, r request, edge edgeGateway) error {
	closed := func(why string) {
		if !env.Quiet {
			fmt.Fprintf(env.Stderr, "%s The stack keeps running without its remote destinations; to open them again: %s\n", why, connectCommand(r))
		}
	}
	updated := replaced(ctx)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			closed("The destinations are closed.")
			return nil
		case err := <-edge.watch:
			if ctx.Err() != nil { // Ctrl+C ends both at once
				err = nil
			}
			if err == nil {
				closed("The edge gateway was stopped.")
			}
			return err
		case <-updated:
			updated = nil
			fmt.Fprintf(env.Stderr, "gitsi was updated: the destinations stay open with the previous version. To change it, close this window and run: %s\n", connectCommand(r))
		case <-ticker.C:
			if done := reconcileCatalog(ctx, r.Project, edge.call); done {
				if !env.Quiet {
					fmt.Fprintln(env.Stderr, "Nothing on the hub uses the destinations any more: they are closed.")
				}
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
