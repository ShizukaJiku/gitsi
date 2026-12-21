// Package hubssh builds the one ssh transport to a hub from the edge's configuration. Every command, setup step and diagnosis
// gets it here, so what the configuration adds to the connection reaches all of them.
package hubssh

import (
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
	if h.Tunneled() {
		s.Proxy = &transport.Proxy{Host: h.TunnelHost, Command: h.TunnelCommand}
	}
	return s
}
