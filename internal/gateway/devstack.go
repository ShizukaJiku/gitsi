package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"
)

// DevstackListener is an edge-only binding owned by a devstack project.
type DevstackListener struct {
	Port     int    `json:"port"`
	Network  string `json:"network"`
	Edge     string `json:"edge"`
	Revision uint64 `json:"revision"`
}

func DevstackListenerName(project, component string) string {
	hash := sha256.Sum256([]byte(project + "/" + component))
	return fmt.Sprintf("ds-%x", hash[:8])
}

func (d *DevstackListener) listener(name string) listener {
	if d == nil {
		return listener{}
	}
	return listener{
		Port: d.Port, Network: d.Network, Consumer: name, Active: "edge",
		Remote: endpoint{Edge: d.Edge, Target: name, Revision: d.Revision},
	}
}

func managedListener(name string) bool {
	if len(name) != 19 || name[:3] != "ds-" {
		return false
	}
	var hash [8]byte
	_, err := hex.Decode(hash[:], []byte(name[3:]))
	return err == nil
}

func devstackOwned(name string, entry listener) bool {
	return managedListener(name) && entry.Consumer == name && entry.Remote.Target == name &&
		entry.Active == "edge" && entry.Local == (endpoint{})
}

// devstackListeners updates a project-sized subset in one gateway commit. The
// comparison is scoped to those names so other projects can publish concurrently.
func (r *runtime) devstackListeners(cmd Command) (any, error) {
	if r.opts.Edge {
		return nil, errors.New("devstack listener control requires a hub")
	}
	active := r.state.active()
	if len(cmd.Before) > maxEntries || len(cmd.Before) == 0 {
		return nil, errors.New("devstack listener control requires a hub and listener names")
	}
	if cmd.Action == "snapshot" {
		result := make(map[string]*DevstackListener, len(cmd.Before))
		for name := range cmd.Before {
			entry := active.Listeners[name]
			if !managedListener(name) || entry != (listener{}) && !devstackOwned(name, entry) {
				return nil, fmt.Errorf("listener %q is owned outside devstack", name)
			}
			result[name] = nil
			if entry.Port != 0 {
				result[name] = &DevstackListener{entry.Port, entry.Network, entry.Remote.Edge, entry.Remote.Revision}
			}
		}
		return result, nil
	}
	if (cmd.Action != "apply" && cmd.Action != "restore") || len(cmd.Before) != len(cmd.After) {
		return nil, errors.New("invalid devstack listener update")
	}
	next := copyConfig(active)
	var draft *configuration
	if r.state.Draft != nil {
		copy := copyConfig(*r.state.Draft)
		draft = &copy
	}
	changed := false
	for name, before := range cmd.Before {
		after, ok := cmd.After[name]
		if !ok || !managedListener(name) {
			return nil, errors.New("invalid devstack listener scope")
		}
		current, desired := active.Listeners[name], after.listener(name)
		if cmd.Action == "apply" && after != nil && !r.ready(desired.Remote, name) {
			return nil, fmt.Errorf("listener %q selects an unavailable edge target revision", name)
		}
		if current == desired {
			continue
		}
		if current != before.listener(name) {
			return nil, fmt.Errorf("listener %q changed during devstack operation", name)
		}
		if draft != nil {
			if draft.Listeners[name] == current {
				setListener(draft.Listeners, name, desired)
			} else if cmd.Action != "restore" {
				return nil, fmt.Errorf("listener %q has pending gateway changes", name)
			}
		}
		setListener(next.Listeners, name, desired)
		changed = true
	}
	if !changed {
		return map[string]uint64{"revision": r.state.Current}, nil
	}
	if err := validate(next, false, r.networks); err != nil {
		return nil, err
	}
	published := r.state.publish(next)
	published.Draft = draft
	if err := r.commit(published, true); err != nil {
		return nil, err
	}
	r.history.record(logEntry{Event: "devstack-listeners-" + cmd.Action, Revision: published.Current, At: time.Now().UTC()})
	return map[string]uint64{"revision": published.Current}, nil
}

func setListener(listeners map[string]listener, name string, value listener) {
	if value == (listener{}) {
		delete(listeners, name)
	} else {
		listeners[name] = value
	}
}

func (r *runtime) devstackProbe(cmd Command) (any, error) {
	if r.opts.Edge || !managedListener(cmd.Name) || !identifier.MatchString(cmd.Edge) || cmd.Revision == 0 {
		return nil, errors.New("invalid devstack probe")
	}
	r.mu.Lock()
	r.rebind()
	entry := r.state.active().Listeners[cmd.Name]
	taken := r.unbound[bindAddress(entry, r.networks)]
	r.mu.Unlock()
	if taken != "" && entry.Remote.Edge == cmd.Edge && entry.Remote.Revision == cmd.Revision {
		return nil, fmt.Errorf("another program has port %d of the hub: %s", entry.Port, taken)
	}
	return r.probe(endpoint{Edge: cmd.Edge, Target: cmd.Name, Revision: cmd.Revision}, cmd.Name, cmd.Check)
}

func (r *runtime) devstackTargets(cmd Command) (any, error) {
	if !r.opts.Edge {
		return nil, errors.New("devstack target retirement requires an edge")
	}
	active := r.state.active()
	next := copyConfig(active)
	changed := false
	for name, address := range cmd.Targets {
		delete(r.unused, name) // being prepared: the grace period starts again
		if !managedListener(name) || !addressOK(address) || active.Targets[name].Consumer != "" && active.Targets[name].Consumer != name {
			return nil, errors.New("invalid devstack target")
		}
		entry := target{Address: address, Consumer: name}
		next.Targets[name] = entry
		changed = changed || entry != active.Targets[name]
	}
	for name, revision := range cmd.Retired {
		if !managedListener(name) {
			return nil, errors.New("invalid devstack target scope")
		}
		if active.Targets[name].Consumer != name {
			continue
		}
		revisions := r.offer(name).Revisions
		if len(revisions) > 0 && revisions[len(revisions)-1] == revision {
			delete(next.Targets, name)
			changed = true
		}
	}
	if !changed {
		return map[string]uint64{"revision": r.state.Current}, nil
	}
	if r.state.Draft != nil {
		return nil, errors.New("the edge gateway has pending configuration")
	}
	if err := validate(next, true, r.networks); err != nil {
		return nil, err
	}
	return r.publish(next, "devstack-targets-updated")
}
