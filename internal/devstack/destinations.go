package devstack

import (
	"fmt"
)

// Destination declares a remote dependency once: its virtual component, its gateway route and its per-environment target.
type Destination struct {
	Requires   []string          `json:"requires"`
	Labels     []string          `json:"labels"`
	ServedBy   string            `json:"served_by,omitempty"`
	Local      string            `json:"local"`
	Listen     int               `json:"listen"`
	TLSNameVar string            `json:"tls_name_var"`
	Envs       map[string]Target `json:"envs"`
}

// expandDestinations turns every destination into the component, route and targets it stands for, then drops the block so the
// rest of Gitsi sees only the expanded manifest. Declaring the same name by hand as well is an error.
func (m *Manifest) expandDestinations() error {
	for name, d := range m.Destinations {
		if !namePattern.MatchString(name) {
			return fmt.Errorf("invalid destination %q", name)
		}
		if _, ok := m.Components[name]; ok {
			return fmt.Errorf("destination %s is declared twice: also in components", name)
		}
		if m.Components == nil {
			m.Components = map[string]Component{}
		}
		m.Components[name] = Component{Kind: "virtual", Requires: d.Requires, Labels: d.Labels, ServedBy: d.ServedBy}
		if d.Listen != 0 || d.Local != "" || d.TLSNameVar != "" {
			if m.Routing == nil {
				return fmt.Errorf("destination %s has a route but the manifest has no routing", name)
			}
			if _, ok := m.Routing.Routes[name]; ok {
				return fmt.Errorf("destination %s is declared twice: also in routing.routes", name)
			}
			if m.Routing.Routes == nil {
				m.Routing.Routes = map[string]Route{}
			}
			m.Routing.Routes[name] = Route{Local: d.Local, Listen: d.Listen, TLSNameVar: d.TLSNameVar}
		}
		for envName, target := range d.Envs {
			env, ok := m.Environments[envName]
			if !ok {
				return fmt.Errorf("destination %s: unknown environment %q", name, envName)
			}
			if _, ok := env.Targets[name]; ok {
				return fmt.Errorf("destination %s is declared twice: also in environments.%s.targets", name, envName)
			}
			if env.Targets == nil {
				env.Targets = map[string]Target{}
			}
			env.Targets[name] = target
			m.Environments[envName] = env
		}
	}
	m.Destinations = nil
	return nil
}
