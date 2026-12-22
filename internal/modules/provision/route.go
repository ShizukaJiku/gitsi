package provision

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/fsx"
	"github.com/ShizukaJiku/gitsi/internal/hubssh"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// A hub with a tunnel (hub.tunnel_host, hub.tunnel_command) is reached on its addresses while one answers, and through the tunnel
// otherwise. Asking the addresses costs up to a few seconds when none answers, and ssh asks before every connection, so the edge
// remembers for a while that the tunnel was the way: a command away from home goes straight to it. The memory is a small file next
// to the configuration, rewritten when the way changes; the configuration itself does not change.

// routeMemory is how long a tunnel that was needed is used without asking the addresses again. Coming back home costs at most
// this much of the tunnel's slower commands.
const routeMemory = 10 * time.Minute

// routeNow is the clock of the memory; a variable for tests.
var routeNow = time.Now

// route is what the edge remembers: that the hub Hub was reached through its tunnel, since At.
type route struct {
	Hub    string    `json:"hub"`
	Tunnel bool      `json:"tunnel"`
	At     time.Time `json:"at"`
}

func routePath() (string, error) {
	p, err := config.Path()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "route.json"), nil
}

// routeKey names the hub the memory is about, so another hub's tunnel is never used.
func routeKey(h config.Hub) string {
	return h.User + "@" + h.Host + ":" + strconv.Itoa(h.Port) + " " + h.TunnelHost
}

func readRoute() route {
	var r route
	if p, err := routePath(); err == nil {
		if b, err := os.ReadFile(p); err == nil {
			_ = json.Unmarshal(b, &r)
		}
	}
	return r
}

