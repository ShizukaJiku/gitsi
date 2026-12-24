package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/hubop"
	"github.com/ShizukaJiku/gitsi/internal/module"
	"github.com/ShizukaJiku/gitsi/internal/policy"
	"github.com/ShizukaJiku/gitsi/internal/procx"
	"github.com/ShizukaJiku/gitsi/internal/safe"
)

// dockerPS lists, on the hub, the running containers and their ports (it changes nothing). Format: name|ports per line.
type dockerPS func(ctx context.Context) (string, error)

func execDockerPS(ctx context.Context) (string, error) {
	out, err := procx.Background(exec.CommandContext(ctx, "docker", "ps", "--format", "{{.Names}}|{{.Ports}}")).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(ee.Stderr)))
	}
	return string(out), err
}

// HubOps are the operations the hub serves for this module (docs/HUB-OPS.md).
func (mod) HubOps() []module.HubOp { return dockerOps(execDockerPS) }

func dockerOps(ps dockerPS) []module.HubOp {
	return []module.HubOp{{Name: "services.docker-ps", Feature: policy.Services, Quick: true,
		Run: func(ctx context.Context, _ *module.Env, _ json.RawMessage, _ func(hubop.Event)) (any, error) {
			out, err := ps(ctx)
			if err != nil {
				return nil, fmt.Errorf("the hub could not list its containers (is Docker running on the hub?): %w", err)
			}
			svcs := parseDockerPorts(out)
			if svcs == nil {
				svcs = []config.Service{}
			}
			return svcs, nil
		}},
		{Name: "services.probe", Feature: policy.Services, Quick: true,
			Run: func(ctx context.Context, _ *module.Env, raw json.RawMessage, _ func(hubop.Event)) (any, error) {
				var a probeArgs
				if err := hubop.Args(raw, &a); err != nil {
					return nil, err
				}
				got, err := probe(ctx, a.Ports)
				if err != nil {
					return nil, &hubop.Error{Code: hubop.CodeInvalid, Message: err.Error()}
				}
				return got, nil
			}}}
}

// dockerServices asks the hub which TCP ports its containers publish and returns them as services with the same local port:
// `svc up -docker` opens them without going through the catalog (they are not saved).
func dockerServices(ctx context.Context, env *module.Env) ([]config.Service, error) {
	var got []config.Service
	if err := env.CallHub(ctx, "services.docker-ps", nil, &got, nil); err != nil {
		return nil, err
	}
	var svcs []config.Service // the hub parsed them; the edge still checks what becomes a tunnel
	for _, s := range got {
		if safe.Name("container", s.Name) == nil && s.RemotePort > 0 && s.RemotePort <= 65535 {
			svcs = append(svcs, config.Service{Name: s.Name, RemotePort: s.RemotePort, LocalPort: s.RemotePort})
		}
	}
	return svcs, nil
}

// maxRange is how many consecutive ports of a container become tunnels: more is a passive range (FTP, RTP), not services.
const maxRange = 32

// parseDockerPorts interprets the hub's `docker ps` output. From each container it takes the TCP ports published on the hub
// ("0.0.0.0:5432->5432/tcp", "[::]:5432->5432/tcp", "127.0.0.1:8080->80/tcp"); "0.0.0.0:9000-9001->9000-9001/tcp"); unpublished ones ("5432/tcp"), UDP
// and ranges of more than maxRange ports are skipped. A port that shows up for IPv4 and IPv6 counts once. A name that does not pass safe.Name is skipped.
func parseDockerPorts(out string) []config.Service {
	seen := map[int]bool{}
	var svcs []config.Service
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		name, ports, ok := strings.Cut(strings.TrimSpace(line), "|")
		if !ok || safe.Name("container", name) != nil {
			continue
		}
		var mine []int
		for _, p := range strings.Split(ports, ",") {
			p = strings.TrimSpace(p)
			host, target, ok := strings.Cut(p, "->")
			if !ok || !strings.HasSuffix(target, "/tcp") {
				continue
			}
			first, last, isRange := strings.Cut(host[strings.LastIndex(host, ":")+1:], "-") // docker joins consecutive ports
			if !isRange {
				last = first
			}
			from, err := strconv.Atoi(first)
			to, err2 := strconv.Atoi(last)
			if err != nil || err2 != nil || from <= 0 || to > 65535 || to-from >= maxRange {
				continue
			}
			for port := from; port <= to; port++ {
				if !seen[port] {
					seen[port] = true
					mine = append(mine, port)
				}
			}
		}
		sort.Ints(mine)
		for i, port := range mine {
			n := name
			if i > 0 {
				n = name + "-" + strconv.Itoa(port) // a container with several ports: each tunnel with its own name
			}
			svcs = append(svcs, config.Service{Name: n, RemotePort: port, LocalPort: port})
		}
	}
	return svcs
}
