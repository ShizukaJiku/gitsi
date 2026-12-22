// Package hubssh builds the one ssh transport to a hub from the edge's configuration. Every command, setup step and diagnosis
// gets it here, so what the configuration adds to the connection reaches all of them.
package hubssh

import (
	"context"
	"os"
	"path/filepath"

	"github.com/ShizukaJiku/gitsi/internal/config"
	"github.com/ShizukaJiku/gitsi/internal/transport"
)

// New is how this edge reaches the hub h describes. Finding another address (Locate) and tracing (Trace) stay the caller's
// choice.
func New(h config.Hub) *transport.SSHExec {
	s := &transport.SSHExec{Host: h.Host, User: h.User, Port: h.Port, KeyFile: h.KeyFile, OS: h.OS}
	if home, err := os.UserHomeDir(); err == nil {
		s.KnownHosts = filepath.Join(home, ".ssh", "known_hosts") // where gitsi recognizes the hub (provision.LocateHub)
	}
	s.Proxy = Proxy(h)
	return s
}

// Proxy is h's tunnel as ssh takes it, nil without one.
func Proxy(h config.Hub) *transport.Proxy {
	if !h.Tunneled() {
		return nil
	}
	return &transport.Proxy{Host: h.TunnelHost, Command: h.TunnelCommand}
}

// Tunnel is the transport to h that always goes through its tunnel, whatever answers: the way the edge takes away from the hub's
// network, so it can be tried from it. Nil when h has no tunnel.
func Tunnel(h config.Hub) *transport.SSHExec {
	if !h.Tunneled() {
		return nil
	}
	s := New(h)
	s.Locate = func(_ context.Context, current string) (string, bool) { return current, false }
	return s
}
