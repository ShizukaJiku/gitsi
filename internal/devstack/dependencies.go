package devstack

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Dependency declares a remote dependency once. Besides the shared facts (its route, its check) it holds one entry per
// profile (any key that is not a field below), each saying where that profile gets it from. expandDependencies turns it into
// the virtual component, gateway route and per-environment targets it stands for, so the rest of Gitsi sees only the expanded
// manifest.
type Dependency struct {
	Requires []string `json:"requires"`
	Labels   []string `json:"labels"`
	// ServedBy names the runtime component that answers this dependency locally (lands on the expanded virtual component).
	ServedBy   string                       `json:"served_by"`
	Local      string                       `json:"local"`
	Listen     int                          `json:"listen"`
	TLSNameVar string                       `json:"tls_name_var"`
	Check      *TargetCheck                 `json:"check"`
	Network    string                       `json:"network"`
	Env        map[string]string            `json:"env"`
	EnvFor     map[string]map[string]string `json:"env_for"`
	Volumes    []string                     `json:"volumes"`
	// Keys describes, per value the bindings ask for ({KEY} placeholder), what the user must put in it: shown by doctor and
	// written as a comment by `config template --format env`. The user puts real DEV values; the manifest builds gateway:port.
	Keys     map[string]string     `json:"keys"`
	Profiles map[string]DepProfile `json:"-"`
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
	known := map[string]any{"requires": &d.Requires, "labels": &d.Labels, "served_by": &d.ServedBy, "local": &d.Local, "listen": &d.Listen,
		"tls_name_var": &d.TLSNameVar, "check": &d.Check, "network": &d.Network, "env": &d.Env, "env_for": &d.EnvFor, "volumes": &d.Volumes, "keys": &d.Keys}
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

// derivedPort picks a stable listener port on the hub gateway from the dependency's name (after its project's, when the gateway is
// shared by several), so nobody types it: the same name always gets the same port, and a clash with another dependency moves it to the next free one (names are walked in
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

// hostAddress is how Docker Desktop names, inside a container, the machine that runs it: it reaches what listens on its loopback.
const hostAddress = "host.docker.internal"

// OwnGateway says that the hub's gateway is gitsi itself, not a container of the project: the manifest names no gateway.
func (r *Routing) OwnGateway() bool {
	return r != nil && r.Gateway == "" && r.GatewayStep == nil && r.GatewayCompose == nil && (r.Address == "" || r.Address == hostAddress)
}

// expandDependencies turns every dependency into the virtual component, gateway route and per-environment targets it stands
// for, then drops the block so the rest of Gitsi sees only the expanded manifest. A port or network a profile leaves out is
// derived (the port from the name, the network from routing.connect_network). Declaring the same name by hand as well is an error.
func (m *Manifest) expandDependencies() error {
	if m.Routing.OwnGateway() {
		m.Routing.Address = hostAddress
	}
	taken := map[int]bool{}
	for _, env := range m.Environments {
		for name, t := range env.Targets {
			if t.Network == "" && m.Routing.OwnGateway() {
				t.Network = "loopback"
				env.Targets[name] = t
			}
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
	// Bindings read the hand-written consumers, so resolve them all before any dependency adds its own virtual component.
	binds := map[string]map[string]Binding{}
	for _, name := range names {
		b, err := m.Dependencies[name].bindings(m, name)
		if err != nil {
			return err
		}
		binds[name] = b
	}
	for _, name := range names {
		if !namePattern.MatchString(name) {
			return fmt.Errorf("invalid dependency %q", name)
		}
		if _, ok := m.Components[name]; ok {
			return fmt.Errorf("dependency %s is declared twice: also in components", name)
		}
		dep := m.Dependencies[name]
		if m.Components == nil {
			m.Components = map[string]Component{}
		}
		m.Components[name] = Component{Kind: "virtual", Requires: dep.Requires, Labels: dep.Labels, ServedBy: dep.ServedBy}
		if dep.Listen != 0 || dep.Local != "" || dep.TLSNameVar != "" {
			if m.Routing == nil {
				return fmt.Errorf("dependency %s has a route but the manifest has no routing", name)
			}
			if _, ok := m.Routing.Routes[name]; ok {
				return fmt.Errorf("dependency %s is declared twice: also in routing.routes", name)
			}
			if m.Routing.Routes == nil {
				m.Routing.Routes = map[string]Route{}
			}
			m.Routing.Routes[name] = Route{Local: dep.Local, Listen: dep.Listen, TLSNameVar: dep.TLSNameVar}
		}
		profiles := make([]string, 0, len(dep.Profiles))
		for profile := range dep.Profiles {
			profiles = append(profiles, profile)
		}
		slices.Sort(profiles)
		port := 0 // one port for every profile of the dependency: only one profile is active at a time
		for _, profile := range profiles {
			env, ok := m.Environments[profile]
			if !ok {
				return fmt.Errorf("dependency %s: unknown environment %q", name, profile)
			}
			if _, ok := env.Targets[name]; ok {
				return fmt.Errorf("dependency %s is declared twice: also in environments.%s.targets", name, profile)
			}
			p := dep.Profiles[profile]
			t := Target{AddressVar: p.Address, Provider: p.Provider, Port: p.Port, Network: p.Network, Protocol: p.Protocol,
				Consumers: p.Consumers, Check: p.Check, Help: dep.keyHelp(p.Address, p.Provider), Bindings: binds[name]}
			if t.Check == nil {
				t.Check = dep.Check
			}
			if t.Port == 0 {
				if port == 0 {
					key := name
					if m.Routing.OwnGateway() { // every project without a gateway of its own shares the hub's
						key = m.Project + "/" + name
					}
					port = derivedPort(key, taken)
				}
				t.Port = port
			}
			if t.Network == "" {
				t.Network = dep.Network
			}
			if t.Network == "" && m.Routing.OwnGateway() {
				t.Network = "loopback"
			}
			if t.Network == "" && m.Routing != nil {
				t.Network = m.Routing.ConnectNetwork
			}
			if env.Targets == nil {
				env.Targets = map[string]Target{}
			}
			env.Targets[name] = t
			m.Environments[profile] = env
		}
	}
	m.Dependencies = nil
	return nil
}

// keyHelp is the per-key description this dependency offers for a profile: what the author documented, plus an automatic line
// for the edge address variable: a real host:port, which the manifest turns into a gateway listener, or, for a profile served
// by a provider, the loopback address where the edge serves it.
func (dep Dependency) keyHelp(addressVar, provider string) map[string]string {
	if len(dep.Keys) == 0 && addressVar == "" {
		return nil
	}
	help := maps.Clone(dep.Keys)
	if help == nil {
		help = map[string]string{}
	}
	if addressVar != "" {
		if _, ok := help[addressVar]; !ok {
			help[addressVar] = "real host:port, reachable over the VPN from the edge"
			if provider != "" { // the edge serves it there itself (gateway.ServeHTTP refuses anything but loopback)
				help[addressVar] = "a free loopback address on the edge, e.g. 127.0.0.1:18090: the edge serves " + provider + " there"
			}
		}
	}
	return help
}

// environmentKey is a Compose environment variable name: Spring apps read names with dashes and dots (relaxed binding).
var environmentKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)

var placeholder = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)(?::([^{}]*))?\}`)

// Binding is what one consumer sees in its Compose service while a dependency is remote: variables and volumes, and the values
// they ask the user for (derived from the placeholders, never typed).
type Binding struct {
	Env     map[string]string `json:"env,omitempty"`
	Volumes []string          `json:"volumes,omitempty"`
	Needs   []string          `json:"needs,omitempty"`
}

// bindings resolves the dependency's env, env_for and volumes per consumer. {gateway}, {listen} and {tls_name} come from the
// route; {KEY} becomes ${KEY:-}, and {KEY:default} becomes ${KEY:-default}: Compose fills them from the environment's values
// files, so the manifest never holds a value. Only a {KEY} without a default is asked for. env and volumes go to every component
// that requires the dependency; env_for names its components itself.
func (dep Dependency) bindings(m *Manifest, name string) (map[string]Binding, error) {
	requirer := map[string]bool{}
	consumers := map[string]bool{}
	for component, c := range m.Components {
		if slices.Contains(c.Requires, name) {
			requirer[component], consumers[component] = true, true
		}
	}
	for component := range dep.EnvFor {
		if _, ok := m.Components[component]; !ok {
			return nil, fmt.Errorf("dependency %s: env_for names unknown component %q", name, component)
		}
		consumers[component] = true
	}
	out := map[string]Binding{}
	for component := range consumers {
		var b Binding
		var needs []string
		resolve := func(template string) (string, error) {
			var failure error
			text := placeholder.ReplaceAllStringFunc(template, func(token string) string {
				match := placeholder.FindStringSubmatch(token)
				word, fallback, hasDefault := match[1], match[2], strings.Contains(token, ":")
				switch word {
				case "gateway", "listen", "tls_name":
					switch {
					case hasDefault:
						failure = fmt.Errorf("dependency %s: {%s} takes no default", name, word)
					case word == "gateway" && (m.Routing == nil || m.Routing.Proxy == ""):
						failure = fmt.Errorf("dependency %s: {gateway} needs routing.proxy", name)
					case word == "listen" && dep.Listen == 0:
						failure = fmt.Errorf("dependency %s: {listen} needs a listen port", name)
					case word == "tls_name" && dep.TLSNameVar == "":
						failure = fmt.Errorf("dependency %s: {tls_name} needs tls_name_var", name)
					case word == "gateway":
						return m.Routing.Proxy
					case word == "listen":
						return strconv.Itoa(dep.Listen)
					default:
						return "${" + dep.TLSNameVar + ":-}"
					}
					return token
				}
				if !hasDefault && !slices.Contains(needs, word) {
					needs = append(needs, word)
				}
				return "${" + word + ":-" + fallback + "}"
			})
			return text, failure
		}
		shared := dep.Env
		if !requirer[component] { // env and volumes are for the components that require the dependency; env_for names its own
			shared = nil
		}
		for _, set := range []map[string]string{shared, dep.EnvFor[component]} {
			for _, key := range sortedKeys(set) {
				if !environmentKey.MatchString(key) {
					return nil, fmt.Errorf("dependency %s: invalid variable name %q", name, key)
				}
				text, err := resolve(set[key])
				if err != nil {
					return nil, err
				}
				if b.Env == nil {
					b.Env = map[string]string{}
				}
				b.Env[key] = text
			}
		}
		for _, volume := range dep.Volumes {
			if !requirer[component] {
				break
			}
			text, err := resolve(volume)
			if err != nil {
				return nil, err
			}
			b.Volumes = append(b.Volumes, text)
		}
		if b.Env == nil && b.Volumes == nil {
			continue
		}
		slices.Sort(needs)
		b.Needs = needs
		out[component] = b
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// deriveRequired makes the values a remote dependency's bindings ask for required by the components that receive them, in each
// environment where it is remote, so doctor asks for them instead of letting Compose fill in an empty string. It runs after
// extends, so an environment that makes the dependency local does not ask for them.
//
// shortcut: it derives required keys only from dependency bindings, not from ${VAR} placeholders without a default in the
// Compose files themselves; declare those in a component's required: (or write ${VAR:?} to let Compose enforce them). Upgrade
// when there is a robust way to read "no default" from Compose (the config JSON cannot tell it apart from an explicit empty).
func (m *Manifest) deriveRequired() {
	for profile, env := range m.Environments {
		for _, name := range sortedKeys(env.Targets) {
			bindings := env.Targets[name].Bindings
			for _, component := range sortedKeys(bindings) {
				for _, key := range bindings[component].Needs {
					if !slices.Contains(env.Required[component], key) {
						if env.Required == nil {
							env.Required = map[string][]string{}
						}
						env.Required[component] = append(slices.Clone(env.Required[component]), key)
					}
				}
			}
		}
		m.Environments[profile] = env
	}
}
