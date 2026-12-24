package devstack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/par"
)

// Finding is one problem a doctor run found. It carries no value. Level is "blocking" (up would fail) or "warning".
type Finding struct {
	Side    string `json:"side"` // the machine where the fix is run: "edge" or "hub"
	Level   string `json:"level"`
	Subject string `json:"subject,omitempty"`
	Message string `json:"message"`
	Key     string `json:"key,omitempty"` // the variable to set, when the problem is a missing value
	Fix     string `json:"fix,omitempty"`
}

// KeyError is an error about one variable the user must set: the key travels as data, so nothing has to read it back out of the text.
type KeyError struct {
	Key, Message string
}

func (e *KeyError) Error() string { return e.Message }

func keyError(key, format string, args ...any) error {
	return &KeyError{Key: key, Message: fmt.Sprintf(format, args...)}
}

// variableInMessage and upperName are the fallback for errors that are not ours.
var variableInMessage = regexp.MustCompile(`variable ([A-Za-z_][A-Za-z0-9_]*)`)
var upperName = regexp.MustCompile(`\b([A-Z][A-Z0-9]*(?:_[A-Z0-9]+)+) (?:must|is required|is missing)\b`) // fallback: "SHOP_X must contain ..."; anything looser suggests keys that are not ours (COMPOSE_*)

// flatten splits errors.Join'ed errors into the individual ones.
func flatten(err error) []error {
	if err == nil {
		return nil
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var out []error
		for _, inner := range joined.Unwrap() {
			out = append(out, flatten(inner)...)
		}
		return out
	}
	return []error{err}
}

var componentPrefix = regexp.MustCompile(`^([a-z0-9][a-z0-9_-]*): `)

var searchedFiles = regexp.MustCompile(` \(sources: [^)]*\)`)

// blocking turns an error into a finding: the component it names leads as the subject, and the list of files it searched
// ("(sources: ...)") is left out, because it says where the value could have been, not what to do. What comes after it, such as the reason Compose gives, stays.
func blocking(side string, err error) Finding {
	f := Finding{Side: side, Level: "blocking", Message: err.Error()}
	if m := componentPrefix.FindStringSubmatch(f.Message); m != nil {
		f.Subject, f.Message = m[1], strings.TrimPrefix(f.Message, m[0])
	}
	f.Message = searchedFiles.ReplaceAllString(f.Message, "")
	var named *KeyError
	switch m := variableInMessage.FindStringSubmatch(f.Message); {
	case errors.As(err, &named):
		f.Key = named.Key
	case m != nil: // an error that is not ours (Compose's own) names the variable only in its text
		f.Key = m[1]
	default:
		if m := upperName.FindStringSubmatch(f.Message); m != nil {
			f.Key = m[1]
		}
	}
	return f
}

// DiagnoseEdge reports every problem the edge has with the plan's remote destinations: values that are missing or invalid and
// destinations it cannot reach (only when reach is set). It only opens connections. Load the edge values first. The second result
// is the authority behind each certificate it verified, by destination.
func (e Engine) DiagnoseEdge(ctx context.Context, p Plan, reach bool) ([]Finding, map[string][]byte) {
	env := e.Manifest.Environments[e.Env]
	found := make([]*Finding, len(p.Components))
	verified := make([][]byte, len(p.Components))
	_ = par.Each(ctx, 8, len(p.Components), func(ctx context.Context, i int) error {
		item := p.Components[i]
		if item.Kind != "remote" {
			return nil
		}
		target := env.Targets[item.Name]
		if _, err := e.targetOptions(target); err != nil {
			f := blocking("edge", componentFailure(item.Name, err))
			found[i] = &f
		} else if reach {
			root, err := e.CheckTarget(ctx, target)
			if verified[i] = root; err != nil {
				found[i] = &Finding{Side: "edge", Level: "blocking", Subject: item.Name, Message: err.Error()}
			}
		}
		return nil
	})
	var out []Finding
	for _, f := range found {
		if f != nil {
			out = append(out, *f)
		}
	}
	roots := map[string][]byte{}
	for i, root := range verified {
		if root != nil {
			roots[p.Components[i].Name] = root
		}
	}
	return out, roots
}

