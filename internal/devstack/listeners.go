package devstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/ShizukaJiku/gitsi/internal/gateway"
)

type listenerChange struct {
	PreviousGateway bool
	Before          map[string]*gateway.DevstackListener
	After           map[string]*gateway.DevstackListener
}

func remoteComponents(p *Plan) map[string]Planned {
	result := map[string]Planned{}
	if p != nil {
		for _, item := range p.Components {
			if item.Kind == "remote" {
				result[gateway.DevstackListenerName(p.Project, item.Name)] = item
			}
		}
	}
	return result
}

func (e Engine) gatewayContainer() string {
	if e.Manifest.Routing != nil {
		return e.Manifest.Routing.Gateway
	}
	return ""
}

// gatewayGone says that a gateway that does not answer runs no more, or cannot be told to be this hub's, so it has no listener to
// retire: a container has to be stopped before the hub's own gateway can take its port, and the hub's own before a container can.
// failure is what asking it gave.
func (e Engine) gatewayGone(ctx context.Context, failure error) bool {
	name := e.gatewayContainer()
	if name == "" {
		return gateway.Absent(failure)
	}
	out, err := e.Run(ctx, e.Source, nil, nil, append(e.docker(), "ps", "--filter", "name=^"+name+"$", "--format", "{{.Names}}")...)
	return err == nil && len(bytes.TrimSpace(out)) == 0
}

// reportGatewayGone says why nothing is changed in the gateway, and then. An older gateway runs, and whose it is cannot be told: when it is
// this hub's, what it has open stays open, also after a restart: it keeps its destinations in its state.
func (e Engine) reportGatewayGone(failure error, then string) {
	if errors.Is(failure, gateway.ErrOldGateway) {
		e.report("Warning: a gateway of an earlier gitsi runs there. If it is this hub's, its destinations stay open while it runs: to close them now, end it (gitsi gateway status says what it is; gateway down cannot stop it). Otherwise update its gitsi and start it again: " + then)
		return
	}
	e.report("The gateway is not running: " + then)
}

func (e Engine) prepareListeners(ctx context.Context, old Engine, prior, next *Plan, stop bool) ([]listenerChange, error) {
	previous, desired := remoteComponents(prior), remoteComponents(next)
	names := maps.Clone(previous)
	maps.Copy(names, desired)
	if len(names) == 0 {
		return nil, nil
	}
	if e.Gateway == nil {
		return nil, errors.New("remote selections require a project gateway")
	}
	snapshot := func(engine Engine, scope map[string]Planned) (map[string]*gateway.DevstackListener, error) {
		keys := make(map[string]*gateway.DevstackListener, len(scope))
		for name := range scope {
			keys[name] = nil
		}
		var before map[string]*gateway.DevstackListener
		raw, err := e.Gateway(ctx, engine, gateway.Command{Verb: "devstack-listeners", Action: "snapshot", Before: keys})
		if err == nil {
			err = json.Unmarshal(raw, &before)
		}
		if err == nil && len(before) != len(keys) {
			err = errors.New("gateway snapshot did not include the selected listener scope")
		}
		return before, componentFailure("gateway", err)
	}
	var changes []listenerChange
	if len(previous) != 0 && old.gatewayContainer() != e.gatewayContainer() {
		before, err := snapshot(old, previous)
		if err != nil && !old.gatewayGone(ctx, err) {
			return nil, err
		}
		if err == nil {
			after := make(map[string]*gateway.DevstackListener, len(before))
			for name := range before {
				after[name] = nil
			}
			changes = append(changes, listenerChange{PreviousGateway: true, Before: before, After: after})
		}
		names = desired
	}
	if len(names) == 0 {
		return changes, nil
	}
	before, err := snapshot(e, names)
	if err != nil && stop && e.gatewayGone(ctx, err) { // it serves nobody, and must not keep the stack from stopping
		e.reportGatewayGone(err, "the next up removes from it the destinations that are no longer used")
		return changes, nil
	}
	if err != nil {
		return nil, err
	}
	after := make(map[string]*gateway.DevstackListener, len(before))
	for name := range before {
		after[name] = nil
	}
	for name, item := range desired {
		if stop {
			after[name] = before[name]
			continue
		}
		binding := e.Candidates[name]
		if binding != nil && binding.Port != item.Port {
			return nil, componentFailure(item.Name, fmt.Errorf("the edge prepared port %d and the hub expects %d: both need the same gitsi version (gitsi update) and the same manifest", binding.Port, item.Port))
		}
		if binding == nil || binding.Network != item.Network || binding.Revision == 0 {
			return nil, componentFailure(item.Name, errors.New("edge candidate was not prepared for the selected listener"))
		}
		after[name] = binding
	}
	return append(changes, listenerChange{Before: before, After: after}), nil
}

