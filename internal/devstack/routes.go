package devstack

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/fsx"
)

func (e Engine) routesFile() string   { return filepath.Join(e.Work, "routes", "routes.conf") }
func (e Engine) routesMarker() string { return filepath.Join(e.Work, "routes.applied") }

func (e Engine) resetRoutes() error {
	content, err := e.routeConfig(Plan{})
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(e.routesFile(), content, 0o600)
}

func (e Engine) routeConfig(p Plan) ([]byte, error) {
	cfg := e.Manifest.Routing
	remote := e.Manifest.Environments[e.Env].Targets
	tls := map[int]map[string]string{}
	ports := map[int]bool{}
	var out strings.Builder
	for _, name := range sortedKeys(cfg.Routes) {
		route := cfg.Routes[name]
		dest := route.Local
		remoteID := route.Remote
		if remoteID == "" {
			remoteID = name
		}
		active := slices.ContainsFunc(p.Components, func(c Planned) bool { return c.Name == remoteID && c.Kind == "remote" })
		if active {
			dest = fmt.Sprintf("%s:%d", cfg.Address, remote[remoteID].Port)
		}
		if route.TLSNameVar != "" {
			if !active {
				continue
			}
			host := e.Private[route.TLSNameVar]
			if host == "" {
				host = os.Getenv(route.TLSNameVar)
			}
			if !hostPattern.MatchString(host) {
				return nil, keyError(route.TLSNameVar, "%s: %s must contain a TLS hostname", name, route.TLSNameVar)
			}
			if tls[route.Listen] == nil {
				tls[route.Listen] = map[string]string{}
			}
			host = strings.ToLower(host)
			if previous := tls[route.Listen][host]; previous != "" && previous != dest {
				return nil, fmt.Errorf("%s: TLS hostname is already assigned to another destination", name)
			}
			tls[route.Listen][host] = dest
			continue
		}
		if dest == "" { // always-remote destination with no local endpoint: nothing to forward to until it is a selected target
			continue
		}
		if ports[route.Listen] {
			return nil, fmt.Errorf("%s: duplicate stream port %d", name, route.Listen)
		}
		ports[route.Listen] = true
		fmt.Fprintf(&out, "server {\n    listen %d;\n    set $destination %s;\n    proxy_pass $destination;\n}\n\n", route.Listen, dest)
	}
	for _, port := range slices.Sorted(maps.Keys(tls)) {
		if ports[port] {
			return nil, fmt.Errorf("stream port %d is already in use", port)
		}
		fmt.Fprintf(&out, "map $ssl_preread_server_name $devstack_tls_%d {\n    default 127.0.0.1:1;\n", port)
		for _, host := range sortedKeys(tls[port]) {
			fmt.Fprintf(&out, "    %s %s;\n", host, tls[port][host])
		}
		fmt.Fprintf(&out, "}\nserver {\n    listen %d;\n    ssl_preread on;\n    proxy_pass $devstack_tls_%d;\n}\n", port, port)
	}
	return []byte(out.String()), nil
}

func (e Engine) initRoutes() error {
	if e.Manifest.Routing == nil {
		return nil
	}
	if _, err := os.Stat(e.routesFile()); !os.IsNotExist(err) {
		return err
	}
	return e.resetRoutes()
}

func (e Engine) switchRoutes(ctx context.Context, p Plan, s *State, effective string) error {
	cfg := e.Manifest.Routing
	if cfg == nil || !slices.ContainsFunc(p.Components, func(c Planned) bool { return c.Name == cfg.Proxy && c.Compose != "" }) {
		return nil
	}
	if err := e.connectRoutes(ctx, p); err != nil {
		return err
	}
	path := e.routesFile()
	old, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	next, err := e.routeConfig(p)
	if err != nil {
		return err
	}
	marker := e.routesMarker()
	hash := fingerprint(next)
	current, _ := os.ReadFile(marker)
	if bytes.Equal(old, next) && string(current) == hash {
		return nil
	}
	if err := e.captureRoutes(s); err != nil {
		return err
	}
	if err := fsx.WriteFileAtomic(path, next, 0o600); err != nil {
		return err
	}
	if err := e.reloadRoutes(ctx, effective); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(marker, []byte(hash), 0o600)
}

func (e Engine) connectRoutes(ctx context.Context, p Plan) error {
	cfg := e.Manifest.Routing
	if cfg == nil || !slices.ContainsFunc(p.Components, func(c Planned) bool { return c.Kind == "remote" }) {
		return nil
	}
	var err error
	if cfg.Connect != nil {
		err = e.runStep(ctx, *cfg.Connect)
	} else if cfg.ConnectNetwork != "" {
		err = e.attachProxy(ctx, cfg.Proxy, cfg.ConnectNetwork)
	}
	if err != nil {
		return componentFailure(cfg.Proxy, fmt.Errorf("connect private gateway network: %w", err))
	}
	return nil
}

func (e Engine) reloadRoutes(ctx context.Context, effective string) error {
	name := e.Manifest.Routing.Proxy
	proxy := e.Manifest.Components[name]
	execProxy := func(args ...string) error {
		args = append([]string{"exec", "-T", proxy.Service}, args...)
		if effective != "" {
			_, err := e.composeEffective(ctx, proxy, effective, args...)
			return err
		}
		_, err := e.compose(ctx, proxy, args...)
		return err
	}
	if err := execProxy("nginx", "-t"); err != nil {
		return componentFailure(name, fmt.Errorf("nginx rejected the generated routes: %w", err))
	}
	if err := execProxy("sh", "-c", nginxReload, "reload"); err != nil {
		return componentFailure(name, fmt.Errorf("nginx route reload failed: %w", err))
	}
	return nil
}

// nginx -s only signals the master. Wait for a new worker to confirm the
// master accepted the config and acquired its sockets before committing.
const nginxReload = `
master=
for proc in /proc/[0-9]*; do
    [ "$(cat "$proc/comm" 2>/dev/null)" = nginx ] || continue
    case "$(tr '\000' ' ' 2>/dev/null < "$proc/cmdline")" in
        "nginx: master process"*) master=${proc##*/}; break;;
    esac
done
[ -n "$master" ] || exit 1
workers() {
    for child in $(cat "/proc/$master/task/$master/children" 2>/dev/null); do
        case "$(tr '\000' ' ' 2>/dev/null < "/proc/$child/cmdline")" in
            "nginx: worker process"*) printf '%s ' "$child";;
        esac
    done
}
old=" $(workers)"
nginx -s reload || exit 1
i=0
while [ "$i" -lt 70 ]; do
    for child in $(workers); do
        case "$old" in
            *" $child "*) ;;
            *) exit 0;;
        esac
    done
    i=$((i+1))
    sleep 0.1
done
exit 1
`
