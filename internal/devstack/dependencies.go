package devstack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"regexp"
	"slices"
	"strconv"
)

// Dependency declares a remote dependency once. Besides the shared facts (its route, its check) it holds one entry per
// profile (any key that is not a field below), each saying where that profile gets it from. expandDependencies turns it into
// the Destination it stands for, so the rest of Gitsi sees only the expanded manifest.
type Dependency struct {
	Requires   []string              `json:"requires"`
	Labels     []string              `json:"labels"`
	Local      string                `json:"local"`
	Listen     int                   `json:"listen"`
	TLSNameVar string                `json:"tls_name_var"`
	Check      *TargetCheck          `json:"check"`
	Network    string                `json:"network"`
	Env        map[string]string     `json:"env"`
	Profiles   map[string]DepProfile `json:"-"`
}

// DepProfile is where one profile (dev, uat...) gets a dependency: the edge value holding its address, or a provider.
type DepProfile struct {
	Address   string       `json:"address"`
	Provider  string       `json:"provider"`
	Port      int          `json:"port"`
	Network   string       `json:"network"`
	Protocol  string       `json:"protocol"`
	Consumers []string     `json:"consumers"`
	Check     *TargetCheck `json:"check"`
}

func (d *Dependency) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	known := map[string]any{"requires": &d.Requires, "labels": &d.Labels, "local": &d.Local, "listen": &d.Listen,
		"tls_name_var": &d.TLSNameVar, "check": &d.Check, "network": &d.Network, "env": &d.Env}
	for key, value := range fields {
		if into, ok := known[key]; ok {
			if err := json.Unmarshal(value, into); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(value))
		decoder.DisallowUnknownFields()
		var p DepProfile
		if err := decoder.Decode(&p); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		if d.Profiles == nil {
			d.Profiles = map[string]DepProfile{}
		}
		d.Profiles[key] = p
	}
	return nil
}

// derivedPort picks a stable listener port on the hub gateway from the dependency's name, so nobody types it: the same
// name always gets the same port, and a clash with another dependency moves it to the next free one (names are walked in
// order, so the result does not depend on map order).
func derivedPort(name string, taken map[int]bool) int {
	h := fnv.New32a()
	h.Write([]byte(name))
	port := 19000 + int(h.Sum32()%1000)
	for taken[port] {
		port = 19000 + (port-19000+1)%1000
	}
	taken[port] = true
	return port
}

// expandDependencies adds to Destinations what each dependency stands for. A port or network a profile leaves out is derived
// (the port from the name, the network from routing.connect_network).
func (m *Manifest) expandDependencies() error {
	taken := map[int]bool{}
	for _, d := range m.Destinations {
		for _, t := range d.Envs {
			taken[t.Port] = true
		}
	}
	for _, env := range m.Environments {
		for _, t := range env.Targets {
			taken[t.Port] = true
		}
	}
	for _, d := range m.Dependencies {
		for _, p := range d.Profiles {
			if p.Port != 0 {
				taken[p.Port] = true
			}
		}
	}
	names := make([]string, 0, len(m.Dependencies))
	for name := range m.Dependencies {
		names = append(names, name)
	}
	slices.Sort(names)
	var err error
	for _, name := range names {
		dep := m.Dependencies[name]
		if _, ok := m.Destinations[name]; ok {
			return fmt.Errorf("dependency %s is declared twice: also in destinations", name)
		}
		d := Destination{Requires: dep.Requires, Labels: dep.Labels, Local: dep.Local, Listen: dep.Listen,
			TLSNameVar: dep.TLSNameVar, Envs: map[string]Target{}}
		profiles := make([]string, 0, len(dep.Profiles))
		for profile := range dep.Profiles {
			profiles = append(profiles, profile)
		}
		slices.Sort(profiles)
		port := 0 // one port for every profile of the dependency: only one profile is active at a time
		for _, profile := range profiles {
			p := dep.Profiles[profile]
			t := Target{AddressVar: p.Address, Provider: p.Provider, Port: p.Port, Network: p.Network, Protocol: p.Protocol,
				Consumers: p.Consumers, Check: p.Check}
			if t.Check == nil {
				t.Check = dep.Check
			}
			if t.Env, err = dep.bindings(m, name); err != nil {
				return err
			}
			t.Needs = dep.needs()
			if t.Port == 0 {
				if port == 0 {
					port = derivedPort(name, taken)
				}
				t.Port = port
			}
			if t.Network == "" {
				t.Network = dep.Network
			}
			if t.Network == "" && m.Routing != nil {
				t.Network = m.Routing.ConnectNetwork
			}
			d.Envs[profile] = t
		}
		if m.Destinations == nil {
			m.Destinations = map[string]Destination{}
		}
		m.Destinations[name] = d
	}
	m.Dependencies = nil
	return nil
}

var placeholder = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// bindings resolves the placeholders of the dependency's env into Compose text. {gateway}, {listen} and {tls_name} come from
// the route; any other {KEY} becomes ${KEY:-}, which Compose fills from the environment's values files, so the manifest never
// holds a value and a missing one is reported by doctor like any other.
func (dep Dependency) bindings(m *Manifest, name string) (map[string]string, error) {
	if len(dep.Env) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	for key, template := range dep.Env {
		if !variablePattern.MatchString(key) {
			return nil, fmt.Errorf("dependency %s: invalid variable name %q", name, key)
		}
		var failure error
		out[key] = placeholder.ReplaceAllStringFunc(template, func(token string) string {
			switch word := token[1 : len(token)-1]; word {
			case "gateway":
				if m.Routing == nil || m.Routing.Proxy == "" {
					failure = fmt.Errorf("dependency %s: {gateway} needs routing.proxy", name)
				} else {
					return m.Routing.Proxy
				}
			case "listen":
				if dep.Listen == 0 {
					failure = fmt.Errorf("dependency %s: {listen} needs a listen port", name)
				} else {
					return strconv.Itoa(dep.Listen)
				}
			case "tls_name":
				if dep.TLSNameVar == "" {
					failure = fmt.Errorf("dependency %s: {tls_name} needs tls_name_var", name)
				} else {
					return "${" + dep.TLSNameVar + ":-}"
				}
			default:
				return "${" + word + ":-}"
			}
			return token
		})
		if failure != nil {
			return nil, failure
		}
	}
	return out, nil
}

// needs lists the plain {KEY} placeholders of the dependency's env (the route's own words are not values to ask for).
func (dep Dependency) needs() []string {
	var keys []string
	for _, template := range dep.Env {
		for _, match := range placeholder.FindAllStringSubmatch(template, -1) {
			if key := match[1]; key != "gateway" && key != "listen" && key != "tls_name" && !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

// deriveRequired makes the values a remote dependency's bindings ask for required by the components that require it, in each
// environment where it is remote, so doctor asks for them instead of letting Compose fill in an empty string. It runs after
// extends, so an environment that makes the dependency local does not ask for them.
func (m *Manifest) deriveRequired() {
	for profile, env := range m.Environments {
		for _, name := range sortedKeys(env.Targets) {
			for _, key := range env.Targets[name].Needs {
				for _, consumer := range sortedKeys(m.Components) {
					if slices.Contains(m.Components[consumer].Requires, name) && !slices.Contains(env.Required[consumer], key) {
						if env.Required == nil {
							env.Required = map[string][]string{}
						}
						env.Required[consumer] = append(slices.Clone(env.Required[consumer]), key)
					}
				}
			}
		}
		m.Environments[profile] = env
	}
}
