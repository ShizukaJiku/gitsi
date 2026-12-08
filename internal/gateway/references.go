package gateway

import (
	"slices"
	"time"
)

// IdleGrace is how long the hub must have no listener for a devstack target before the edge may retire it. A deployment
// that is rolling back removes and restores listeners, which must not withdraw their targets.
var IdleGrace = time.Minute

// references lists the targets the hub's listeners use on one edge. The caller holds r.mu.
func (r *runtime) references(edge string) []string {
	var names []string
	for _, entry := range r.state.active().Listeners {
		if entry.Remote.Edge == edge {
			names = append(names, entry.Remote.Target)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// noteReferences records on the edge since when each devstack target has been unused. The caller holds r.mu.
func (r *runtime) noteReferences(names []string, now time.Time) {
	for name, entry := range r.state.active().Targets {
		switch {
		case !managedListener(name) || entry.Consumer != name || slices.Contains(names, name):
			delete(r.unused, name)
		case r.unused[name].IsZero():
			r.unused[name] = now
		}
	}
}

// idleTargets lists the devstack targets unused for the whole grace period while connected. The caller holds r.mu.
func (r *runtime) idleTargets(now time.Time) []string {
	names := []string{}
	for name, since := range r.unused {
		if now.Sub(since) >= IdleGrace {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