// retireOrphans retires what a stop left in a gateway that was not running, except what runs or p uses: that stays noted until a
// selection is recorded, because a rollback puts it back. It is not worth failing an up for it.
func (e Engine) retireOrphans(ctx context.Context, s *State, p *Plan) {
	used, before := remoteComponents(p), map[string]*gateway.DevstackListener{}
	maps.Copy(used, remoteComponents(s.Applied))
	var kept []string
	for _, name := range s.Orphans {
		if _, ok := used[name]; ok {
			kept = append(kept, name)
		} else {
			before[name] = nil
		}
	}
	if len(before) > 0 {
		raw, err := e.Gateway(ctx, e, gateway.Command{Verb: "devstack-listeners", Action: "snapshot", Before: before})
		if err == nil {
			err = json.Unmarshal(raw, &before)
		}
		if err == nil {
			after := map[string]*gateway.DevstackListener{}
			for name := range before {
				after[name] = nil
			}
			_, err = e.Gateway(ctx, e, gateway.Command{Verb: "devstack-listeners", Action: "apply", Before: before, After: after})
		}
		if err != nil {
			e.report("Warning: destinations stopped while the gateway was not running are still in it: " + firstLine(err))
			return
		}
	}
	s.Orphans = kept
}

func (e Engine) changeListeners(ctx context.Context, old Engine, changes []listenerChange, action string) error {
	var result error
	for _, change := range changes {
		engine := e
		if change.PreviousGateway {
			engine = old
		}
		before, after := map[string]*gateway.DevstackListener{}, map[string]*gateway.DevstackListener{}
		for name, binding := range change.After {
			switch action {
			case "restore":
				before[name], after[name] = binding, change.Before[name]
			case "activate":
				if binding != nil {
					before[name], after[name] = change.Before[name], binding
				}
			case "retire":
				if binding == nil && change.Before[name] != nil {
					before[name], after[name] = change.Before[name], nil
				}
			}
		}
		if len(before) == 0 {
			continue
		}
		cmd := gateway.Command{Verb: "devstack-listeners", Action: "apply", Before: before, After: after}
		if action == "restore" {
			cmd.Action = action
		}
		if _, err := e.Gateway(ctx, engine, cmd); err != nil {
			if action == "restore" && engine.gatewayGone(ctx, err) { // the up that starts it sets its destinations again
				e.reportGatewayGone(err, "its destinations are set again by the next up")
				continue
			}
			result = errors.Join(result, componentFailure("gateway", fmt.Errorf("%s listeners: %w", action, err)))
		}
	}
	return result
}

func (e Engine) verifyListeners(ctx context.Context, plan Plan) error {
	env := e.Manifest.Environments[e.Env]
	for _, item := range plan.Components {
		if item.Kind != "remote" {
			continue
		}
		name := gateway.DevstackListenerName(plan.Project, item.Name)
		binding := e.Candidates[name]
		if _, err := e.Gateway(ctx, e, gateway.Command{
			Verb: "devstack-probe", Name: name, Edge: binding.Edge, Revision: binding.Revision, Check: e.probeCheck(env.Targets[item.Name]),
		}); err != nil {
			return componentFailure(item.Name, fmt.Errorf("gateway check after cutover: %w", err))
		}
	}
	return nil
}
