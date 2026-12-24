package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/version"
)

func (r *runtime) execute(cmd Command) (json.RawMessage, error) {
	if cmd.Verb != "check" && cmd.Verb != "switch" && cmd.Verb != "devstack-probe" {
		r.mu.Lock()
		defer r.mu.Unlock()
	}
	value, err := r.perform(cmd)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(value)
	if len(data) > 480<<10 {
		return nil, errors.New("gateway result is too large; query one revision or connection")
	}
	return data, err
}

func (r *runtime) perform(cmd Command) (any, error) {
	if cmd.Verb == "check" {
		return r.check(cmd)
	}
	switch cmd.Verb {
	case "down":
		return map[string]string{"gateway": "stopping"}, nil
	case "status":
		if r.opts.Edge {
			return map[string]any{"role": "edge", "version": version.Version, "id": r.opts.ID, "pid": os.Getpid(), "connected": r.connected, "connection_status": r.edgeStatus, "revision": r.state.Current, "targets": r.state.active().Targets}, nil
		}
		return map[string]any{"role": "hub", "version": version.Version, "pid": os.Getpid(), "revision": r.state.Current, "listeners": r.listenerStatus(), "edges": r.edgeList()}, nil
	case "connection":
		if cmd.Action != "list" {
			return nil, errors.New("use connection list")
		}
		return r.history.list(), nil
	case "logs":
		return readHistory(r.opts.Directory, cmd.Name), nil
	case "config":
		return r.configCommand(cmd.Action)
	case "revision":
		return r.revisionCommand(cmd)
	case "devstack-listeners":
		return r.devstackListeners(cmd)
	case "devstack-probe":
		return r.devstackProbe(cmd)
	case "devstack-targets":
		return r.devstackTargets(cmd)
	}
	if r.opts.Edge {
		if cmd.Verb != "target" {
			return nil, errors.New("this command requires a hub")
		}
		return r.targetCommand(cmd)
	}
	switch cmd.Verb {
	case "listener":
		return r.listenerCommand(cmd)
	case "profile":
		return r.profileCommand(cmd)
	case "edge":
		return r.edgeCommand(cmd)
	case "switch":
		return r.switchProfile(cmd)
	default:
		return nil, errors.New("unknown gateway command")
	}
}

type listenerStatus struct {
	listener
	Ready bool `json:"edge_ready"`
	// Error is why nothing listens on its port.
	Error string `json:"error,omitempty"`
	// Target and Revision are what the listener uses of that edge.
	Target   string `json:"target,omitempty"`
	Revision uint64 `json:"revision,omitempty"`
	// Edge is the edge whose target the listener uses; Since, while it serves it, since when; LastServed, when it does not,
	// the last time it did (none if it never did since the hub's gateway started).
	Edge       string     `json:"edge,omitempty"`
	EdgeName   string     `json:"edge_name,omitempty"` // the machine that edge runs on (user@machine), once it connected
	Since      *time.Time `json:"since,omitempty"`
	LastServed *time.Time `json:"last_served,omitempty"`
}

func (r *runtime) listenerStatus() map[string]listenerStatus {
	status := make(map[string]listenerStatus)
	for name, entry := range r.state.active().Listeners {
		st := listenerStatus{listener: entry, Ready: r.ready(entry.Remote, entry.Consumer), Edge: entry.Remote.Edge, EdgeName: r.edgeNames[entry.Remote.Edge],
			Target: entry.Remote.Target, Revision: entry.Remote.Revision, Error: r.unbound[bindAddress(entry, r.networks)]}
		key := entry.Remote.Edge + "/" + entry.Remote.Target
		if t, ok := r.servedSince[key]; ok && st.Ready {
			st.Since = &t
		} else if t, ok := r.lastServed[key]; ok && !st.Ready {
			st.LastServed = &t
		}
		status[name] = st
	}
	return status
}

func (r *runtime) edgeList() map[string]bool {
	result := make(map[string]bool)
	for id := range r.state.Trusted {
		result[id] = r.edges[id] != nil
	}
	return result
}

func (r *runtime) stage(draft configuration) error {
	next := r.state
	next.Draft = &draft
	return r.commit(next, false)
}

func (r *runtime) validateDraft(draft configuration) error {
	if err := validate(draft, r.opts.Edge, r.networks); err != nil {
		return err
	}
	for name, entry := range draft.Listeners {
		if r.state.Trusted[entry.Remote.Edge] == "" {
			return fmt.Errorf("listener %q uses an untrusted edge", name)
		}
		previous := r.state.active().Listeners[name]
		if entry.Active == "edge" && (previous.Active != "edge" || previous.Remote != entry.Remote || previous.Consumer != entry.Consumer) && !r.ready(entry.Remote, entry.Consumer) {
			return fmt.Errorf("listener %q selects an edge target revision that is unavailable", name)
		}
	}
	return nil
}