// DiagnoseHub reports every problem the hub has with the selection: Docker or tools missing, selection ownership, required
// values, route names, and, as warnings, bind mounts whose source does not exist and destinations nothing consumes. It builds,
// starts and records nothing.
func (e Engine) DiagnoseHub(ctx context.Context, roots []string) []Finding {
	if err := e.LoadPrivate(); err != nil {
		return []Finding{blocking("hub", err)}
	}
	if s, err := e.Status(); err == nil {
		e = e.LeaveOut(s, roots)
	}
	p, err := e.Resolve(ctx, roots)
	if err != nil {
		return []Finding{blocking("hub", err)}
	}
	var out []Finding
	if s, err := e.Status(); err == nil {
		if old, err := e.forPlan(ctx, s.Applied, s.Source); err == nil {
			if err := e.retainDevelopment(&p, s.Applied, old); err != nil {
				out = append(out, blocking("hub", err))
			}
			for _, problem := range flatten(e.checkSelectionOwnership(ctx, p, old, s)) {
				out = append(out, blocking("hub", problem))
			}
		}
	}
	p.effectiveGroups = map[string]effectiveGroup{}
	for _, problem := range flatten(e.preflight(ctx, p)) {
		out = append(out, blocking("hub", problem))
	}
	out = append(out, e.wrongTLSNames(ctx, p)...)
	out = append(out, e.untrusted(p)...)
	for _, message := range e.outsideHosts(p) {
		out = append(out, Finding{Side: "hub", Level: "warning", Message: message,
			Fix: "override the variable in the Compose files of the stack, or declare that host as a dependency"})
	}
	for _, message := range slices.Concat(e.unsentMounts(p), e.trustOverridden(p), e.undeclaredReads(ctx, p)) {
		out = append(out, Finding{Side: "hub", Level: "warning", Message: message})
	}
	services, models := map[string][]string{}, map[string][]byte{} // one Compose call per group, not per service
	for _, item := range p.Components {
		if item.Compose != "" {
			c := e.Manifest.Components[item.Name]
			services[c.Group] = append(services[c.Group], c.Service)
		}
	}
	for _, group := range sortedKeys(services) {
		// what fails here was already reported by preflight
		models[group], _ = e.compose(ctx, Component{Group: group}, append([]string{"config", "--format", "json"}, services[group]...)...)
	}
	for _, item := range p.Components {
		if item.Kind == "virtual" && e.Manifest.Components[item.Name].ServedBy == "" && e.unbackedRoute(p, item.Name) {
			out = append(out, Finding{Side: "hub", Level: "warning", Subject: item.Name,
				Message: item.Name + ": its gateway route forwards to " + e.Manifest.Routing.Routes[item.Name].Local + ", which nothing in the stack serves; declare served_by: <service> or add the backing service to the selection"})
		}
		if item.Kind == "remote" && len(item.Consumers) == 0 {
			out = append(out, Finding{Side: "hub", Level: "warning", Subject: item.Name,
				Message: item.Name + ": no selected service consumes this destination, so its gateway listener is not created and nothing routes to it"})
		}
		if item.Compose == "" {
			continue
		}
		c := e.Manifest.Components[item.Name]
		model := models[c.Group]
		for _, source := range missingBindSources(model, c.Service) {
			if e.unsent(source) != "" {
				continue // reported by unsentMounts
			}
			out = append(out, Finding{Side: "hub", Level: "warning", Subject: item.Name,
				Message: item.Name + ": bind mount source " + source + " does not exist on the hub; Docker would create an empty directory owned by root"})
		}
		for _, missing := range missingCertificates(model, c.Service) {
			out = append(out, Finding{Side: "hub", Level: "warning", Subject: item.Name, Message: item.Name + ": " + missing})
		}
	}
	return out
}

