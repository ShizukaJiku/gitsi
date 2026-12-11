package devstack

import (
	"os"
	"strings"
)

// Scope says which machine's private values store a variable belongs to.
type Scope string

const (
	ScopeEdge Scope = "edge" // read by the edge: target addresses and the built-in checks
	ScopeHub  Scope = "hub"  // read by the hub: Compose interpolation and route TLS names
	ScopeBoth Scope = "both" // read on both sides, for example a TLS name used by a check and by a route
)

// KeyScope derives, from the manifest alone, where each variable of the environment belongs. A variable it does not list is
// unscoped (for example one that only a Compose file interpolates): either side may store it.
func (m Manifest) KeyScope(env string) map[string]Scope {
	edge, hub := map[string]bool{}, map[string]bool{}
	for _, t := range m.Environments[env].Targets {
		edge[t.AddressVar] = true
		if c := t.Check; c != nil {
			for _, key := range []string{c.TLSNameVar, c.PathVar, c.TransportVar} {
				edge[key] = true
			}
		}
		if t.Seed != nil {
			for _, key := range t.Seed.keys() {
				edge[key] = true
			}
		}
	}
	if m.Routing != nil {
		for _, route := range m.Routing.Routes {
			hub[route.TLSNameVar] = true
		}
	}
	for _, c := range m.Components {
		for _, key := range c.Required {
			hub[key] = true
		}
	}
	for _, keys := range m.Environments[env].Required {
		for _, key := range keys {
			hub[key] = true
		}
	}
	out := map[string]Scope{}
	for key := range edge {
		out[key] = ScopeEdge
	}
	for key := range hub {
		if out[key] == ScopeEdge {
			out[key] = ScopeBoth
		} else {
			out[key] = ScopeHub
		}
	}
	delete(out, "")
	return out
}

// KeyHelp returns, for the environment, a short description of what to put in each value the user must set: the text a
// dependency documents for a {KEY}, and an automatic line for each address variable. Keys without a description are absent.
func (m Manifest) KeyHelp(env string) map[string]string {
	help := map[string]string{}
	for _, t := range m.Environments[env].Targets {
		for key, text := range t.Help {
			help[key] = text
		}
	}
	return help
}

// HubKeys reports which variables the hub needs for the plan are configured. It never returns a value. Load the private values first.
func (e Engine) HubKeys(p Plan) map[string]bool {
	scope := e.Manifest.KeyScope(e.Env)
	keys := map[string]bool{}
	for _, item := range p.Components {
		for _, source := range item.Values {
			if key, ok := strings.CutPrefix(source, "required:"); ok && scope[key] != ScopeEdge {
				keys[key] = strings.TrimSpace(e.Private[key]) != "" || strings.TrimSpace(os.Getenv(key)) != ""
			}
		}
	}
	return keys
}

// EdgeKeys reports which variables the edge needs for the plan are configured. Load the edge values first.
func (e Engine) EdgeKeys(p Plan) map[string]bool {
	keys := map[string]bool{}
	for _, item := range p.Components {
		if target, ok := e.Manifest.Environments[e.Env].Targets[item.Name]; ok {
			for _, key := range e.TargetKeys(target) {
				keys[key] = strings.TrimSpace(e.EdgeValue(key)) != ""
			}
		}
	}
	return keys
}
