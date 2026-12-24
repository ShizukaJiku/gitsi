package devstackcmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"github.com/ShizukaJiku/gitsi/internal/devstack"
	"github.com/ShizukaJiku/gitsi/internal/module"
)

// routesReply is the answer of devstack.routes: the live name resolution per consumer, and the edge listener of each destination.
type routesReply struct {
	Rows      []devstack.RouteRow       `json:"rows"`
	Listeners map[string]string         `json:"listeners,omitempty"`
	InStack   []devstack.DestinationRow `json:"in_stack,omitempty"`
}

// liveRoutes inspects the applied selection of e's project. e.Source must hold the applied manifest.
func liveRoutes(ctx context.Context, e devstack.Engine) (routesReply, error) {
	state, err := e.Status()
	if err != nil {
		return routesReply{}, err
	}
	if state.Applied == nil || state.Applied.Environment != e.Env {
		return routesReply{}, errors.New("nothing is applied for this environment: run devstack up first")
	}
	if state.Source != "" && state.Source != e.Source { // inspect what is running, not what the folder says now
		if e.Manifest, err = devstack.Read(ctx, e.Run, filepath.Join(state.Source, "devstack.yml")); err != nil {
			return routesReply{}, err
		}
		e.Source = state.Source
	}
	if err := e.LoadPrivate(); err != nil {
		return routesReply{}, err
	}
	reply := routesReply{Rows: e.LiveRoutes(ctx, *state.Applied), InStack: e.InStackDestinations(*state.Applied)}
	if hasRemote(state.Applied) {
		reply.Listeners, _ = observeGateway(ctx, e, state)
	}
	return reply, nil
}

func printRoutes(env *module.Env, r routesReply, jsonOutput bool) error {
	if jsonOutput {
		return env.PrintJSON(r)
	}
	for _, name := range slices.Sorted(maps.Keys(r.Listeners)) {
		fmt.Fprintf(env.Stdout, "%s: %s\n", name, r.Listeners[name])
	}
	for _, row := range r.Rows {
		fmt.Fprintln(env.Stdout, row.String())
	}
	for _, row := range r.InStack {
		fmt.Fprintln(env.Stdout, row.String())
	}
	if len(r.Rows) == 0 && len(r.Listeners) == 0 && len(r.InStack) == 0 {
		fmt.Fprintln(env.Stdout, "The applied selection has no remote or in-stack destinations.")
	}
	return nil
}