// writeRoute is the only writer of the memory: it saves r, or removes the file for the zero route (the hub's addresses are the
// way again).
func writeRoute(r route) error {
	p, err := routePath()
	if err != nil {
		return err
	}
	if r == (route{}) {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomic(p, b, 0o600)
}

// tunneled says whether r is the edge's last way to hub through its tunnel, however long ago.
func (r route) tunneled(hub config.Hub) bool {
	return hub.Tunneled() && r.Tunnel && r.Hub == routeKey(hub)
}

// recent says whether r's tunnel to hub was the way recently enough to skip asking its addresses.
func (r route) recent(hub config.Hub) bool {
	return r.tunneled(hub) && routeNow().Sub(r.At) < routeMemory
}

// throughTunnel says whether the edge last reached hub through its tunnel, however long ago.
func throughTunnel(hub config.Hub) bool { return readRoute().tunneled(hub) }

// rememberedTunnel says whether the tunnel was the way to hub recently enough to skip asking its addresses.
func rememberedTunnel(hub config.Hub) bool { return readRoute().recent(hub) }

// expireRoute keeps that the tunnel was the way to hub but no longer trusts it: the next connection asks the addresses, and
// when one answers git's block goes back there.
func expireRoute(hub config.Hub) {
	r := readRoute()
	if !r.recent(hub) {
		return
	}
	r.At = time.Time{}
	_ = writeRoute(r)
}

// rememberRoute records the way that worked (was is the one remembered before) and, when it changed, rewrites the ~/.ssh/config
// block so git, docker and `ssh <alias>` follow it. It is best effort: this command already knows its way.
func rememberRoute(sshDir string, hub config.Hub, tunnel, was bool) {
	if tunnel {
		if err := writeRoute(route{Hub: routeKey(hub), Tunnel: true, At: routeNow()}); err != nil {
			return
		}
	} else if was {
		_ = writeRoute(route{})
	}
	if was == tunnel {
		return
	}
	if cfg, err := config.Load(); err == nil && cfg.Hub.SameHub(hub) {
		_ = writeSSHConfig(sshDir, cfg)
	}
}

// tunnelBlock turns the ~/.ssh/config block of a hub into the one that goes through its tunnel: the tunnel's host, its command,
// and the key known for the hub's address, which ssh must find (never accepted new through a tunnel).
func tunnelBlock(block []string, hub config.Hub) []string {
	out := make([]string, 0, len(block)+2)
	for _, l := range block {
		switch strings.TrimSpace(l) {
		case "HostName " + hub.Host:
			out = append(out, "    HostName "+hub.TunnelHost,
				"    ProxyCommand "+hub.TunnelCommand,
				"    HostKeyAlias "+transport.HostKeyName(hub.Host, hub.Port))
		case "StrictHostKeyChecking accept-new":
			out = append(out, "    StrictHostKeyChecking yes")
		default:
			out = append(out, l)
		}
	}
	return out
}

// HubTransport is the ssh transport to hub that, before each connection, finds where the hub answers now: another of its
// addresses (D46) or its tunnel (D48). Without either it is hubssh.New's, which always asks hub.Host.
func HubTransport(hub config.Hub) *transport.SSHExec {
	s := hubssh.New(hub)
	if len(hub.Addresses) > 0 || hub.Tunneled() {
		follow(s, func(current string) config.Hub { return at(hub, current) })
	}
	return s
}

// EdgeTransport is HubTransport for the hub this edge has configured: it reads the addresses and the tunnel again before each
// connection. What stays open for days (watch, agent open, devstack connect) then uses a tunnel set after it started. Another
// hub, or another login, is not followed: that session was opened with this one.
func EdgeTransport(hub config.Hub) *transport.SSHExec {
	s := hubssh.New(hub)
	follow(s, func(current string) config.Hub {
		h := at(hub, current)
		cfg, err := config.Load()
		if err != nil || cfg.Hub.Validate() != nil {
			return h
		}
		set := cfg.Hub
		switch {
		case set.SameHub(h):
			h = at(set, current)
		case set.User != h.User || set.Port != h.Port || set.KeyFile != h.KeyFile || !keyKnown(h):
			return h
		}
		if set.Host != current { // an address set meanwhile: tried like the others, only with this hub's key
			h.Addresses = union(h.Addresses, set.Host)
		}
		return h
	})
	return s
}

// keyKnown says whether known_hosts has the key of hub's address, to recognize the hub on another one.
func keyKnown(hub config.Hub) bool {
	home, err := os.UserHomeDir()
	return err == nil && knownFingerprint(filepath.Join(home, ".ssh", "known_hosts"), hub.Host, hub.Port) != ""
}

// at is hub reached at current, which may be another of its addresses (D46).
func at(hub config.Hub, current string) config.Hub {
	hub.Host = current
	return hub
}

// follow makes s find its way before each connection, to the hub as hubAt describes it then.
func follow(s *transport.SSHExec, hubAt func(current string) config.Hub) {
	s.Locate = func(ctx context.Context, current string) (string, bool) {
		h := hubAt(current)
		s.Proxy = hubssh.Proxy(h)
		if len(h.Addresses) == 0 && !h.Tunneled() {
			return current, true // nowhere else to look
		}
		return LocateHub(ctx, h)
	}
	s.Probe = func(ctx context.Context, current string) (string, bool) { return ProbeHub(ctx, hubAt(current)) }
	s.Expire = func(current string) { expireRoute(hubAt(current)) }
	s.Detour = func(current string) {
		if home, err := os.UserHomeDir(); err == nil {
			h := hubAt(current)
			rememberRoute(filepath.Join(home, ".ssh"), h, true, throughTunnel(h))
		}
	}
}

// ProbeHub asks hub's addresses whatever the memory says, and records the answer: through the tunnel still, the memory starts
// again, so commands do not wait for the LAN while something (watch) keeps asking; when an address answers, the tunnel is
// forgotten and git's block goes there again.
func ProbeHub(ctx context.Context, hub config.Hub) (host string, direct bool) {
	home, err := os.UserHomeDir()
	if err != nil {
		return hub.Host, false
	}
	return probeHub(ctx, filepath.Join(home, ".ssh"), hub, readRoute())
}

// probeHub asks hub's addresses and records the way, given what the edge remembered (r).
func probeHub(ctx context.Context, sshDir string, hub config.Hub, r route) (host string, direct bool) {
	host, direct = locateAnswering(ctx, sshDir, hub, r.tunneled(hub))
	rememberRoute(sshDir, hub, !direct, r.tunneled(hub))
	return host, direct
}
