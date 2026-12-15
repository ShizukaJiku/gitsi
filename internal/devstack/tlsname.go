package devstack

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
)

// CheckedNames are the TLS server names the edge's checks prove, per remote destination that declares one apart from its
// address. The hub compares them with what the containers receive. Load the edge values first.
func (e Engine) CheckedNames(p Plan) map[string]string {
	names := map[string]string{}
	for _, item := range p.Components {
		t, ok := e.Manifest.Environments[e.Env].Targets[item.Name]
		if !ok || item.Kind != "remote" || t.Check == nil || t.Check.TLSNameVar == "" || e.EdgeValue(t.Check.TLSNameVar) == "" {
			continue
		}
		if o, err := e.targetOptions(t); err == nil && (o.tls || requiresTLS(o.kind)) {
			names[item.Name] = o.tlsName
		}
	}
	return names
}

// serverName is the DNS name a value carries, as a host or inside a URL; empty for anything else.
func serverName(value string) string {
	if strings.Contains(value, "://") {
		u, err := url.Parse(value)
		if err != nil {
			return ""
		}
		value = u.Hostname()
	}
	if !strings.Contains(value, ".") || !hostPattern.MatchString(value) || net.ParseIP(value) != nil {
		return ""
	}
	return strings.ToLower(value)
}

// wrongTLSNames reports the destinations whose edge check verified a certificate for a name no consumer is told to use: the
// check would pass and the containers would still fail. Only what the dependency injects is looked at.
func (e Engine) wrongTLSNames(ctx context.Context, p Plan) []Finding {
	var out []Finding
	targets := e.Manifest.Environments[e.Env].Targets
	for _, item := range p.Components {
		checked := strings.ToLower(e.CheckedTLSNames[item.Name])
		t, ok := targets[item.Name]
		if checked == "" || !ok || t.Check == nil {
			continue
		}
		var told []string // "consumer VARIABLE" that receives some other server name
		matched := false
		for _, consumer := range sortedKeys(t.Bindings) {
			c := e.Manifest.Components[consumer]
			if !slices.ContainsFunc(p.Components, func(other Planned) bool { return other.Name == consumer }) || c.Service == "" {
				continue
			}
			raw, err := e.compose(ctx, c, "config", "--format", "json", c.Service)
			var model composeValues
			if err != nil || json.Unmarshal(raw, &model) != nil {
				continue // preflight reports a Compose model that cannot be read
			}
			for _, key := range sortedKeys(t.Bindings[consumer].Env) {
				value := model.Services[c.Service].Environment[key]
				if value == nil {
					continue
				}
				switch serverName(*value) {
				case "":
				case checked:
					matched = true
				default:
					told = append(told, consumer+" "+key)
				}
			}
		}
		if !matched && len(told) > 0 {
			out = append(out, Finding{Side: "edge", Level: "blocking", Subject: item.Name,
				Message: fmt.Sprintf("%s: the edge checked the TLS certificate for the name in %s, which is not the name the containers receive (%s): the check does not prove their connection",
					item.Name, t.Check.TLSNameVar, told[0]),
				Fix: "set " + t.Check.TLSNameVar + " on the edge to the same server name the hub gives the containers"})
		}
	}
	return out
}

type composeValues struct {
	Services map[string]struct {
		Environment map[string]*string
	}
}
