package devstack

import (
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"slices"
	"strings"
)

var (
	// hosts written inside a value: scheme://[user@]host, and the Oracle thin form @host:port
	urlHost  = regexp.MustCompile(`://(?:[^/@\s'"]*@)?([A-Za-z0-9][A-Za-z0-9._-]*)|@(?://)?([A-Za-z0-9][A-Za-z0-9._-]*):[0-9]`)
	hostPort = regexp.MustCompile(`^\s*([A-Za-z0-9][A-Za-z0-9._-]*):[0-9]{2,5}\s*$`)
	// a bare dotted word is a host only in a variable that says it holds one: class and topic names have dots too
	hostKey = regexp.MustCompile(`(?i)(HOST|SERVER|URL|URI|ADDRESS|ENDPOINT|BROKER)`)
)

func valueHosts(key, value string) []string {
	var hosts []string
	if strings.Contains(value, "${") {
		return nil
	}
	for _, found := range urlHost.FindAllStringSubmatch(value, -1) {
		hosts = append(hosts, found[1]+found[2])
	}
	if len(hosts) == 0 {
		for part := range strings.SplitSeq(value, ",") {
			if found := hostPort.FindStringSubmatch(part); found != nil && strings.ContainsAny(found[1], ".-abcdefghijklmnopqrstuvwxyz") {
				hosts = append(hosts, found[1])
			}
		}
	}
	if len(hosts) == 0 && hostKey.MatchString(key) && serverName(value) != "" {
		hosts = append(hosts, value)
	}
	return hosts
}

// outsideHosts warns about the variables of the selected services that point somewhere that is neither a service of the
// stack, the gateway, this machine, nor what a declared destination injected: a value left over from a real environment sends
// the call there without anything saying so. It reads the effective Compose models, so env files are included; host names are
// shown, values are not.
func (e Engine) outsideHosts(p Plan) []string {
	known := map[string]bool{"localhost": true, "host.docker.internal": true}
	if r := e.Manifest.Routing; r != nil {
		known[r.Address], known[r.Gateway] = true, true
	}
	for _, c := range e.Manifest.Components {
		known[c.Service] = true
	}
	for _, group := range p.effectiveGroups {
		for name, service := range group.model.Services {
			known[name], known[service.ContainerName] = true, true
			var networks map[string]*struct {
				IPv4    string   `json:"ipv4_address"`
				Aliases []string `json:"aliases"`
			}
			_ = json.Unmarshal(service.Networks, &networks) // no addresses or aliases to learn otherwise
			for _, network := range networks {
				if network != nil {
					known[network.IPv4] = true
					for _, alias := range network.Aliases {
						known[alias] = true
					}
				}
			}
		}
	}
	targets := e.Manifest.Environments[e.Env].Targets
	uses := map[string][]string{}
	for _, item := range p.Components {
		c := e.Manifest.Components[item.Name]
		if item.Compose == "" {
			continue
		}
		service := p.effectiveGroups[c.Group].model.Services[c.Service]
		var environment map[string]*string
		_ = json.Unmarshal(service.Environment, &environment) // the effective model writes a map
		for _, key := range sortedKeys(environment) {
			declared := slices.ContainsFunc(sortedKeys(targets), func(name string) bool {
				_, injected := targets[name].Bindings[item.Name].Env[key]
				return injected
			})
			if value := environment[key]; value != nil && !declared {
				for _, host := range valueHosts(key, *value) {
					ip := net.ParseIP(host)
					if !known[host] && (ip == nil || !ip.IsLoopback() && !ip.IsUnspecified()) {
						uses[host] = append(uses[host], item.Name+" "+key)
					}
				}
			}
		}
	}
	var out []string
	for _, host := range sortedKeys(uses) {
		who := uses[host]
		text := strings.Join(who[:min(len(who), 3)], ", ")
		if len(who) > 3 {
			text += fmt.Sprintf(" and %d more", len(who)-3)
		}
		out = append(out, fmt.Sprintf("outside the stack: %s (%s) is not a service of the stack, the gateway or a declared destination", host, text))
	}
	return out
}