// unbackedRoute reports whether a virtual destination's gateway route forwards to an endpoint nothing in the stack serves.
// That is the pathology behind the bug this guards: a hand-written virtual with a route but no backing linked to it. A
// dependency made local is excluded two ways - it is a remote target in some profile (so its backing, local endpoint or
// provider, is modeled), and its route's local endpoint names a Compose service that is actually running.
func (e Engine) unbackedRoute(p Plan, name string) bool {
	if e.Manifest.Routing == nil {
		return false
	}
	route, ok := e.Manifest.Routing.Routes[name]
	if !ok {
		return false
	}
	for _, env := range e.Manifest.Environments {
		if _, target := env.Targets[name]; target {
			return false
		}
	}
	if host, _, err := net.SplitHostPort(route.Local); err == nil {
		for _, item := range p.Components {
			if item.Compose != "" && e.Manifest.Components[item.Name].Service == host {
				return false
			}
		}
	}
	return true
}

// certificateFile finds, in a variable's value, the absolute paths that are named like certificates or stores of them.
var certificateFile = regexp.MustCompile(`(?:^|[=\s:;,"'])(/[^\s=:;,"']+\.(?:pem|crt|cer|ca|key|jks|p12|pfx))\b`)

// javaTrustStore finds the store a Java option names, whose usual name in the JDK (cacerts) has no extension.
var javaTrustStore = regexp.MustCompile(`-Djavax\.net\.ssl\.trustStore=["']?(/[^\s"']+)`)

// missingCertificates says which variables of a service point to a certificate file that its bind mount should bring and that does
// not exist on the hub: what reads it fails to start, or refuses every connection, with an error that does not say so. A path
// outside the bind mounts is the image's own.
func missingCertificates(model []byte, service string) []string {
	var m struct {
		Services map[string]struct {
			Environment map[string]*string `json:"environment"`
			Volumes     []struct {
				Type   string `json:"type"`
				Source string `json:"source"`
				Target string `json:"target"`
			} `json:"volumes"`
		} `json:"services"`
	}
	if json.Unmarshal(model, &m) != nil {
		return nil
	}
	var out []string
	svc := m.Services[service]
	for _, key := range sortedKeys(svc.Environment) {
		if svc.Environment[key] == nil {
			continue
		}
		files := map[string]bool{}
		for _, match := range append(certificateFile.FindAllStringSubmatch(*svc.Environment[key], -1), javaTrustStore.FindAllStringSubmatch(*svc.Environment[key], -1)...) {
			if files[match[1]] {
				continue
			}
			files[match[1]] = true
			for _, v := range svc.Volumes {
				rel, ok := underPath(v.Target, match[1])
				if v.Type != "bind" || v.Target == "" || !ok {
					continue
				}
				host := filepath.Join(v.Source, filepath.FromSlash(rel))
				if _, err := os.Stat(host); errors.Is(err, os.ErrNotExist) {
					out = append(out, key+" points to a certificate file that is not on the hub: "+host)
				}
				break
			}
		}
	}
	return out
}

// underPath reports whether file is target or sits inside it (container paths use forward slashes), and returns the remainder.
func underPath(target, file string) (rel string, ok bool) {
	target = strings.TrimRight(target, "/")
	switch {
	case file == target:
		return "", true
	case strings.HasPrefix(file, target+"/"):
		return file[len(target)+1:], true
	}
	return "", false
}

// missingBindSources lists the absolute bind-mount sources of a service, from `docker compose config --format json`, that do not exist.
func missingBindSources(model []byte, service string) []string {
	var m struct {
		Services map[string]struct {
			Volumes []struct {
				Type   string `json:"type"`
				Source string `json:"source"`
			} `json:"volumes"`
		} `json:"services"`
	}
	if json.Unmarshal(model, &m) != nil {
		return nil
	}
	var out []string
	for _, v := range m.Services[service].Volumes {
		if v.Type != "bind" || !filepath.IsAbs(v.Source) {
			continue
		}
		if _, err := os.Stat(v.Source); errors.Is(err, os.ErrNotExist) && !slices.Contains(out, v.Source) {
			out = append(out, v.Source)
		}
	}
	return out
}

// Blocks reports whether any finding stops `up`.
func Blocks(findings []Finding) bool {
	return slices.ContainsFunc(findings, func(f Finding) bool { return f.Level == "blocking" })
}

// BlockingFinding makes a blocking finding from an error; see blocking.
func BlockingFinding(side string, err error) Finding { return blocking(side, err) }