func (r *runtime) configCommand(action string) (any, error) {
	draft := r.state.editable()
	switch action {
	case "diff":
		return map[string]any{"revision": r.state.Current, "pending": r.state.Draft != nil, "active": r.state.active(), "draft": draft}, nil
	case "validate":
		if err := r.validateDraft(draft); err != nil {
			return nil, err
		}
		return map[string]bool{"valid": true}, nil
	case "apply":
		if r.state.Draft == nil {
			return nil, errors.New("there is no pending configuration")
		}
		if err := r.validateDraft(draft); err != nil {
			return nil, err
		}
		return r.publish(draft, "config-applied")
	case "discard":
		next := r.state
		next.Draft = nil
		return map[string]bool{"discarded": true}, r.commit(next, false)
	}
	return nil, errors.New("use config validate, diff, apply or discard")
}

func (r *runtime) publish(draft configuration, event string) (any, error) {
	next := r.state.publish(draft)
	if err := r.commit(next, !r.opts.Edge); err != nil {
		return nil, err
	}
	r.history.record(logEntry{Event: event, Revision: next.Current, At: time.Now().UTC()})
	return map[string]uint64{"revision": next.Current}, nil
}

func (r *runtime) revisionCommand(cmd Command) (any, error) {
	if cmd.Action == "list" {
		return map[string]any{"active": r.state.Current, "history": slices.Sorted(maps.Keys(r.state.History))}, nil
	}
	cfg, ok := r.state.History[cmd.Revision]
	if !ok {
		return nil, errors.New("unknown configuration revision")
	}
	switch cmd.Action {
	case "show":
		return cfg, nil
	case "rollback":
		return map[string]uint64{"draft_from": cmd.Revision}, r.stage(copyConfig(cfg))
	}
	return nil, errors.New("use revision list, show or rollback")
}

func (r *runtime) listenerCommand(cmd Command) (any, error) {
	if cmd.Action == "list" {
		return r.listenerStatus(), nil
	}
	if !identifier.MatchString(cmd.Name) {
		return nil, errors.New("invalid listener name")
	}
	if cmd.Action == "show" {
		entry, ok := r.listenerStatus()[cmd.Name]
		if !ok {
			return nil, errors.New("unknown active listener")
		}
		return entry, nil
	}
	cfg := r.state.editable()
	entry, exists := cfg.Listeners[cmd.Name]
	switch cmd.Action {
	case "add":
		if exists {
			return nil, errors.New("listener already exists")
		}
		if cmd.Port == 0 || cmd.Consumer == "" {
			return nil, errors.New("listener add needs -port and -consumer")
		}
		entry.Active, entry.Network = "local", "loopback"
	case "set", "remove":
		if !exists {
			return nil, errors.New("unknown listener")
		}
	default:
		return nil, errors.New("use listener list, show, add, set or remove")
	}
	if cmd.Action == "remove" {
		delete(cfg.Listeners, cmd.Name)
	} else {
		if cmd.EdgeOnly {
			entry.Active, entry.Local = "edge", endpoint{}
		}
		if cmd.Port != 0 {
			entry.Port = cmd.Port
		}
		if cmd.Network != "" {
			entry.Network = cmd.Network
		}
		if cmd.Consumer != "" {
			entry.Consumer = cmd.Consumer
		}
		cfg.Listeners[cmd.Name] = entry
	}
	return map[string]string{"staged": cmd.Name}, r.stage(cfg)
}

func (r *runtime) profileCommand(cmd Command) (any, error) {
	if cmd.Action != "set" {
		return nil, errors.New("use profile set")
	}
	cfg := r.state.editable()
	entry, ok := cfg.Listeners[cmd.Name]
	if !ok {
		return nil, errors.New("unknown listener")
	}
	switch cmd.Profile {
	case "local":
		if !addressOK(cmd.Address) || cmd.Edge != "" || cmd.Target != "" || cmd.Revision != 0 {
			return nil, errors.New("local profile requires only -address host:port")
		}
		entry.Local = endpoint{Address: cmd.Address}
	case "edge":
		if cmd.Address != "" || !identifier.MatchString(cmd.Edge) || !identifier.MatchString(cmd.Target) || cmd.Revision == 0 {
			return nil, errors.New("edge profile requires -edge, -target and -revision")
		}
		entry.Remote = endpoint{Edge: cmd.Edge, Target: cmd.Target, Revision: cmd.Revision}
	default:
		return nil, errors.New("profile must be local or edge")
	}
	cfg.Listeners[cmd.Name] = entry
	return map[string]string{"staged": cmd.Name, "profile": cmd.Profile}, r.stage(cfg)
}

func (r *runtime) targetCommand(cmd Command) (any, error) {
	if cmd.Action == "list" {
		return map[string]any{"revision": r.state.Current, "targets": r.state.active().Targets, "offered": r.offers(), "idle": r.idleTargets(time.Now())}, nil
	}
	if !identifier.MatchString(cmd.Name) {
		return nil, errors.New("invalid target name")
	}
	if cmd.Action == "show" {
		entry, ok := r.state.active().Targets[cmd.Name]
		if !ok {
			return nil, errors.New("unknown active target")
		}
		revisions := r.offer(cmd.Name).Revisions
		if len(revisions) == 0 {
			return nil, errors.New("target revision is not available")
		}
		return map[string]any{"target": entry, "revision": revisions[len(revisions)-1]}, nil
	}
	cfg := r.state.editable()
	entry, exists := cfg.Targets[cmd.Name]
	switch cmd.Action {
	case "add":
		if exists {
			return nil, errors.New("target already exists")
		}
		if cmd.Address == "" || cmd.Consumer == "" {
			return nil, errors.New("target add needs -address and -consumer")
		}
	case "set", "remove":
		if !exists {
			return nil, errors.New("unknown target")
		}
	default:
		return nil, errors.New("use target list, show, add, set or remove")
	}
	if cmd.Action == "remove" {
		delete(cfg.Targets, cmd.Name)
	} else {
		if cmd.Address != "" {
			entry.Address = cmd.Address
		}
		if cmd.Consumer != "" {
			entry.Consumer = cmd.Consumer
		}
		cfg.Targets[cmd.Name] = entry
	}
	return map[string]string{"staged": cmd.Name}, r.stage(cfg)
}

func (r *runtime) edgeCommand(cmd Command) (any, error) {
	if cmd.Action == "list" {
		return r.edgeList(), nil
	}
	if !identifier.MatchString(cmd.Name) {
		return nil, errors.New("invalid edge ID")
	}
	if cmd.Action == "show" {
		if r.state.Trusted[cmd.Name] == "" {
			return nil, errors.New("unknown edge")
		}
		peer := r.edges[cmd.Name]
		status := map[string]any{"connected": peer != nil}
		if peer != nil {
			status["targets"] = peer.catalog
		}
		return status, nil
	}
	next := r.state
	next.Trusted = maps.Clone(next.Trusted)
	switch cmd.Action {
	case "trust":
		switch {
		case cmd.PublicKey != "" && cmd.Token == "":
			key, err := normalizeEdgeKey(cmd.PublicKey)
			if err != nil {
				return nil, err
			}
			next.Trusted[cmd.Name] = edgeKeyPrefix + key
		case cmd.PublicKey == "" && len(cmd.Token) >= 32 && len(cmd.Token) <= 512:
			next.Trusted[cmd.Name] = hash(cmd.Token)
		default:
			return nil, errors.New("edge trust requires one SSH public key or legacy token")
		}
	case "revoke":
		if next.Trusted[cmd.Name] == "" {
			return nil, errors.New("unknown edge")
		}
		delete(next.Trusted, cmd.Name)
	default:
		return nil, errors.New("use edge list, show, trust or revoke")
	}
	if err := r.commit(next, false); err != nil {
		return nil, err
	}
	if peer := r.edges[cmd.Name]; peer != nil {
		delete(r.edges, cmd.Name)
		peer.socket.Close()
	}
	r.history.record(logEntry{Event: "edge-" + cmd.Action, Destination: cmd.Name, At: time.Now().UTC()})
	return map[string]string{"edge": cmd.Name, "action": cmd.Action}, nil
}

func (r *runtime) switchProfile(cmd Command) (any, error) {
	if cmd.Profile != "edge" && cmd.Profile != "local" {
		return nil, errors.New("profile must be local or edge")
	}
	r.mu.Lock()
	if r.state.Draft != nil {
		r.mu.Unlock()
		return nil, errors.New("apply or discard the pending configuration before switching")
	}
	cfg := copyConfig(r.state.active())
	revision := r.state.Current
	entry, ok := cfg.Listeners[cmd.Name]
	r.mu.Unlock()
	if !ok {
		return nil, errors.New("unknown listener")
	}
	if cmd.Profile == "local" && entry.Local.Address == "" {
		return nil, errors.New("this listener has only an edge destination")
	}
	if cmd.Profile == "edge" {
		if _, err := r.probe(entry.Remote, entry.Consumer, nil); err != nil {
			return nil, err
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.state.Current != revision || r.state.Draft != nil {
		return nil, errors.New("gateway configuration changed while switching")
	}
	if cmd.Profile == "edge" && !r.ready(entry.Remote, entry.Consumer) {
		return nil, errors.New("edge stopped offering this target")
	}
	entry.Active = cmd.Profile
	cfg.Listeners[cmd.Name] = entry
	return r.publish(cfg, "profile-switched")
}

func (r *runtime) check(cmd Command) (any, error) {
	if r.opts.Edge && !r.allowed() {
		return nil, errors.New("gateway policy is disabled on this edge")
	}
	r.mu.Lock()
	var dest endpoint
	var consumer string
	if r.opts.Edge {
		dest.Address = r.state.active().Targets[cmd.Name].Address
	} else {
		entry := r.state.active().Listeners[cmd.Name]
		if cmd.Profile == "" {
			cmd.Profile = entry.Active
		}
		switch cmd.Profile {
		case "local":
			dest = entry.Local
		case "edge":
			dest = entry.Remote
		default:
			r.mu.Unlock()
			return nil, errors.New("choose an active listener and local or edge")
		}
		consumer = entry.Consumer
	}
	r.mu.Unlock()
	if dest.Address == "" && dest.Edge == "" {
		return nil, errors.New("unknown gateway destination")
	}
	return r.probe(dest, consumer, nil)
}
